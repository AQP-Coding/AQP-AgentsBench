package bench

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	launchBodyLimit      = 8 << 10 // larger launch bodies get 413
	launchErrorLimit     = 2048    // caps a stored job error before serving
	defaultMaxActiveJobs = 4       // bounds preparing/queued/running jobs
	defaultAPIKeyEnvName = "OPENROUTER_API_KEY"
	jobShutdownTimeout   = 10 * time.Second
)

// Job lifecycle status values.
const (
	jobStatusPreparing  = "preparing"
	jobStatusQueued     = "queued"
	jobStatusRunning    = "running"
	jobStatusCompleted  = "completed"
	jobStatusIncomplete = "incomplete"
	jobStatusFailed     = "failed"
	jobStatusCanceled   = "canceled"
)

// launchError carries an HTTP status so preparation failures map to the
// contract (400/503) without leaking filesystem paths or credentials.
type launchError struct {
	status  int
	message string
}

func (e *launchError) Error() string { return e.message }

type launchRequest struct {
	BenchmarkID    string `json:"benchmark_id"`
	Model          string `json:"model"`
	IdempotencyKey string `json:"idempotency_key"`
}

type csrfResponse struct {
	CSRFToken     string `json:"csrf_token"`
	LaunchEnabled bool   `json:"launch_enabled"`
}

// jobSnapshot is the public view of a launch job. A failed job exposes only a
// capped error with the resolved credential redacted.
type jobSnapshot struct {
	JobID         string  `json:"job_id"`
	Status        string  `json:"status"`
	BenchmarkID   string  `json:"benchmark_id"`
	Model         string  `json:"model"`
	PlannedRuns   int     `json:"planned_runs"`
	FinishedRuns  int     `json:"finished_runs"`
	CompletedRuns int     `json:"completed_runs"`
	CampaignID    string  `json:"campaign_id,omitempty"`
	Error         string  `json:"error,omitempty"`
	CreatedAt     float64 `json:"created_at"`
	StartedAt     float64 `json:"started_at,omitempty"`
	FinishedAt    float64 `json:"finished_at,omitempty"`
}

type launchJob struct {
	mu            sync.Mutex
	id            string
	status        string
	benchmarkID   string
	model         string
	plannedRuns   int
	finishedRuns  int
	completedRuns int
	campaignID    string
	err           string
	createdAt     time.Time
	startedAt     time.Time
	finishedAt    time.Time
}

func (j *launchJob) snapshot() jobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	return jobSnapshot{
		JobID: j.id, Status: j.status, BenchmarkID: j.benchmarkID, Model: j.model,
		PlannedRuns: j.plannedRuns, FinishedRuns: j.finishedRuns, CompletedRuns: j.completedRuns,
		CampaignID: j.campaignID, Error: j.err,
		CreatedAt: unixSeconds(j.createdAt), StartedAt: unixSeconds(j.startedAt), FinishedAt: unixSeconds(j.finishedAt),
	}
}

// finish records the terminal status, results accounting, and sanitized error.
func (j *launchJob) finish(results []Record, runErr error, managerCtx context.Context, apiKey string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.finishedRuns = len(results)
	completed := 0
	for _, result := range results {
		if text(result["status"]) == jobStatusCompleted {
			completed++
		}
	}
	j.completedRuns = completed
	if len(results) > 0 && text(results[0]["campaign_id"]) != "" {
		j.campaignID = text(results[0]["campaign_id"])
	}
	switch {
	case runErr != nil && managerCtx.Err() != nil:
		j.status = jobStatusCanceled
	case runErr != nil:
		j.status = jobStatusFailed
		j.err = sanitizeLaunchError(runErr.Error(), apiKey)
	case len(results) > 0 && completed == len(results):
		j.status = jobStatusCompleted
	default:
		j.status = jobStatusIncomplete
	}
	j.finishedAt = time.Now()
}

// jobManager owns background launch execution and its idempotency/active maps.
type jobManager struct {
	ctx       context.Context
	cancel    context.CancelFunc
	runner    func(context.Context, Record, *Store, RunOptions) ([]Record, error)
	store     *Store
	tempRoot  string
	apiKeyEnv string
	maxActive int
	mu        sync.Mutex
	jobs      map[string]*launchJob
	keys      map[string]string
	active    int
	closed    bool
	wg        sync.WaitGroup
}

func newJobManager(store *Store, options DashboardOptions) *jobManager {
	ctx, cancel := context.WithCancel(context.Background())
	runner := options.RunCampaign
	if runner == nil {
		runner = RunCampaign
	}
	maxActive := options.MaxActiveJobs
	if maxActive <= 0 {
		maxActive = defaultMaxActiveJobs
	}
	return &jobManager{
		ctx: ctx, cancel: cancel, runner: runner, store: store,
		tempRoot: options.tempRoot, apiKeyEnv: options.APIKeyEnv, maxActive: maxActive,
		jobs: map[string]*launchJob{}, keys: map[string]string{},
	}
}

