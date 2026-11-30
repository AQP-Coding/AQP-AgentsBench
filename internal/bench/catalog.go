package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	openRouterModelsURL = "https://openrouter.ai/api/v1/models"
	catalogCacheTTL     = 10 * time.Minute
)

// CatalogBenchmark exposes a stable ID and human label, never a server path.
type CatalogBenchmark struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// DashboardOptions configures discovery; empty values select ./benchmarks and a bounded OpenRouter client.
type DashboardOptions struct {
	BenchmarksRoot string
	ModelFetcher   func(context.Context) ([]string, error)
}

type catalogResponse struct {
	Benchmarks            []CatalogBenchmark `json:"benchmarks"`
	Models                []string           `json:"models"`
	Other                 bool               `json:"other"`
	ModelCatalogAvailable bool               `json:"model_catalog_available"`
}

// DiscoverBenchmarks returns safe catalog entries under a benchmark root; invalid entries are skipped.
func DiscoverBenchmarks(root string) ([]CatalogBenchmark, error) {
	benchmarks, _, err := discoverCatalog(root)
	return benchmarks, err
}

func discoverCatalog(root string) ([]CatalogBenchmark, []string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, nil, err
	}
	benchmarks := []CatalogBenchmark{}
	models := map[string]bool{}
	// WalkDir uses Lstat and never follows symlinks; symlink entries are rejected below.
	walkErr := filepath.WalkDir(rootAbs, func(current string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry == nil {
			return nil
		}
		rel, err := filepath.Rel(rootAbs, current)
		if err != nil || escapesRoot(rel) {
			return skipEntry(entry)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return skipEntry(entry)
		}
		if rel == "." {
			return nil
		}
		for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
			if strings.HasPrefix(part, ".") {
				return skipEntry(entry)
			}
		}
		if entry.IsDir() {
			if strings.EqualFold(entry.Name(), "artifacts") || strings.EqualFold(entry.Name(), ".aqp-bench") {
				return filepath.SkipDir
			}
			return nil
		}
		id, ok := catalogID(rel, entry.Name())
		if !ok {
			return nil
		}
		campaign, err := LoadCampaign(current)
		if err != nil {
			return nil
		}
		label := strings.ReplaceAll(strings.ReplaceAll(id, "/", " / "), "-", " ")
		benchmarks = append(benchmarks, CatalogBenchmark{ID: id, Label: label})
		for _, model := range stringsOf(campaign["models"]) {
			models[model] = true
		}
		return nil
	})
	if walkErr != nil {
		return nil, nil, walkErr
	}
	sort.Slice(benchmarks, func(i, j int) bool { return benchmarks[i].ID < benchmarks[j].ID })
	return benchmarks, sortedKeys(models), nil
}

func skipEntry(entry os.DirEntry) error {
	if entry.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

func escapesRoot(rel string) bool {
	return rel == "" || strings.HasPrefix(filepath.ToSlash(rel), "../")
}

func catalogID(rel, name string) (string, bool) {
	dir := filepath.ToSlash(filepath.Dir(rel))
	if dir == "." {
		dir = ""
	}
	if name == "campaign.json" {
		if dir == "" {
			return "campaign", true
		}
		return dir, true
	}
	if strings.HasPrefix(name, "campaign-") && strings.HasSuffix(name, ".json") {
		stem := strings.TrimSuffix(name, ".json")
		if dir == "" {
			return stem, true
		}
		return dir + "/" + stem, true
	}
	return "", false
}

func sortedKeys(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func fetchOpenRouterModels(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterModelsURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected model catalog status")
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		return nil, err
	}
	models := map[string]bool{}
	for _, item := range payload.Data {
		if id := strings.TrimSpace(item.ID); strings.Contains(id, "/") {
			models[id] = true
		}
	}
	return sortedKeys(models), nil
}
