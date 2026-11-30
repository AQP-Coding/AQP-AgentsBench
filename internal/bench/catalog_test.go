package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	if len(response.Benchmarks) != 1 || response.Benchmarks[0].ID != "devops-docker-size" || !response.Other || !reflect.DeepEqual(response.Models, []string{"google/gemini", "openai/gpt-5"}) || !response.ModelCatalogAvailable {
		t.Fatal(response)
	}
	if strings.Contains(body, "secret") {
		t.Fatalf("leak: %s", body)
	}
	available = false
	dash.mu.Lock()
	dash.catalogFetched = time.Time{}
	dash.mu.Unlock()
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