// begin reserves the idempotency key and an active slot before any preparation.
func (m *jobManager) begin(key, benchmarkID, model string) (job, existing *launchJob, capReached, closed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, nil, false, true
	}
	if id, ok := m.keys[key]; ok {
		return nil, m.jobs[id], false, false
	}
	if m.active >= m.maxActive {
		return nil, nil, true, false
	}
	job = &launchJob{id: newID(), status: jobStatusPreparing, benchmarkID: benchmarkID, model: model, createdAt: time.Now()}
	m.jobs[job.id] = job
	m.keys[key] = job.id
	m.active++
	return job, nil, false, false
}

// discard releases a reservation made by begin after a preparation failure.
func (m *jobManager) discard(jobID, key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.jobs[jobID]; ok {
		delete(m.jobs, jobID)
		m.active--
	}
	if key != "" && m.keys[key] == jobID {
		delete(m.keys, key)
	}
}

func (m *jobManager) endActive() {
	m.mu.Lock()
	if m.active > 0 {
		m.active--
	}
	m.mu.Unlock()
}

func (m *jobManager) snapshot(id string) (jobSnapshot, bool) {
	m.mu.Lock()
	job, ok := m.jobs[id]
	m.mu.Unlock()
	if !ok {
		return jobSnapshot{}, false
	}
	return job.snapshot(), true
}

// start launches the background job. It returns false when the manager is
// shutting down so the caller can release the reservation and temp files.
func (m *jobManager) start(job *launchJob, campaign Record, dir, apiKey string, planned int) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	job.mu.Lock()
	job.plannedRuns = planned
	job.status = jobStatusQueued
	job.mu.Unlock()
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		defer os.RemoveAll(dir)
		defer m.endActive()
		jobCtx, cancel := context.WithCancel(m.ctx)
		defer cancel()
		job.mu.Lock()
		job.status = jobStatusRunning
		job.startedAt = time.Now()
		job.mu.Unlock()
		results, err := m.runner(jobCtx, campaign, m.store, RunOptions{APIKey: apiKey})
		job.finish(results, err, m.ctx, apiKey)
	}()
	return true
}

// shutdown stops accepting work, cancels jobs, and waits with a bounded timeout.
func (m *jobManager) shutdown() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(jobShutdownTimeout):
	}
}

func (d *Dashboard) handleLaunch(w http.ResponseWriter, r *http.Request) {
	send := d.send
	token := r.Header.Get("X-CSRF-Token")
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(d.csrfToken)) != 1 {
		send(w, http.StatusForbidden, Record{"error": "Invalid or missing CSRF token"}, "application/json")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		send(w, http.StatusUnsupportedMediaType, Record{"error": "Content-Type must be application/json"}, "application/json")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, launchBodyLimit+1))
	if err != nil {
		send(w, http.StatusBadRequest, Record{"error": "Cannot read request body"}, "application/json")
		return
	}
	if len(body) > launchBodyLimit {
		send(w, http.StatusRequestEntityTooLarge, Record{"error": "Request body too large"}, "application/json")
		return
	}
	var request launchRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		send(w, http.StatusBadRequest, Record{"error": "Invalid request body"}, "application/json")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		send(w, http.StatusBadRequest, Record{"error": "Invalid request body"}, "application/json")
		return
	}
	if err := request.validate(); err != nil {
		send(w, http.StatusBadRequest, Record{"error": err.Error()}, "application/json")
		return
	}
	manager := d.manager
	job, existing, capReached, closed := manager.begin(request.IdempotencyKey, request.BenchmarkID, request.Model)
	if closed {
		send(w, http.StatusServiceUnavailable, Record{"error": "Launch is shutting down"}, "application/json")
		return
	}
	if existing != nil {
		snapshot := existing.snapshot()
		send(w, http.StatusOK, Record{"job_id": snapshot.JobID, "status": snapshot.Status}, "application/json")
		return
	}
	if capReached {
		send(w, http.StatusTooManyRequests, Record{"error": "Too many active launch jobs"}, "application/json")
		return
	}
	campaign, dir, apiKey, planned, prepErr := prepareLaunch(d.benchmarksRoot, manager.tempRoot, manager.apiKeyEnv, request.BenchmarkID, request.Model)
	if prepErr != nil {
		manager.discard(job.id, request.IdempotencyKey)
		var launchErr *launchError
		if errors.As(prepErr, &launchErr) {
			send(w, launchErr.status, Record{"error": launchErr.message}, "application/json")
		} else {
			send(w, http.StatusInternalServerError, Record{"error": "Cannot prepare launch"}, "application/json")
		}
		return
	}
	if !manager.start(job, campaign, dir, apiKey, planned) {
		_ = os.RemoveAll(dir)
		manager.discard(job.id, request.IdempotencyKey)
		send(w, http.StatusServiceUnavailable, Record{"error": "Launch is shutting down"}, "application/json")
		return
	}
	send(w, http.StatusAccepted, Record{"job_id": job.id, "status": jobStatusQueued}, "application/json")
}

