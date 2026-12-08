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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	launchBodyLimit      = 8 << 10 // larger launch bodies get 413
	launchErrorLimit     = 2048    // caps a stored job error before serving
	defaultMaxActiveJobs = 4       // bounds queued/running jobs
	// defaultMaxRetainedJobs bounds finished jobs (and their idempotency keys)
	// kept in memory; the oldest terminal jobs are evicted first.
	defaultMaxRetainedJobs = 100
	defaultAPIKeyEnvName   = "OPENROUTER_API_KEY"
	jobShutdownTimeout     = 10 * time.Second
)

// Job lifecycle status values.
const (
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
	key           string // idempotency key; immutable after creation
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
	case j.plannedRuns > 0 && len(results) == j.plannedRuns && completed == j.plannedRuns:
		j.status = jobStatusCompleted
	default:
		j.status = jobStatusIncomplete
	}
	j.finishedAt = time.Now()
}

// jobManager owns background launch execution and its idempotency/active maps.
type jobManager struct {
	ctx         context.Context
	cancel      context.CancelFunc
	runner      func(context.Context, Record, *Store, RunOptions) ([]Record, error)
	store       *Store
	tempRoot    string
	apiKeyEnv   string
	maxActive   int
	maxRetained int
	mu          sync.Mutex
	jobs        map[string]*launchJob
	keys        map[string]string
	terminal    []string // finished job IDs, oldest first
	active      int
	closed      bool
	wg          sync.WaitGroup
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
	maxRetained := options.maxRetainedJobs
	if maxRetained <= 0 {
		maxRetained = defaultMaxRetainedJobs
	}
	return &jobManager{
		ctx: ctx, cancel: cancel, runner: runner, store: store,
		tempRoot: options.tempRoot, apiKeyEnv: options.APIKeyEnv, maxActive: maxActive, maxRetained: maxRetained,
		jobs: map[string]*launchJob{}, keys: map[string]string{},
	}
}

// preparedLaunch is a fully validated launch: its campaign, temp directory,
// resolved credential, and planned run count.
type preparedLaunch struct {
	campaign Record
	dir      string
	apiKey   string
	planned  int
}

// admission is the outcome of reserving a launch.
type admission int

const (
	admitStarted admission = iota
	admitReplay
	admitConflict
	admitCapReached
	admitClosed
)

// lookupLocked resolves an idempotency key. Callers hold m.mu.
func (m *jobManager) lookupLocked(key string, request launchRequest) (*launchJob, admission, bool) {
	id, ok := m.keys[key]
	if !ok {
		return nil, 0, false
	}
	job := m.jobs[id]
	if job.benchmarkID != request.BenchmarkID || job.model != request.Model {
		return job, admitConflict, true
	}
	return job, admitReplay, true
}

// check answers a request that needs no preparation: a replay or conflict for a
// known key, or a closed manager. admitStarted means the caller should prepare
// and then call admit, which also enforces the active cap.
func (m *jobManager) check(request launchRequest) (*launchJob, admission) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, admitClosed
	}
	if job, result, ok := m.lookupLocked(request.IdempotencyKey, request); ok {
		return job, result
	}
	// The active cap is checked only in admit, after preparation, so permanent
	// request errors (unknown benchmark, invalid model, missing credential) are
	// reported before the temporary 429.
	return nil, admitStarted
}

// admit atomically re-checks the key and the active cap, then registers and
// starts the job from an already prepared launch. A job ID is only ever issued
// here, so a failed preparation can never leave a phantom ID. On any result
// other than admitStarted the caller still owns prepared.dir.
func (m *jobManager) admit(request launchRequest, prepared preparedLaunch) (*launchJob, admission) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, admitClosed
	}
	if job, result, ok := m.lookupLocked(request.IdempotencyKey, request); ok {
		return job, result
	}
	if m.active >= m.maxActive {
		return nil, admitCapReached
	}
	job := &launchJob{
		id: newID(), key: request.IdempotencyKey, status: jobStatusQueued,
		benchmarkID: request.BenchmarkID, model: request.Model,
		plannedRuns: prepared.planned, createdAt: time.Now(),
	}
	m.jobs[job.id] = job
	m.keys[request.IdempotencyKey] = job.id
	m.active++
	m.wg.Add(1)
	go m.run(job, prepared)
	return job, admitStarted
}

