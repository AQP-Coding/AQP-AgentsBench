package bench

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func dashboardGet(t *testing.T, client *http.Client, dash *Dashboard, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, dash.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data)
}

func TestDashboardLiveReadOnlyAndSafeDisplay(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Save(Record{"id": "run", "status": "running", "task": "<script>bad()</script>"}); err != nil {
		t.Fatal(err)
	}
	dash, err := NewDashboard(store, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer dash.Close()
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	request := func(path, method, host string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, dash.URL+path, nil)
		if host != "" {
			req.Host = host
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatal("missing headers")
		}
		return res.StatusCode, string(data)
	}
	status, body := request("/api/runs", "GET", "")
	var runs []Record
	if status != 200 || decodeJSON([]byte(body), &runs) != nil || runs[0]["status"] != "running" {
		t.Fatal(status, body)
	}
	if err := store.Save(Record{"id": "run", "status": "completed"}); err != nil {
		t.Fatal(err)
	}
	status, body = request("/api/runs/run", "GET", "")
	var run Record
	if status != 200 || decodeJSON([]byte(body), &run) != nil || run["status"] != "completed" {
		t.Fatal(status, body)
	}
	_, body = request("/", "GET", "")
	if strings.Contains(body, "<script>bad()") {
		t.Fatal("injected HTML")
	}
	_, body = request("/app.js", "GET", "")
	if !strings.Contains(body, "textContent") || strings.Contains(body, "innerHTML") {
		t.Fatal("unsafe display")
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if status, _ := request("/api/runs/run", method, ""); status != 405 {
			t.Fatal(method, status)
		}
	}
	if status, _ := request("/", "GET", "attacker.invalid"); status != 403 {
		t.Fatal(status)
	}
	for _, path := range []string{"/api/runs/missing", "/../../etc/passwd", "/api/runs/a/b"} {
		if status, _ := request(path, "GET", ""); status != 404 {
			t.Fatal(path, status)
		}
	}
}

func TestDashboardCatalogMetadataServed(t *testing.T) {
	root := t.TempDir()
	writeCatalogManifest(t, filepath.Join(root, "campaign.json"), `{"version":1,"tasks":[{"id":"t","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}],"timeout_seconds":75}}],"agents":[{"id":"a","kind":"pi"}],"models":["openai/gpt-5"],"trials":3,"concurrency":2,"limits":{"agent_seconds":30,"cost_usd":0.4}}`)
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	fetcher := func(context.Context) ([]string, error) { return []string{"openai/gpt-5"}, nil }
	dash, err := NewDashboardWithOptions(store, 0, DashboardOptions{BenchmarksRoot: root, ModelFetcher: fetcher})
	if err != nil {
		t.Fatal(err)
	}
	defer dash.Close()

	status, body := dashboardGet(t, newLaunchClient(t), dash, "/api/catalog")
	if status != 200 {
		t.Fatal(status, body)
	}
	for _, field := range []string{`"planned_runs":3`, `"trials":3`, `"concurrency":2`, `"max_cost_usd":0.4`, `"agent_seconds_limit":30`, `"timeout_seconds":75`} {
		if !strings.Contains(body, field) {
			t.Fatalf("catalog JSON missing %s: %s", field, body)
		}
	}
}

func TestDashboardLaunchUIHooksAndSafeScript(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"original/model"`)
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	fetcher := func(context.Context) ([]string, error) { return []string{"original/model"}, nil }
	readOnly, err := NewDashboardWithOptions(store, 0, DashboardOptions{BenchmarksRoot: t.TempDir(), ModelFetcher: fetcher})
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	withLaunch := newLaunchDashboard(t, root, nil, nil)
	client := newLaunchClient(t)

	for _, hook := range []string{
		`id="launch-section" hidden`,
		`id="benchmark"`,
		`id="benchmark-id"`,
		`id="model"`,
		`id="custom-model"`,
		`id="launch-button"`,
		`id="launch-preview"`,
		`id="job-status"`,
		`id="run-id"`,
		`id="copy-run-id"`,
		`billable`,
		`best-effort`,
	} {
		if !strings.Contains(mustDashboardPage(t, client, readOnly, "/"), hook) {
			t.Fatalf("read-only page missing hook %q", hook)
		}
	}
	if strings.Contains(mustDashboardPage(t, client, readOnly, "/"), "csrf-token") {
		t.Fatal("read-only page embedded a CSRF token")
	}
	if !strings.Contains(mustDashboardPage(t, client, withLaunch, "/"), `<meta name="csrf-token"`) {
		t.Fatal("launch page has no CSRF meta tag")
	}
	if status, body := dashboardGet(t, client, readOnly, "/api/catalog"); status != 200 || !strings.Contains(body, `"launch_enabled":false`) {
		t.Fatal(status, body)
	}
	if status, body := dashboardGet(t, client, withLaunch, "/api/catalog"); status != 200 || !strings.Contains(body, `"launch_enabled":true`) {
		t.Fatal(status, body)
	}

	status, script := dashboardGet(t, client, readOnly, "/app.js")
	if status != 200 {
		t.Fatal(status, script)
	}
	if !strings.Contains(script, "textContent") || strings.Contains(script, "innerHTML") {
		t.Fatal("dashboard script must only use safe textContent rendering")
	}
	for _, contract := range []string{
		`/api/catalog`,
		`/api/launch`,
		`X-CSRF-Token`,
		`newIdempotencyKey()`,
		`crypto.randomUUID`,
		`response.status === 200 || response.status === 202`,
		`/api/jobs/`,
		`sessionStorage.getItem('aqp-launch-job')`,
		`slice(0, 7)`,
		`prefixCounts`,
		`counts.get(prefix) <= 1`,
		`option.value = safeText(run.id)`,
		`AbortController`,
		`state.detailController.abort()`,
		`navigator.clipboard`,
		`seconds * 1000`,
		`Catalog unavailable; enter a benchmark ID and model to launch.`,
	} {
		if !strings.Contains(script, contract) {
			t.Fatalf("dashboard script missing contract %q", contract)
		}
	}
}

func mustDashboardPage(t *testing.T, client *http.Client, dash *Dashboard, path string) string {
	t.Helper()
	status, body := dashboardGet(t, client, dash, path)
	if status != 200 {
		t.Fatalf("GET %s status = %d body=%s", path, status, body)
	}
	return body
}
