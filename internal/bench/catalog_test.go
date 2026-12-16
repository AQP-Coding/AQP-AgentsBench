package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeCatalogCampaign(t *testing.T, path, models string) {
	t.Helper()
	manifest := fmt.Sprintf(`{"version":1,"tasks":[{"id":"t","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}]}}],"agents":[{"id":"a","kind":"pi"}],"models":[%s]}`, models)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeCatalogManifest(t *testing.T, path, manifest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func catalogGet(t *testing.T, client *http.Client, dash *Dashboard, path, method, host string) (int, http.Header, catalogResponse, string) {
	t.Helper()
	req, err := http.NewRequest(method, dash.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var response catalogResponse
	if err := decodeJSON(data, &response); err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header.Clone(), response, string(data)
}

func resetCatalogCache(dash *Dashboard) {
	dash.catalog.mu.Lock()
	dash.catalog.fetchedAt = time.Time{}
	dash.catalog.failureAt = time.Time{}
	dash.catalog.cached = nil
	dash.catalog.mu.Unlock()
}

func TestDiscoverBenchmarksFiltersUnsafeEntries(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "devops-docker-size", "campaign.json"), `"openai/gpt-5"`)
	writeCatalogCampaign(t, filepath.Join(root, "test1", "campaign-deepseek.json"), `"anthropic/claude"`)
	writeCatalogCampaign(t, filepath.Join(root, ".hidden", "campaign.json"), `"hidden/model"`)
	writeCatalogCampaign(t, filepath.Join(root, "artifacts", "campaign.json"), `"artifacts/model"`)
	writeCatalogCampaign(t, filepath.Join(root, ".aqp-bench", "campaign.json"), `"state/model"`)
	writeCatalogCampaign(t, filepath.Join(root, "visible", ".campaign.json"), `"hidden-file/model"`)
	bad := filepath.Join(root, "bad")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "campaign.json"), []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := DiscoverBenchmarks(root)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, entry := range got {
		ids = append(ids, entry.ID)
		if filepath.IsAbs(entry.ID) || filepath.IsAbs(entry.Label) || strings.Contains(entry.ID, root) || strings.Contains(entry.Label, root) || entry.Label == "" {
			t.Fatalf("unsafe entry: %+v", entry)
		}
	}
	wantIDs := []string{"devops-docker-size", "test1/campaign-deepseek"}
	wantModels := []string{"anthropic/claude", "openai/gpt-5"}
	if !reflect.DeepEqual(ids, wantIDs) {
		t.Fatalf("ids=%v", ids)
	}
	_, models, err := discoverCatalog(root)
	if err != nil || !reflect.DeepEqual(models, wantModels) {
		t.Fatal(models, err)
	}

	t.Run("symlink escapes are excluded", func(t *testing.T) {
		outside := t.TempDir()
		writeCatalogCampaign(t, filepath.Join(outside, "campaign.json"), `"outside/model"`)
		target, err := filepath.Rel(root, outside)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, "escape")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		alias := filepath.Join(root, "alias")
		if err := os.MkdirAll(alias, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "campaign.json"), filepath.Join(alias, "campaign.json")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		benchmarks, models, err := discoverCatalog(root)
		if err != nil || len(benchmarks) != 2 || !reflect.DeepEqual(models, wantModels) {
			t.Fatalf("symlink leak: %+v %v %v", benchmarks, models, err)
		}
	})
}

func TestDiscoverBenchmarksLabelsAndDuplicateIDs(t *testing.T) {
	root := t.TempDir()
	// A root campaign.json and a campaign/ directory both resolve to ID "campaign".
	writeCatalogCampaign(t, filepath.Join(root, "campaign.json"), `"root/model"`)
	writeCatalogCampaign(t, filepath.Join(root, "campaign", "campaign.json"), `"nested/model"`)
	writeCatalogCampaign(t, filepath.Join(root, "test1", "campaign-deepseek.json"), `"anthropic/claude"`)

	benchmarks, models, err := discoverCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(benchmarks) != 2 {
		t.Fatalf("duplicate IDs not collapsed: %+v", benchmarks)
	}
	byID := map[string]string{}
	for _, entry := range benchmarks {
		byID[entry.ID] = entry.Label
	}
	if byID["campaign"] != "campaign" {
		t.Fatalf("campaign label = %q", byID["campaign"])
	}
	if byID["test1/campaign-deepseek"] != "test1 / deepseek" {
		t.Fatalf("campaign- prefix not stripped: %q", byID["test1/campaign-deepseek"])
	}
	wantModels := []string{"anthropic/claude", "nested/model", "root/model"}
	if !reflect.DeepEqual(models, wantModels) {
		t.Fatalf("models = %v", models)
	}
}