func (d *Dashboard) handleJob(w http.ResponseWriter, r *http.Request) {
	send := d.send
	id := strings.TrimPrefix(r.URL.EscapedPath(), "/api/jobs/")
	if id == "" || strings.Contains(id, "/") {
		send(w, http.StatusNotFound, Record{"error": "Unknown job"}, "application/json")
		return
	}
	snapshot, ok := d.manager.snapshot(id)
	if !ok {
		send(w, http.StatusNotFound, Record{"error": "Unknown job"}, "application/json")
		return
	}
	send(w, http.StatusOK, snapshot, "application/json")
}

func (r *launchRequest) validate() error {
	r.BenchmarkID = strings.TrimSpace(r.BenchmarkID)
	r.Model = strings.TrimSpace(r.Model)
	r.IdempotencyKey = strings.TrimSpace(r.IdempotencyKey)
	if r.BenchmarkID == "" {
		return errors.New("benchmark_id is required")
	}
	if err := checkLaunchText(r.Model, 1, 200, "model"); err != nil {
		return err
	}
	return checkLaunchText(r.IdempotencyKey, 8, 128, "idempotency_key")
}

func checkLaunchText(value string, minLen, maxLen int, name string) error {
	length := utf8.RuneCountInString(value)
	if length < minLen || length > maxLen {
		return fmt.Errorf("%s must be between %d and %d characters", name, minLen, maxLen)
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return fmt.Errorf("%s must not contain control characters", name)
		}
	}
	return nil
}

// prepareLaunch resolves a catalog ID to a temporary campaign manifest and
// resolves any required gateway credential server-side.
func prepareLaunch(benchmarksRoot, tempRoot, apiKeyEnv, benchmarkID, model string) (Record, string, string, int, error) {
	_, paths, _, err := discoverCatalogPaths(benchmarksRoot)
	manifestPath, ok := paths[benchmarkID]
	if err != nil || !ok {
		return nil, "", "", 0, &launchError{status: http.StatusBadRequest, message: "Unknown benchmark"}
	}
	campaign, dir, err := writeLaunchManifest(manifestPath, tempRoot, model)
	if err != nil {
		return nil, "", "", 0, err
	}
	if campaignNeedsContainerOAuth(campaign) {
		_ = os.RemoveAll(dir)
		return nil, "", "", 0, &launchError{status: http.StatusBadRequest, message: "Campaigns that require interactive container OAuth must be launched from the CLI"}
	}
	var apiKey string
	if campaignNeedsGatewayKey(campaign) {
		env := apiKeyEnv
		if env == "" {
			env = defaultAPIKeyEnvName
		}
		key, keyErr := selectedAPIKey(env)
		if keyErr != nil {
			_ = os.RemoveAll(dir)
			return nil, "", "", 0, &launchError{status: http.StatusServiceUnavailable, message: "Model gateway credential is not configured on the server"}
		}
		apiKey = key
	}
	return campaign, dir, apiKey, len(ExpandRuns(campaign)), nil
}

// writeLaunchManifest copies the selected manifest with only models replaced,
// leaving every other field raw, and loads it against the original directory.
func writeLaunchManifest(manifestPath, tempRoot, model string) (campaign Record, dir string, err error) {
	original, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, "", &launchError{status: http.StatusBadRequest, message: "Invalid campaign manifest"}
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(original, &raw); err != nil || raw == nil {
		return nil, "", &launchError{status: http.StatusBadRequest, message: "Invalid campaign manifest"}
	}
	models, err := json.Marshal([]string{model})
	if err != nil {
		return nil, "", err
	}
	raw["models"] = models
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, "", err
	}
	dir, err = os.MkdirTemp(tempRoot, "aqp-bench-launch-")
	if err != nil {
		return nil, "", &launchError{status: http.StatusInternalServerError, message: "Cannot create launch workspace"}
	}
	defer func() {
		if err != nil && dir != "" {
			_ = os.RemoveAll(dir)
			dir = ""
		}
	}()
	tempPath := filepath.Join(dir, "campaign.json")
	if err = os.WriteFile(tempPath, encoded, 0o600); err != nil {
		return nil, dir, &launchError{status: http.StatusInternalServerError, message: "Cannot write launch manifest"}
	}
	absolute, err := filepath.Abs(manifestPath)
	if err != nil {
		return nil, dir, &launchError{status: http.StatusBadRequest, message: "Invalid campaign manifest"}
	}
	campaign, err = LoadCampaignWithBaseDir(tempPath, filepath.Dir(absolute))
	if err != nil {
		return nil, dir, &launchError{status: http.StatusBadRequest, message: "Invalid campaign manifest"}
	}
	return campaign, dir, nil
}

// sanitizeLaunchError redacts the resolved credential and caps the message.
func sanitizeLaunchError(message, apiKey string) string {
	if apiKey != "" {
		message = strings.ReplaceAll(message, apiKey, "[redacted]")
	}
	if utf8.RuneCountInString(message) > launchErrorLimit {
		message = string([]rune(message)[:launchErrorLimit])
	}
	return message
}

func unixSeconds(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixNano()) / 1e9
}