func (m *jobManager) run(job *launchJob, prepared preparedLaunch) {
	defer m.wg.Done()
	defer os.RemoveAll(prepared.dir)
	defer m.endActive()
	jobCtx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	job.mu.Lock()
	job.status = jobStatusRunning
	job.startedAt = time.Now()
	job.mu.Unlock()
	results, err := m.runner(jobCtx, prepared.campaign, m.store, RunOptions{APIKey: prepared.apiKey})
	job.finish(results, err, m.ctx, prepared.apiKey)
	m.retire(job)
}

// retire records a finished job and evicts the oldest finished jobs, with their
// idempotency keys, beyond the retention cap. Active jobs are never evicted.
func (m *jobManager) retire(job *launchJob) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.terminal = append(m.terminal, job.id)
	for len(m.terminal) > m.maxRetained {
		oldest := m.terminal[0]
		m.terminal = m.terminal[1:]
		if evicted, ok := m.jobs[oldest]; ok {
			if m.keys[evicted.key] == oldest {
				delete(m.keys, evicted.key)
			}
			delete(m.jobs, oldest)
		}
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
	if !d.respondToExistingLaunch(w, manager, request) {
		return
	}
	prepared, prepErr := d.prepareLaunch(r.Context(), request)
	if prepErr != nil {
		var launchErr *launchError
		if errors.As(prepErr, &launchErr) {
			send(w, launchErr.status, Record{"error": launchErr.message}, "application/json")
		} else {
			send(w, http.StatusInternalServerError, Record{"error": "Cannot prepare launch"}, "application/json")
		}
		return
	}
	job, result := manager.admit(request, prepared)
	if result != admitStarted {
		_ = os.RemoveAll(prepared.dir)
		d.sendAdmission(w, job, result)
		return
	}
	send(w, http.StatusAccepted, Record{"job_id": job.id, "status": jobStatusQueued}, "application/json")
}

// respondToExistingLaunch writes the response for a replay, conflict, or closed
// outcome that needs no preparation. It returns true when the caller
// should prepare and admit the request.
func (d *Dashboard) respondToExistingLaunch(w http.ResponseWriter, manager *jobManager, request launchRequest) bool {
	job, result := manager.check(request)
	if result == admitStarted {
		return true
	}
	d.sendAdmission(w, job, result)
	return false
}