func TestDiscoverBenchmarksPreviewMetadata(t *testing.T) {
	root := t.TempDir()
	writeCatalogManifest(t, filepath.Join(root, "devops-docker-size", "campaign.json"), `{"version":1,"tasks":[{"id":"first","prompt":"p","image":"private/image:secret","evaluation":{"tests":[{"id":"x","score":1,"command":["secret-command-flag"]}],"timeout_seconds":120}},{"id":"second","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}],"timeout_seconds":60}}],"agents":[{"id":"a","kind":"pi"}],"models":["openai/gpt-5"],"harnesses":[{"id":"h1","mode":"explicit"},{"id":"h2","mode":"explicit"}],"trials":2,"concurrency":3,"limits":{"agent_seconds":45,"cost_usd":0.75}}`)
	writeCatalogManifest(t, filepath.Join(root, "test1", "campaign-deepseek.json"), `{"version":1,"tasks":[{"id":"t","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}],"timeout_seconds":90}}],"agents":[{"id":"a","kind":"pi"}],"models":["anthropic/claude"],"trials":4,"concurrency":2,"limits":{"cost_usd":0.25}}`)

	got, err := DiscoverBenchmarks(root)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]CatalogBenchmark{}
	for _, entry := range got {
		byID[entry.ID] = entry
	}
	if len(byID) != 2 {
		t.Fatalf("benchmarks = %+v", got)
	}
	rootEntry := byID["devops-docker-size"]
	if rootEntry.Label != "devops-docker-size" || rootEntry.PlannedRuns != 8 || rootEntry.Trials != 2 || rootEntry.Concurrency != 3 || rootEntry.MaxCostUSD != 0.75 || rootEntry.AgentSecondsLimit != 45 || rootEntry.TimeoutSeconds != 120 {
		t.Fatalf("campaign.json metadata = %+v", rootEntry)
	}
	namedEntry := byID["test1/campaign-deepseek"]
	if namedEntry.Label != "test1 / deepseek" || namedEntry.PlannedRuns != 4 || namedEntry.Trials != 4 || namedEntry.Concurrency != 2 || namedEntry.MaxCostUSD != 0.25 || namedEntry.AgentSecondsLimit != 0 || namedEntry.TimeoutSeconds != 90 {
		t.Fatalf("campaign-deepseek.json metadata = %+v", namedEntry)
	}
}

func TestDiscoverBenchmarksMissingRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	benchmarks, models, err := discoverCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if benchmarks == nil || len(benchmarks) != 0 || models == nil || len(models) != 0 {
		t.Fatalf("want empty non-nil catalog, got %+v %v", benchmarks, models)
	}
}

func TestCatalogEndpointReadOnlyAndModels(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "devops-docker-size", "campaign.json"), `"openai/gpt-5"`)
	available := true
	fetcher := func(context.Context) ([]string, error) {
		if !available {
			return nil, errors.New("upstream key=secret")
		}
		return []string{"openai/gpt-5", "google/gemini"}, nil
	}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dash, err := NewDashboardWithOptions(store, 0, DashboardOptions{BenchmarksRoot: root, ModelFetcher: fetcher})
	if err != nil {
		t.Fatal(err)
	}
	defer dash.Close()
	client := &http.Client{}

	status, headers, response, body := catalogGet(t, client, dash, "/api/catalog", "GET", "")
	if status != 200 || headers.Get("Cache-Control") != "no-store" || headers.Get("X-Content-Type-Options") != "nosniff" || headers.Get("Content-Security-Policy") == "" {
		t.Fatal(status, headers, body)
	}
	if len(response.Benchmarks) != 1 || response.Benchmarks[0].ID != "devops-docker-size" || response.Benchmarks[0].PlannedRuns != 1 || response.Benchmarks[0].Trials != 1 || response.Benchmarks[0].Concurrency != 1 || !response.AllowCustomModel || !reflect.DeepEqual(response.Models, []string{"google/gemini", "openai/gpt-5"}) || !response.ModelCatalogAvailable {
		t.Fatal(response)
	}
	if strings.Contains(body, "secret") {
		t.Fatalf("leak: %s", body)
	}
	available = false
	resetCatalogCache(dash)
	status, _, response, body = catalogGet(t, client, dash, "/api/catalog", "GET", "")
	if status != 200 || !reflect.DeepEqual(response.Models, []string{"openai/gpt-5"}) || response.ModelCatalogAvailable || strings.Contains(body, "secret") {
		t.Fatal(status, response, body)
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if status, _, _, _ := catalogGet(t, client, dash, "/api/catalog", method, ""); status != 405 {
			t.Fatal(method, status)
		}
	}
	if status, _, _, _ := catalogGet(t, client, dash, "/api/catalog", "GET", "attacker.invalid"); status != 403 {
		t.Fatal(status)
	}
	if status, _, _, _ := catalogGet(t, client, dash, "/api/catalog/extra", "GET", ""); status != 404 {
		t.Fatal(status)
	}
}

