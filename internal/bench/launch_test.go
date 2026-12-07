package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sendLaunch(client *http.Client, method, url, contentType, csrf, origin, body string) (int, []byte, http.Header, error) {
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, nil, nil, err
	}
	return res.StatusCode, data, res.Header.Clone(), nil
}

func doLaunchHTTP(t *testing.T, client *http.Client, method, url, contentType, csrf, origin, body string) (int, []byte, http.Header) {
	t.Helper()
	status, data, headers, err := sendLaunch(client, method, url, contentType, csrf, origin, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, data, headers
}

func newLaunchClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{Proxy: nil}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func newLaunchDashboard(t *testing.T, root string, runner func(context.Context, Record, *Store, RunOptions) ([]Record, error), mutate func(*DashboardOptions)) *Dashboard {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	options := DashboardOptions{
		BenchmarksRoot: root,
		ModelFetcher:   func(context.Context) ([]string, error) { return nil, nil },
		EnableLaunch:   true,
		RunCampaign:    runner,
		tempRoot:       t.TempDir(),
	}
	if mutate != nil {
		mutate(&options)
	}
	dash, err := NewDashboardWithOptions(store, 0, options)
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = dash.Close()
		_ = store.Close()
	})
	return dash
}

var csrfMetaPattern = regexp.MustCompile(`<meta name="csrf-token" content="([^"]*)">`)

// csrfToken reads the token the way the frontend does: from the page's meta tag.
func csrfToken(t *testing.T, client *http.Client, dash *Dashboard) string {
	t.Helper()
	status, body, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/", "", "", "", "")
	if status != 200 {
		t.Fatalf("index status = %d body=%s", status, body)
	}
	match := csrfMetaPattern.FindSubmatch(body)
	if match == nil {
		t.Fatalf("index has no csrf-token meta: %s", body)
	}
	token := html.UnescapeString(string(match[1]))
	if token == "" {
		t.Fatal("empty csrf token")
	}
	return token
}

func launchBody(benchmarkID, model, key string) string {
	data, _ := json.Marshal(map[string]string{"benchmark_id": benchmarkID, "model": model, "idempotency_key": key})
	return string(data)
}

func jobIDFromResponse(t *testing.T, body []byte) string {
	t.Helper()
	var response struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if response.JobID == "" {
		t.Fatalf("missing job_id: %s", body)
	}
	return response.JobID
}

func waitForJob(t *testing.T, client *http.Client, dash *Dashboard, jobID string) jobSnapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, body, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/jobs/"+jobID, "", "", "", "")
		if status != 200 {
			t.Fatalf("job snapshot status = %d body=%s", status, body)
		}
		var snapshot jobSnapshot
		if err := json.Unmarshal(body, &snapshot); err != nil {
			t.Fatal(err)
		}
		switch snapshot.Status {
		case jobStatusCompleted, jobStatusFailed, jobStatusIncomplete, jobStatusCanceled:
			return snapshot
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s did not reach terminal status (last %q)", jobID, snapshot.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitTempGone(t *testing.T, tempRoot string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		matches, err := filepath.Glob(filepath.Join(tempRoot, "aqp-bench-launch-*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("temporary launch dirs remain: %v", matches)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func completedResults() []Record {
	return []Record{{"campaign_id": "campaign-1", "status": "completed"}}
}

func resultsWithStatuses(statuses ...string) []Record {
	out := []Record{}
	for _, status := range statuses {
		out = append(out, Record{"campaign_id": "campaign-1", "status": status})
	}
	return out
}

func writeLaunchFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchDisabledIsReadOnly(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dash, err := NewDashboardWithOptions(store, 0, DashboardOptions{
		BenchmarksRoot: root,
		ModelFetcher:   func(context.Context) ([]string, error) { return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dash.Close()
	client := newLaunchClient(t)

	if status, _, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/csrf", "", "", "", ""); status != 404 {
		t.Fatalf("csrf disabled status = %d, want 404", status)
	}
	if status, page, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/", "", "", "", ""); status != 200 || strings.Contains(string(page), "csrf-token") {
		t.Fatalf("disabled index status = %d, must not embed a csrf token: %s", status, page)
	}
	if status, catalog, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/catalog", "", "", "", ""); status != 200 || !strings.Contains(string(catalog), `"launch_enabled":false`) {
		t.Fatalf("disabled catalog status = %d, want launch_enabled false: %s", status, catalog)
	}
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", "", "", launchBody("campaign", "model/x", "key-12345"))
	if status != 405 {
		t.Fatalf("launch disabled status = %d body=%s, want 405", status, body)
	}
	runs, err := store.List()
	if err != nil || len(runs) != 0 {
		t.Fatalf("unexpected runs: %v %v", runs, err)
	}
}

func TestLaunchCSRFAndOrigin(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return completedResults(), nil
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	body := launchBody("campaign", "model/x", "key-12345")

	if status, _, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", "", "", body); status != 403 {
		t.Fatalf("missing token status = %d, want 403", status)
	}
	if status, _, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", "wrong-token", "", body); status != 403 {
		t.Fatalf("wrong token status = %d, want 403", status)
	}
	if status, _, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "https://evil.example", body); status != 403 {
		t.Fatalf("cross-origin status = %d, want 403", status)
	}
	status, response, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body)
	if status != 202 {
		t.Fatalf("valid launch status = %d body=%s, want 202", status, response)
	}
	waitForJob(t, client, dash, jobIDFromResponse(t, response))
}

