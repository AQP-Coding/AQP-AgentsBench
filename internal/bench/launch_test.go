package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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

func csrfToken(t *testing.T, client *http.Client, dash *Dashboard) string {
	t.Helper()
	status, body, _ := doLaunchHTTP(t, client, http.MethodGet, dash.URL+"/api/csrf", "", "", "", "")
	if status != 200 {
		t.Fatalf("csrf status = %d body=%s", status, body)
	}
	var response struct {
		Token   string `json:"csrf_token"`
		Enabled bool   `json:"launch_enabled"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if response.Token == "" || !response.Enabled {
		t.Fatalf("bad csrf response: %s", body)
	}
	return response.Token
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
	if snapshot.Status != jobStatusCompleted || snapshot.CampaignID != "campaign-1" {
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