func TestCatalogEndpointIncludesPreviewMetadata(t *testing.T) {
	root := t.TempDir()
	writeCatalogManifest(t, filepath.Join(root, "campaign.json"), `{"version":1,"tasks":[{"id":"t","prompt":"p","image":"private/image:secret","evaluation":{"tests":[{"id":"x","score":1,"command":["secret-command-flag"]}],"timeout_seconds":120}}],"agents":[{"id":"a","kind":"pi"}],"models":["openai/gpt-5"],"trials":2,"concurrency":3,"limits":{"agent_seconds":45,"cost_usd":0.75}}`)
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

	status, _, response, body := catalogGet(t, &http.Client{}, dash, "/api/catalog", "GET", "")
	if status != 200 || len(response.Benchmarks) != 1 {
		t.Fatal(status, response, body)
	}
	entry := response.Benchmarks[0]
	if entry.PlannedRuns != 2 || entry.Trials != 2 || entry.Concurrency != 3 || entry.MaxCostUSD != 0.75 || entry.AgentSecondsLimit != 45 || entry.TimeoutSeconds != 120 {
		t.Fatalf("catalog metadata = %+v", entry)
	}
	for _, field := range []string{`"planned_runs":2`, `"trials":2`, `"concurrency":3`, `"max_cost_usd":0.75`, `"agent_seconds_limit":45`, `"timeout_seconds":120`} {
		if !strings.Contains(body, field) {
			t.Fatalf("catalog JSON missing %s: %s", field, body)
		}
	}
	for _, leak := range []string{"secret-command-flag", "private/image:secret", "OPENROUTER_API_KEY"} {
		if strings.Contains(body, leak) {
			t.Fatalf("catalog leaked %q: %s", leak, body)
		}
	}
}