func TestLaunchInputValidation(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return completedResults(), nil
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)

	t.Run("unknown field", func(t *testing.T) {
		body := `{"benchmark_id":"campaign","model":"model/x","idempotency_key":"key-12345","command":"rm -rf"}`
		if status, _, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body); status != 400 {
			t.Fatalf("unknown field status = %d, want 400", status)
		}
	})
	t.Run("path traversal id", func(t *testing.T) {
		body := launchBody("../etc/passwd", "model/x", "key-12345")
		if status, _, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body); status != 400 {
			t.Fatalf("traversal id status = %d, want 400", status)
		}
	})
	t.Run("wrong content type", func(t *testing.T) {
		body := launchBody("campaign", "model/x", "key-12345")
		if status, _, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "text/plain", token, "", body); status != 415 {
			t.Fatalf("wrong content type status = %d, want 415", status)
		}
	})
	t.Run("oversized body", func(t *testing.T) {
		body := strings.Repeat("a", launchBodyLimit+1)
		if status, _, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body); status != 413 {
			t.Fatalf("oversized body status = %d, want 413", status)
		}
	})
}

func TestLaunchPreparationAndCleanup(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	manifestPath := filepath.Join(root, "test1", "campaign.json")
	manifest := `{"version":1,"tasks":[{"id":"t","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}]}}],"agents":[{"id":"a","kind":"pi"}],"models":["original/model"],"harnesses":[{"id":"h","mode":"explicit","files":[{"source":"harness.txt","target":"harness.txt"}]}],"trials":2}`
	writeLaunchFile(t, manifestPath, manifest)
	writeLaunchFile(t, filepath.Join(root, "test1", "harness.txt"), "harness")
	original, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	tempRoot := t.TempDir()
	var mu sync.Mutex
	observedModels := []string{}
	observedSource := ""
	tempExisted := false
	runner := func(_ context.Context, campaign Record, _ *Store, _ RunOptions) ([]Record, error) {
		entries, _ := os.ReadDir(tempRoot)
		mu.Lock()
		observedModels = stringsOf(campaign["models"])
		harnessFiles := records(object(records(campaign["harnesses"])[0])["files"])
		observedSource = text(harnessFiles[0]["source"])
		tempExisted = len(entries) > 0
		mu.Unlock()
		return completedResults(), nil
	}
	dash := newLaunchDashboard(t, root, runner, func(options *DashboardOptions) {
		options.tempRoot = tempRoot
	})
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("test1", "selected/model", "key-12345"))
	if status != 202 {
		t.Fatalf("launch status = %d body=%s", status, body)
	}
	snapshot := waitForJob(t, client, dash, jobIDFromResponse(t, body))
	waitTempGone(t, tempRoot)

	mu.Lock()
	gotModels, gotSource, existed := observedModels, observedSource, tempExisted
	mu.Unlock()
	if !reflect.DeepEqual(gotModels, []string{"selected/model"}) {
		t.Fatalf("models = %v, want [selected/model]", gotModels)
	}
	wantSource := filepath.Join(root, "test1", "harness.txt")
	if filepath.Clean(gotSource) != filepath.Clean(wantSource) {
		t.Fatalf("harness source = %q, want %q (original manifest dir)", gotSource, wantSource)
	}
	if !existed {
		t.Fatal("temp dir did not exist during the run")
	}
	if snapshot.PlannedRuns != 2 || snapshot.FinishedRuns != 1 || snapshot.CompletedRuns != 1 {
		t.Fatalf("bad run accounting: %+v", snapshot)
	}
	if snapshot.Status != jobStatusIncomplete || snapshot.CampaignID != "campaign-1" {
		t.Fatalf("bad terminal snapshot: %+v", snapshot)
	}
	after, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatal("original manifest was modified")
	}
}