func (d *Dashboard) sendAdmission(w http.ResponseWriter, job *launchJob, result admission) {
	switch result {
	case admitClosed:
		d.send(w, http.StatusServiceUnavailable, Record{"error": "Launch is shutting down"}, "application/json")
	case admitConflict:
		d.send(w, http.StatusConflict, Record{"error": "idempotency_key was already used for a different benchmark_id or model"}, "application/json")
	case admitReplay:
		snapshot := job.snapshot()
		d.send(w, http.StatusOK, Record{"job_id": snapshot.JobID, "status": snapshot.Status}, "application/json")
	case admitCapReached:
		d.send(w, http.StatusTooManyRequests, Record{"error": "Too many active launch jobs"}, "application/json")
	}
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

// prepareLaunch resolves a catalog ID to a temporary campaign manifest,
// enforces the custom-model policy, and resolves any required gateway
// credential server-side.
func (d *Dashboard) prepareLaunch(ctx context.Context, request launchRequest) (preparedLaunch, error) {
	manager := d.manager
	campaign, dir, err := resolveLaunchCampaign(ctx, d.benchmarksRoot, d.catalog, d.allowCustomModel, manager.tempRoot, request)
	if err != nil {
		return preparedLaunch{}, err
	}
	if campaignNeedsContainerOAuth(campaign) {
		_ = os.RemoveAll(dir)
		return preparedLaunch{}, &launchError{status: http.StatusBadRequest, message: "Campaigns that require interactive container OAuth must be launched from the CLI"}
	}
	var apiKey string
	if campaignNeedsGatewayKey(campaign) {
		env := manager.apiKeyEnv
		if env == "" {
			env = defaultAPIKeyEnvName
		}
		key, keyErr := selectedAPIKey(env)
		if keyErr != nil {
			_ = os.RemoveAll(dir)
			return preparedLaunch{}, &launchError{status: http.StatusServiceUnavailable, message: "Model gateway credential is not configured on the server"}
		}
		apiKey = key
	}
	return preparedLaunch{campaign: campaign, dir: dir, apiKey: apiKey, planned: len(ExpandRuns(campaign))}, nil
}

// resolveLaunchCampaign maps a catalog ID to a temporary campaign manifest with
// only the model replaced, after enforcing the custom-model policy. The caller
// owns the returned directory and must remove it. It is shared by the dashboard
// and the TUI so both launch exactly the same campaign for the same request.
func resolveLaunchCampaign(ctx context.Context, root string, catalog *modelCatalog, allowCustom bool, tempRoot string, request launchRequest) (Record, string, error) {
	_, paths, manifestModels, err := scanCatalog(root)
	manifestPath, ok := paths[request.BenchmarkID]
	if err != nil || !ok {
		return nil, "", &launchError{status: http.StatusBadRequest, message: "Unknown benchmark"}
	}
	if !allowCustom {
		models, available := catalog.Models(ctx, manifestModels)
		if !slices.Contains(models, request.Model) {
			message := "Custom models are not allowed; choose a model from the catalog"
			if !available {
				message = "Custom models are not allowed and the model catalog is unavailable; only the campaign's own models can be used right now"
			}
			return nil, "", &launchError{status: http.StatusBadRequest, message: message}
		}
	}
	return writeLaunchManifest(manifestPath, tempRoot, request.Model)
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
		var modelErr *modelError
		if errors.As(err, &modelErr) {
			return nil, dir, &launchError{status: http.StatusBadRequest, message: "Invalid model: " + modelErr.Error()}
		}
		return nil, dir, &launchError{status: http.StatusBadRequest, message: "Invalid campaign manifest"}
	}
	return campaign, dir, nil
}

// hostPathPatterns match host filesystem paths in free text, applied in order:
// file:// URLs, UNC shares, Windows drive paths (either slash), relative ./, ../
// and ~/ paths, then absolute POSIX paths. A POSIX path must start after a
// separator (start, space, quote, bracket, =, comma, or colon) and must not start
// with "//", so web URLs ("https://host/x") and provider/model IDs are kept; it
// continues across spaces while the next word still contains a slash, so a path
// with spaces is hidden whole (at the cost of also hiding "and/or"-style words).
var hostPathPatterns = []*regexp.Regexp{
	regexp.MustCompile(`file://[^\s"'()\[\],]+`),
	regexp.MustCompile(`\\\\[^\s"'()\[\],]+`),
	regexp.MustCompile(`\b[A-Za-z]:[\\/][^\s"'()\[\],]+`),
	regexp.MustCompile(`(^|[\s"'(=\[,:])((?:\.{1,2}|~)/[^\s"'()\[\],:]+)`),
	regexp.MustCompile(`(^|[\s"'(=\[,:])(/[^/\s"'()\[\],:][^\s"'()\[\],:]*(?: [^\s"'()\[\],:/]*/[^\s"'()\[\],:]*)*)`),
}

// sanitizeLaunchError redacts the resolved credential through Redact, hides host
// filesystem paths, and caps the message.
func sanitizeLaunchError(message, apiKey string) string {
	if redacted, ok := Redact(message, []string{apiKey}).(string); ok {
		message = redacted
	}
	for i, pattern := range hostPathPatterns {
		if i < 3 {
			message = pattern.ReplaceAllString(message, "[path]")
		} else {
			message = pattern.ReplaceAllString(message, "${1}[path]")
		}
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