func TestCatalogEndpointCachesWithinTTL(t *testing.T) {
	root := t.TempDir()
	writeCatalogCampaign(t, filepath.Join(root, "task", "campaign.json"), `"manifest/model"`)
	var calls atomic.Int64
	fetcher := func(context.Context) ([]string, error) {
		calls.Add(1)
		return []string{"openai/gpt-5"}, nil
	}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dash, err := NewDashboardWithOptions(store, 0, DashboardOptions{BenchmarksRoot: root, ModelFetcher: fetcher})
	if err != nil {
		t.Fatal(err)
	}
	defer dash.Close()
	client := &http.Client{}
	for i := 0; i < 3; i++ {
		status, _, response, body := catalogGet(t, client, dash, "/api/catalog", "GET", "")
		if status != 200 || !response.ModelCatalogAvailable || !response.AllowCustomModel {
			t.Fatal(i, status, response, body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("fetcher calls = %d, want 1 within TTL", calls.Load())
	}
}

func TestCatalogEndpointMissingRootIsEmpty(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	fetcher := func(context.Context) ([]string, error) { return nil, nil }
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dash, err := NewDashboardWithOptions(store, 0, DashboardOptions{BenchmarksRoot: root, ModelFetcher: fetcher})
	if err != nil {
		t.Fatal(err)
	}
	defer dash.Close()
	status, _, response, body := catalogGet(t, &http.Client{}, dash, "/api/catalog", "GET", "")
	if status != 200 || len(response.Benchmarks) != 0 || !strings.Contains(body, `"benchmarks":[]`) {
		t.Fatal(status, response, body)
	}
}

func TestModelCatalogCachesWithinTTL(t *testing.T) {
	now := time.Unix(0, 0)
	calls := 0
	catalog := &modelCatalog{
		now:        func() time.Time { return now },
		ttl:        time.Minute,
		failureTTL: 30 * time.Second,
		fetch: func(context.Context) ([]string, error) {
			calls++
			return []string{"openai/gpt-5"}, nil
		},
	}
	first, ok := catalog.Models(context.Background(), []string{"manifest/model"})
	if !ok || calls != 1 || !reflect.DeepEqual(first, []string{"manifest/model", "openai/gpt-5"}) {
		t.Fatalf("first: %v %v %d", first, ok, calls)
	}
	now = now.Add(30 * time.Second)
	second, ok := catalog.Models(context.Background(), []string{"manifest/model"})
	if !ok || calls != 1 || !reflect.DeepEqual(second, first) {
		t.Fatalf("cached: %v %v %d", second, ok, calls)
	}
	now = now.Add(time.Minute)
	third, ok := catalog.Models(context.Background(), []string{"manifest/model"})
	if !ok || calls != 2 || !reflect.DeepEqual(third, first) {
		t.Fatalf("expired: %v %v %d", third, ok, calls)
	}
}

func TestModelCatalogFailureBackoff(t *testing.T) {
	now := time.Unix(0, 0)
	calls := 0
	fail := true
	catalog := &modelCatalog{
		now:        func() time.Time { return now },
		ttl:        time.Minute,
		failureTTL: 30 * time.Second,
		fetch: func(context.Context) ([]string, error) {
			calls++
			if fail {
				return nil, errors.New("upstream key=secret")
			}
			return []string{"openai/gpt-5"}, nil
		},
	}
	models, ok := catalog.Models(context.Background(), []string{"manifest/model"})
	if ok || calls != 1 || !reflect.DeepEqual(models, []string{"manifest/model"}) {
		t.Fatalf("failure: %v %v %d", models, ok, calls)
	}
	now = now.Add(10 * time.Second)
	models, ok = catalog.Models(context.Background(), []string{"manifest/model"})
	if ok || calls != 1 || !reflect.DeepEqual(models, []string{"manifest/model"}) {
		t.Fatalf("backoff: %v %v %d", models, ok, calls)
	}
	now = now.Add(25 * time.Second)
	fail = false
	models, ok = catalog.Models(context.Background(), []string{"manifest/model"})
	if !ok || calls != 2 || !reflect.DeepEqual(models, []string{"manifest/model", "openai/gpt-5"}) {
		t.Fatalf("retry: %v %v %d", models, ok, calls)
	}
}

func TestModelCatalogCoalescesConcurrentFetches(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	catalog := &modelCatalog{
		now:        time.Now,
		ttl:        time.Minute,
		failureTTL: 30 * time.Second,
		fetch: func(context.Context) ([]string, error) {
			calls.Add(1)
			close(started)
			<-release
			return []string{"openai/gpt-5"}, nil
		},
	}
	const waiters = 8
	results := make(chan []string, waiters)
	for i := 0; i < waiters; i++ {
		go func() {
			models, ok := catalog.Models(context.Background(), nil)
			if !ok {
				results <- nil
				return
			}
			results <- models
		}()
	}
	<-started
	close(release)
	for i := 0; i < waiters; i++ {
		if models := <-results; !reflect.DeepEqual(models, []string{"openai/gpt-5"}) {
			t.Fatalf("waiter %d got %v", i, models)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("fetch calls = %d, want 1", calls.Load())
	}
}

func TestFetchOpenRouterModelsFrom(t *testing.T) {
	t.Run("filters non-provider ids", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"data":[{"id":"openai/gpt-5"},{"id":"bare"},{"id":"  google/gemini  "},{"id":""},{"id":"openai/gpt-5"}]}`)
		}))
		defer server.Close()
		models, err := fetchOpenRouterModelsFrom(context.Background(), server.Client(), server.URL)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"google/gemini", "openai/gpt-5"}
		if !reflect.DeepEqual(models, want) {
			t.Fatalf("got %v want %v", models, want)
		}
	})

	t.Run("non-200 errors", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer server.Close()
		if _, err := fetchOpenRouterModelsFrom(context.Background(), server.Client(), server.URL); err == nil {
			t.Fatal("want error on non-200")
		}
	})

	t.Run("malformed JSON errors", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"data":`)
		}))
		defer server.Close()
		if _, err := fetchOpenRouterModelsFrom(context.Background(), server.Client(), server.URL); err == nil {
			t.Fatal("want error on malformed JSON")
		}
	})

	t.Run("body over cap errors", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"data":[]}`)
			_, _ = io.WriteString(w, strings.Repeat(" ", catalogBodyLimit))
		}))
		defer server.Close()
		if _, err := fetchOpenRouterModelsFrom(context.Background(), server.Client(), server.URL); err == nil {
			t.Fatal("want error on oversized body")
		}
	})

	t.Run("redirects are not followed", func(t *testing.T) {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"data":[{"id":"redirect/model"}]}`)
		}))
		defer target.Close()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		defer server.Close()
		if _, err := fetchOpenRouterModelsFrom(context.Background(), newOpenRouterClient(), server.URL); err == nil {
			t.Fatal("want error when a redirect is returned")
		}
	})
}

func TestOpenRouterClientHygiene(t *testing.T) {
	client := newOpenRouterClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Fatalf("transport must disable ambient proxy, got %#v", client.Transport)
	}
	if !transport.DisableKeepAlives {
		t.Fatal("one-shot catalog fetches must disable keep-alives")
	}
	if client.Timeout != catalogFetchTimeout {
		t.Fatalf("timeout = %v, want %v", client.Timeout, catalogFetchTimeout)
	}
	req, err := http.NewRequest(http.MethodGet, "https://example.invalid/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CheckRedirect(req, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("redirect policy = %v, want http.ErrUseLastResponse", err)
	}
}