func TestLaunchIdempotency(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	runner := func(ctx context.Context, _ Record, _ *Store, _ RunOptions) ([]Record, error) {
		calls.Add(1)
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return completedResults(), nil
	}
	dash := newLaunchDashboard(t, root, runner, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	body := launchBody("campaign", "model/x", "same-idempotency-key")

	type result struct {
		status int
		body   []byte
		err    error
	}
	results := make(chan result, 2)
	var wait sync.WaitGroup
	for i := 0; i < 2; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			status, data, _, err := sendLaunch(client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body)
			results <- result{status: status, body: data, err: err}
		}()
	}
	wait.Wait()
	close(results)
	ids := map[string]bool{}
	accepted, replayed := 0, 0
	for res := range results {
		if res.err != nil {
			t.Fatal(res.err)
		}
		switch res.status {
		case 202:
			accepted++
		case 200:
			replayed++
		default:
			t.Fatalf("status = %d body=%s", res.status, res.body)
		}
		ids[jobIDFromResponse(t, res.body)] = true
	}
	if accepted != 1 || replayed != 1 || len(ids) != 1 {
		t.Fatalf("accepted=%d replayed=%d ids=%v", accepted, replayed, ids)
	}
	<-started
	if calls.Load() != 1 {
		t.Fatalf("runner calls = %d, want 1 before release", calls.Load())
	}
	close(release)
	for id := range ids {
		waitForJob(t, client, dash, id)
	}
	if calls.Load() != 1 {
		t.Fatalf("runner calls = %d, want exactly 1", calls.Load())
	}
}

func TestLaunchActiveCap(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	runner := func(ctx context.Context, _ Record, _ *Store, _ RunOptions) ([]Record, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return completedResults(), nil
	}
	dash := newLaunchDashboard(t, root, runner, func(options *DashboardOptions) {
		options.MaxActiveJobs = 1
	})
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "first-key-123"))
	if status != 202 {
		t.Fatalf("first launch status = %d body=%s", status, body)
	}
	<-started
	status, response, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "second-key-123"))
	if status != 429 {
		t.Fatalf("second launch status = %d body=%s, want 429", status, response)
	}
	// Permanent errors win over the temporary cap: retrying later would not help them.
	status, response, _ = doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("missing", "model/x", "third-key-1234"))
	if status != 400 || !strings.Contains(string(response), "Unknown benchmark") {
		t.Fatalf("unknown benchmark with a full cap: status = %d body=%s, want 400", status, response)
	}
	t.Setenv("OPENROUTER_API_KEY", "")
	status, response, _ = doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "fourth-key-123"))
	if status != 503 || !strings.Contains(string(response), "credential is not configured") {
		t.Fatalf("missing credential with a full cap: status = %d body=%s, want 503 credential error", status, response)
	}
	close(release)
	waitForJob(t, client, dash, jobIDFromResponse(t, body))
}

func TestLaunchMissingGatewayCredential(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	t.Setenv("AQP_LAUNCH_TEST_MISSING_KEY", "")
	var calls atomic.Int64
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		calls.Add(1)
		return completedResults(), nil
	}, func(options *DashboardOptions) {
		options.APIKeyEnv = "AQP_LAUNCH_TEST_MISSING_KEY"
	})
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "key-12345"))
	if status != 503 {
		t.Fatalf("missing credential status = %d body=%s, want 503", status, body)
	}
	if strings.Contains(string(body), "AQP_LAUNCH_TEST_MISSING_KEY") {
		t.Fatalf("response leaked env name: %s", body)
	}
	if calls.Load() != 0 {
		t.Fatalf("runner calls = %d, want 0", calls.Load())
	}
}

func TestLaunchRejectsContainerOAuthCampaign(t *testing.T) {
	root := t.TempDir()
	manifest := `{"version":1,"tasks":[{"id":"t","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}]}}],"agents":[{"id":"a","kind":"antigravity"}],"models":["gemini-x"]}`
	writeLaunchFile(t, filepath.Join(root, "campaign.json"), manifest)
	var calls atomic.Int64
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		calls.Add(1)
		return completedResults(), nil
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "gemini-x", "key-12345"))
	if status != 400 {
		t.Fatalf("antigravity status = %d body=%s, want 400", status, body)
	}
	if !strings.Contains(string(body), "interactive container OAuth") {
		t.Fatalf("unexpected message: %s", body)
	}
	if calls.Load() != 0 {
		t.Fatalf("runner calls = %d, want 0", calls.Load())
	}
}

func TestLaunchErrorRedactsCredential(t *testing.T) {
	const secret = "sk-live-super-secret-value"
	t.Setenv("OPENROUTER_API_KEY", secret)
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return nil, fmt.Errorf("gateway rejected credential %s", secret)
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "key-12345"))
	if status != 202 {
		t.Fatalf("launch status = %d body=%s", status, body)
	}
	snapshot := waitForJob(t, client, dash, jobIDFromResponse(t, body))
	if snapshot.Status != jobStatusFailed {
		t.Fatalf("status = %q, want failed", snapshot.Status)
	}
	if strings.Contains(snapshot.Error, secret) {
		t.Fatalf("snapshot leaked credential: %s", snapshot.Error)
	}
	if !strings.Contains(snapshot.Error, "[redacted]") {
		t.Fatalf("snapshot error was not sanitized: %s", snapshot.Error)
	}
}

func TestLaunchJobSnapshot(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return completedResults(), nil
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "key-12345"))
	if status != 202 {
		t.Fatalf("launch status = %d body=%s", status, body)
	}
	jobID := jobIDFromResponse(t, body)
	waitForJob(t, client, dash, jobID)
	status, snapshotBody, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/jobs/"+jobID, "", "", "", "")
	if status != 200 {
		t.Fatalf("snapshot status = %d", status)
	}
	var raw map[string]any
	if err := json.Unmarshal(snapshotBody, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"job_id", "status", "benchmark_id", "model", "planned_runs", "finished_runs", "completed_runs", "created_at", "started_at", "finished_at"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("snapshot missing %q: %s", key, snapshotBody)
		}
	}
	if status, _, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/jobs/does-not-exist", "", "", "", ""); status != 404 {
		t.Fatalf("unknown job status = %d, want 404", status)
	}
}

func TestLaunchShutdownCancelsJobs(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	tempRoot := t.TempDir()
	started := make(chan struct{})
	canceled := make(chan struct{})
	var once sync.Once
	runner := func(ctx context.Context, _ Record, _ *Store, _ RunOptions) ([]Record, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}
	dash := newLaunchDashboard(t, root, runner, func(options *DashboardOptions) {
		options.tempRoot = tempRoot
	})
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "key-12345"))
	if status != 202 {
		t.Fatalf("launch status = %d body=%s", status, body)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not start")
	}
	if matches, _ := filepath.Glob(filepath.Join(tempRoot, "aqp-bench-launch-*")); len(matches) == 0 {
		t.Fatal("temp dir missing during run")
	}
	done := make(chan error, 1)
	go func() { done <- dash.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after canceling jobs")
	}
	select {
	case <-canceled:
	default:
		t.Fatal("runner context was not canceled")
	}
	waitTempGone(t, tempRoot)
}

func postLaunchWithHeaders(t *testing.T, client *http.Client, dash *Dashboard, token, body string, headers map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, dash.URL+"/api/launch", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

// Accepted Fetch Metadata: same-origin and none (user-initiated) pass; cross-site
// and same-site are rejected; absent Sec-Fetch-Site and Origin (non-browser
// clients) pass because the CSRF token still gates them.
func TestLaunchFetchMetadata(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return completedResults(), nil
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	for i, tt := range []struct {
		site string
		want int
	}{{"cross-site", 403}, {"same-site", 403}, {"same-origin", 202}, {"none", 202}} {
		body := launchBody("campaign", "model/x", fmt.Sprintf("fetch-meta-key-%d", i))
		if got := postLaunchWithHeaders(t, client, dash, token, body, map[string]string{"Sec-Fetch-Site": tt.site}); got != tt.want {
			t.Errorf("Sec-Fetch-Site %q status = %d, want %d", tt.site, got, tt.want)
		}
	}
}

func TestLaunchCSRFMetaAndCatalogFlag(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	dash := newLaunchDashboard(t, root, nil, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	if token != dash.csrfToken {
		t.Fatalf("meta token %q != dashboard token", token)
	}
	if status, _, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/csrf", "", "", "", ""); status != 404 {
		t.Fatalf("/api/csrf status = %d, want 404 (endpoint removed)", status)
	}
	status, body, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/catalog", "", "", "", "")
	var catalog struct {
		LaunchEnabled bool `json:"launch_enabled"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil || status != 200 || !catalog.LaunchEnabled {
		t.Fatalf("catalog status=%d launch_enabled=%v err=%v body=%s", status, catalog.LaunchEnabled, err, body)
	}
}

func TestLaunchStatusRequiresEveryPlannedRun(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	manifest := `{"version":1,"tasks":[{"id":"t","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}]}}],"agents":[{"id":"a","kind":"pi"}],"models":["original/model"],"trials":2}`
	writeLaunchFile(t, filepath.Join(root, "two", "campaign.json"), manifest)
	for _, tt := range []struct {
		name    string
		results []Record
		want    string
	}{
		{"one of two finished", resultsWithStatuses("completed"), jobStatusIncomplete},
		{"two finished one failed", resultsWithStatuses("completed", "failed"), jobStatusIncomplete},
		{"two of two completed", resultsWithStatuses("completed", "completed"), jobStatusCompleted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
				return tt.results, nil
			}, nil)
			client := newLaunchClient(t)
			token := csrfToken(t, client, dash)
			status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("two", "model/x", "status-key-123"))
			if status != 202 {
				t.Fatalf("launch status = %d body=%s", status, body)
			}
			snapshot := waitForJob(t, client, dash, jobIDFromResponse(t, body))
			if snapshot.Status != tt.want || snapshot.PlannedRuns != 2 {
				t.Fatalf("snapshot = %+v, want status %q planned 2", snapshot, tt.want)
			}
		})
	}
}

func TestLaunchIdempotencyKeyMismatchConflicts(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "first", "campaign.json"), `"original/model"`)
	writeCatalogCampaign(t, filepath.Join(root, "second", "campaign.json"), `"original/model"`)
	var calls atomic.Int64
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		calls.Add(1)
		return completedResults(), nil
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	post := func(body string) (int, []byte) {
		status, data, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body)
		return status, data
	}
	status, body := post(launchBody("first", "model/x", "shared-key-123"))
	if status != 202 {
		t.Fatalf("first status = %d body=%s", status, body)
	}
	jobID := jobIDFromResponse(t, body)
	waitForJob(t, client, dash, jobID)

	status, body = post(launchBody("first", "model/x", "shared-key-123"))
	if status != 200 || jobIDFromResponse(t, body) != jobID {
		t.Fatalf("same request status = %d body=%s, want replay of %s", status, body, jobID)
	}
	for name, mismatch := range map[string]string{
		"different model":     launchBody("first", "model/y", "shared-key-123"),
		"different benchmark": launchBody("second", "model/x", "shared-key-123"),
	} {
		status, body = post(mismatch)
		if status != 409 || !strings.Contains(string(body), `"error"`) {
			t.Errorf("%s status = %d body=%s, want 409 JSON error", name, status, body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("runner calls = %d, want 1", calls.Load())
	}
}

// A failed preparation must never hand out a job ID: concurrent callers with
// the same key all get the preparation error, and the key stays usable.
func TestLaunchFailedPreparationLeavesNoPhantomJob(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	t.Setenv("AQP_LAUNCH_TEST_LATE_KEY", "")
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return completedResults(), nil
	}, func(options *DashboardOptions) { options.APIKeyEnv = "AQP_LAUNCH_TEST_LATE_KEY" })
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	body := launchBody("campaign", "model/x", "phantom-key-123")
	var wait sync.WaitGroup
	statuses := make(chan int, 16)
	for i := 0; i < 16; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			status, _, _, err := sendLaunch(client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body)
			if err != nil {
				status = -1
			}
			statuses <- status
		}()
	}
	wait.Wait()
	close(statuses)
	for status := range statuses {
		if status != 503 {
			t.Errorf("status = %d, want 503 for every caller (no phantom job)", status)
		}
	}
	t.Setenv("AQP_LAUNCH_TEST_LATE_KEY", "now-configured")
	status, response, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", body)
	if status != 202 {
		t.Fatalf("retry with the same key status = %d body=%s, want 202", status, response)
	}
	waitForJob(t, client, dash, jobIDFromResponse(t, response))
}

func TestLaunchCustomModelPolicy(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	runner := func(context.Context, Record, *Store, RunOptions) ([]Record, error) { return completedResults(), nil }

	t.Run("custom models disallowed", func(t *testing.T) {
		dash := newLaunchDashboard(t, root, runner, func(options *DashboardOptions) { options.disallowCustomModel = true })
		client := newLaunchClient(t)
		token := csrfToken(t, client, dash)
		status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "other/custom", "policy-key-1"))
		if status != 400 || !strings.Contains(string(body), "Custom models are not allowed") {
			t.Fatalf("custom model status = %d body=%s, want 400 policy error", status, body)
		}
		status, body, _ = doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "original/model", "policy-key-2"))
		if status != 202 {
			t.Fatalf("catalog model status = %d body=%s, want 202", status, body)
		}
		waitForJob(t, client, dash, jobIDFromResponse(t, body))
		_, catalog, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/catalog", "", "", "", "")
		if !strings.Contains(string(catalog), `"allow_custom_model":false`) {
			t.Fatalf("catalog does not reflect policy: %s", catalog)
		}
	})
	t.Run("catalog unavailable says why", func(t *testing.T) {
		dash := newLaunchDashboard(t, root, runner, func(options *DashboardOptions) {
			options.disallowCustomModel = true
			options.ModelFetcher = func(context.Context) ([]string, error) { return nil, errors.New("offline") }
		})
		client := newLaunchClient(t)
		token := csrfToken(t, client, dash)
		status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "other/custom", "policy-key-4"))
		if status != 400 || !strings.Contains(string(body), "model catalog is unavailable") || !strings.Contains(string(body), "campaign's own models") {
			t.Fatalf("unavailable catalog: status = %d body=%s, want a 400 that names the unavailable catalog", status, body)
		}
		status, body, _ = doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "original/model", "policy-key-5"))
		if status != 202 {
			t.Fatalf("manifest model with an unavailable catalog: status = %d body=%s, want 202", status, body)
		}
		waitForJob(t, client, dash, jobIDFromResponse(t, body))
	})
	t.Run("custom models allowed", func(t *testing.T) {
		dash := newLaunchDashboard(t, root, runner, nil)
		client := newLaunchClient(t)
		token := csrfToken(t, client, dash)
		status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "other/custom", "policy-key-3"))
		if status != 202 {
			t.Fatalf("custom model status = %d body=%s, want 202", status, body)
		}
		waitForJob(t, client, dash, jobIDFromResponse(t, body))
	})
}

func TestLaunchDistinguishesInvalidModelFromInvalidManifest(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return completedResults(), nil
	}, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "no-slash-model", "model-key-123"))
	if status != 400 {
		t.Fatalf("status = %d body=%s, want 400", status, body)
	}
	if !strings.Contains(string(body), "provider/model") || strings.Contains(string(body), "Invalid campaign manifest") {
		t.Fatalf("message must name the model problem: %s", body)
	}
}

func TestSanitizeLaunchError(t *testing.T) {
	const secret = "sk-live-super-secret-value"
	for _, tt := range []struct {
		name, in string
		banned   []string
		want     string
	}{
		{"unix path and key", "open /home/alice/.cache/aqp/artifacts/run-1.json: denied for " + secret, []string{"/home/alice", "artifacts", secret}, "[path]"},
		{"quoted tmp path", `write "/tmp/aqp-bench-launch-123/campaign.json" failed`, []string{"/tmp/", "aqp-bench-launch"}, "[path]"},
		{"windows path", `cannot read C:\Users\bob\AppData\x.json`, []string{`C:\Users`, "bob"}, "[path]"},
		{"plain text kept", "gateway returned 500 for original/model", nil, "original/model"},
		{"url kept", "GET https://openrouter.ai/api/v1 failed", nil, "https://openrouter.ai/api/v1"},
		{"no space after colon", "stat:/home/u/a/b: missing", []string{"/home/u"}, "[path]"},
		{"after comma", "tried a,/home/u/x", []string{"/home/u"}, "[path]"},
		{"windows forward slashes", "open C:/Users/bob/x.json", []string{"C:/Users", "bob"}, "[path]"},
		{"unc share", `read \\srv\share\secret.txt failed`, []string{`srv\share`, "secret.txt"}, "[path]"},
		{"file url", "load file:///home/u/x.json", []string{"/home/u"}, "[path]"},
		{"relative path", "open ./rel/dir/x.json", []string{"rel/dir"}, "[path]"},
		{"home tilde", "open ~/aqp/artifacts", []string{"~/aqp", "artifacts"}, "[path]"},
		{"path with spaces", "open /home/my user/a b/c: denied", []string{"/home/my", "user/a", "a b/c"}, "[path]"},
		{"model id kept", "model openai/gpt-4o rejected", nil, "openai/gpt-4o"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitizeLaunchError(tt.in, secret)
			for _, banned := range tt.banned {
				if strings.Contains(got, banned) {
					t.Errorf("%q leaked %q", got, banned)
				}
			}
			if !strings.Contains(got, tt.want) {
				t.Errorf("%q missing %q", got, tt.want)
			}
		})
	}
}

func TestLaunchJobErrorHidesHostPaths(t *testing.T) {
	const secret = "sk-live-super-secret-value"
	t.Setenv("OPENROUTER_API_KEY", secret)
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	tempRoot := t.TempDir()
	dash := newLaunchDashboard(t, root, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return nil, fmt.Errorf("cannot write %s/run.json using key %s under %s", tempRoot, secret, root)
	}, func(options *DashboardOptions) { options.tempRoot = tempRoot })
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", "model/x", "path-key-123"))
	if status != 202 {
		t.Fatalf("launch status = %d body=%s", status, body)
	}
	jobID := jobIDFromResponse(t, body)
	waitForJob(t, client, dash, jobID)
	_, raw, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/jobs/"+jobID, "", "", "", "")
	for _, leak := range []string{secret, tempRoot, root, os.TempDir()} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("job response leaked %q: %s", leak, raw)
		}
	}
}

func TestLaunchRetainsBoundedTerminalJobs(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	hold := make(chan struct{})
	holdStarted := make(chan struct{})
	var heldOnce sync.Once
	runner := func(ctx context.Context, campaign Record, _ *Store, _ RunOptions) ([]Record, error) {
		if stringsOf(campaign["models"])[0] == "model/held" {
			heldOnce.Do(func() { close(holdStarted) })
			select {
			case <-hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return completedResults(), nil
	}
	dash := newLaunchDashboard(t, root, runner, func(options *DashboardOptions) { options.maxRetainedJobs = 2 })
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	launch := func(model, key string) (int, string) {
		status, body, _ := doLaunchHTTP(t, client, http.MethodPost, dash.URL+"/api/launch", "application/json", token, "", launchBody("campaign", model, key))
		if status != 202 && status != 200 {
			return status, ""
		}
		return status, jobIDFromResponse(t, body)
	}
	_, heldID := launch("model/held", "held-key-123")
	<-holdStarted
	ids := []string{}
	for i := 0; i < 4; i++ {
		status, id := launch("model/x", fmt.Sprintf("retain-key-%d", i))
		if status != 202 {
			t.Fatalf("launch %d status = %d", i, status)
		}
		waitForJob(t, client, dash, id)
		ids = append(ids, id)
	}
	jobStatus := func(id string) int {
		status, _, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/jobs/"+id, "", "", "", "")
		return status
	}
	for _, id := range ids[:2] {
		if got := jobStatus(id); got != 404 {
			t.Errorf("oldest terminal job %s status = %d, want 404 (evicted)", id, got)
		}
	}
	for _, id := range ids[2:] {
		if got := jobStatus(id); got != 200 {
			t.Errorf("recent terminal job %s status = %d, want 200", id, got)
		}
	}
	if got := jobStatus(heldID); got != 200 {
		t.Errorf("active job status = %d, want 200 (never evicted)", got)
	}
	status, replayID := launch("model/x", "retain-key-0")
	if status != 202 || replayID == ids[0] {
		t.Errorf("evicted key status = %d id=%s, want a fresh 202 job, not a replay", status, replayID)
	}
	close(hold)
	waitForJob(t, client, dash, heldID)
}

func TestLaunchClientDisconnectDoesNotCancelJob(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-key")
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	started := make(chan struct{})
	release := make(chan struct{})
	var canceled atomic.Bool
	runner := func(ctx context.Context, _ Record, _ *Store, _ RunOptions) ([]Record, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			canceled.Store(true)
			return nil, ctx.Err()
		}
		return completedResults(), nil
	}
	dash := newLaunchDashboard(t, root, runner, nil)
	client := newLaunchClient(t)
	token := csrfToken(t, client, dash)
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dash.URL+"/api/launch", strings.NewReader(launchBody("campaign", "model/x", "disconnect-key-1")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 202 {
		t.Fatalf("launch status = %d body=%s", res.StatusCode, body)
	}
	jobID := jobIDFromResponse(t, body)
	<-started
	cancel() // the client goes away after acceptance
	time.Sleep(150 * time.Millisecond)
	if canceled.Load() {
		t.Fatal("canceling the HTTP request context canceled the background job")
	}
	close(release)
	if snapshot := waitForJob(t, client, dash, jobID); snapshot.Status != jobStatusCompleted {
		t.Fatalf("job status = %q, want completed", snapshot.Status)
	}
}
