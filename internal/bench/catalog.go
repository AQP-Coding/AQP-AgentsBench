package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	openRouterModelsURL = "https://openrouter.ai/api/v1/models"
	catalogCacheTTL     = 10 * time.Minute
	catalogFailureTTL   = 30 * time.Second
	// catalogBodyLimit bounds the upstream models payload so a hostile or broken
	// endpoint cannot force unbounded allocation.
	catalogBodyLimit    = 2 << 20
	catalogFetchTimeout = 3 * time.Second
)

// CatalogBenchmark exposes a stable ID, human label, and safe run-preview
// metadata, never a server path, command, URL, environment name, or credential.
type CatalogBenchmark struct {
	ID                string  `json:"id"`
	Label             string  `json:"label"`
	PlannedRuns       int     `json:"planned_runs"`
	Trials            int     `json:"trials"`
	Concurrency       int     `json:"concurrency"`
	MaxCostUSD        float64 `json:"max_cost_usd,omitempty"`
	AgentSecondsLimit float64 `json:"agent_seconds_limit,omitempty"`
	TimeoutSeconds    float64 `json:"timeout_seconds,omitempty"`
}

// DashboardOptions configures discovery and the opt-in launch surface. Empty
// values select ./benchmarks, a bounded OpenRouter client, and a read-only
// dashboard with launch disabled.
type DashboardOptions struct {
	BenchmarksRoot string
	ModelFetcher   func(context.Context) ([]string, error)
	// EnableLaunch exposes POST /api/launch and server-owned background jobs.
	// The zero value keeps the dashboard read-only.
	EnableLaunch bool
	// APIKeyEnv names the environment variable resolved server-side for a launch
	// that needs the model gateway. Empty selects OPENROUTER_API_KEY.
	APIKeyEnv string
	// RunCampaign overrides the campaign runner; nil selects RunCampaign. Tests
	// inject a stub so launch never touches Docker or the network.
	RunCampaign func(context.Context, Record, *Store, RunOptions) ([]Record, error)
	// MaxActiveJobs bounds queued/running jobs; values <= 0 select 4.
	MaxActiveJobs int
	// tempRoot overrides the parent directory for per-launch temporary manifests.
	// It is empty in production (system temp directory) and set by tests.
	tempRoot string
	// disallowCustomModel restricts launches to catalog models (manifest presets
	// and the fetched list). The zero value keeps allowCustomModel.
	disallowCustomModel bool
	// maxRetainedJobs bounds terminal launch jobs kept in memory; <= 0 selects
	// defaultMaxRetainedJobs. Tests lower it.
	maxRetainedJobs int
}

type catalogResponse struct {
	Benchmarks            []CatalogBenchmark `json:"benchmarks"`
	Models                []string           `json:"models"`
	AllowCustomModel      bool               `json:"allow_custom_model"`
	LaunchEnabled         bool               `json:"launch_enabled"`
	ModelCatalogAvailable bool               `json:"model_catalog_available"`
}

// allowCustomModel is the default model policy: a launch may submit a model
// that is not a discovered preset. Dashboard.allowCustomModel carries the value
// that /api/catalog reports and the launch endpoint enforces.
const allowCustomModel = true

// defaultBenchmarksRoot is where the dashboard and the TUI look for campaigns.
const defaultBenchmarksRoot = "./benchmarks"

// DiscoverBenchmarks returns safe catalog entries under a benchmark root; invalid entries are skipped.
func DiscoverBenchmarks(root string) ([]CatalogBenchmark, error) {
	benchmarks, _, err := discoverCatalog(root)
	return benchmarks, err
}

func discoverCatalog(root string) ([]CatalogBenchmark, []string, error) {
	benchmarks, _, models, err := scanCatalog(root)
	return benchmarks, models, err
}

// scanCatalog walks the benchmark root once. Besides the catalog entries and
// model presets it returns a catalog-ID-to-manifest-path map; the launch endpoint
// uses the map to resolve a client-supplied ID without ever accepting filesystem
// paths from the client.
func scanCatalog(root string) ([]CatalogBenchmark, map[string]string, []string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, nil, nil, err
	}
	benchmarks := []CatalogBenchmark{}
	paths := map[string]string{}
	seen := map[string]bool{}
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
		// Distinct files may resolve to the same catalog ID (for example a root
		// campaign.json and a campaign/ directory). Keep the first deterministically
		// and still merge every file's manifest models.
		if !seen[id] {
			seen[id] = true
			benchmarks = append(benchmarks, catalogPreview(id, campaign))
			paths[id] = current
		}
		for _, model := range stringsOf(campaign["models"]) {
			models[model] = true
		}
		return nil
	})
	if walkErr != nil {
		if errors.Is(walkErr, os.ErrNotExist) {
			// A missing root is an empty catalog, not a server error; runs create it lazily.
			return []CatalogBenchmark{}, map[string]string{}, []string{}, nil
		}
		return nil, nil, nil, walkErr
	}
	sort.Slice(benchmarks, func(i, j int) bool { return benchmarks[i].ID < benchmarks[j].ID })
	return benchmarks, paths, sortedKeys(models), nil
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

// catalogLabel derives a readable label from an exact, unchanged catalog ID.
// The technical "campaign-" prefix is stripped per path segment so
// "test1/campaign-deepseek" reads as "test1 / deepseek" while the ID stays exact.
func catalogLabel(id string) string {
	parts := strings.Split(id, "/")
	for i, part := range parts {
		part = strings.ReplaceAll(part, "-", " ")
		for strings.HasPrefix(part, "campaign ") {
			part = strings.TrimPrefix(part, "campaign ")
		}
		parts[i] = strings.TrimSpace(part)
	}
	return strings.Join(parts, " / ")
}

// catalogPreview derives non-sensitive preview metadata from a validated
// manifest. Planned runs assume the single model a dashboard launch selects;
// no file paths, commands, images, URLs, or environment values are exported.
func catalogPreview(id string, campaign Record) CatalogBenchmark {
	trials := int(number(campaign["trials"]))
	preview := CatalogBenchmark{
		ID:          id,
		Label:       catalogLabel(id),
		PlannedRuns: len(records(campaign["tasks"])) * len(records(campaign["agents"])) * len(records(campaign["harnesses"])) * trials,
		Trials:      trials,
		Concurrency: int(number(campaign["concurrency"])),
	}
	limits := object(campaign["limits"])
	preview.MaxCostUSD = number(limits["cost_usd"])
	preview.AgentSecondsLimit = number(limits["agent_seconds"])
	for _, task := range records(campaign["tasks"]) {
		if seconds := number(object(task["evaluation"])["timeout_seconds"]); seconds > preview.TimeoutSeconds {
			preview.TimeoutSeconds = seconds
		}
	}
	return preview
}

func sortedKeys(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// mergeModels returns the sorted union of several model lists, ignoring blanks.
func mergeModels(groups ...[]string) []string {
	values := map[string]bool{}
	for _, group := range groups {
		for _, model := range group {
			if model != "" {
				values[model] = true
			}
		}
	}
	return sortedKeys(values)
}

// modelCatalog caches upstream model IDs, coalesces concurrent fetches, and
// backs off briefly after failures. Network I/O never runs under its mutex.
type modelCatalog struct {
	now        func() time.Time
	ttl        time.Duration
	failureTTL time.Duration
	fetch      func(context.Context) ([]string, error)

	mu          sync.Mutex
	cached      []string
	fetchedAt   time.Time
	failureAt   time.Time
	inflight    chan struct{}
	inflightErr error
}

func newModelCatalog(fetch func(context.Context) ([]string, error)) *modelCatalog {
	return &modelCatalog{
		now:        time.Now,
		ttl:        catalogCacheTTL,
		failureTTL: catalogFailureTTL,
		fetch:      fetch,
	}
}

// Models returns the manifest models merged with the cached upstream catalog.
// It reports available=false after a fetch failure so callers can signal that
// the list is manifest-only. Concurrent callers share a single in-flight fetch.
func (c *modelCatalog) Models(ctx context.Context, manifestModels []string) ([]string, bool) {
	c.mu.Lock()
	now := c.now()
	if !c.fetchedAt.IsZero() && now.Sub(c.fetchedAt) < c.ttl {
		cached := append([]string(nil), c.cached...)
		c.mu.Unlock()
		return mergeModels(manifestModels, cached), true
	}
	if !c.failureAt.IsZero() && now.Sub(c.failureAt) < c.failureTTL {
		c.mu.Unlock()
		return mergeModels(manifestModels), false
	}
	if c.inflight != nil {
		wait := c.inflight
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return mergeModels(manifestModels), false
		}
		c.mu.Lock()
		cached := append([]string(nil), c.cached...)
		err := c.inflightErr
		c.mu.Unlock()
		if err != nil {
			return mergeModels(manifestModels), false
		}
		return mergeModels(manifestModels, cached), true
	}
	wait := make(chan struct{})
	c.inflight = wait
	c.inflightErr = nil
	c.mu.Unlock()

	models, err := c.fetch(ctx)

	c.mu.Lock()
	c.inflight = nil
	c.inflightErr = err
	if err != nil {
		c.failureAt = c.now()
	} else {
		c.cached = models
		c.fetchedAt = c.now()
		c.failureAt = time.Time{}
	}
	close(wait)
	c.mu.Unlock()
	if err != nil {
		return mergeModels(manifestModels), false
	}
	return mergeModels(manifestModels, models), true
}

func newOpenRouterClient() *http.Client {
	return &http.Client{
		Timeout: catalogFetchTimeout,
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func fetchOpenRouterModels(ctx context.Context) ([]string, error) {
	return fetchOpenRouterModelsFrom(ctx, newOpenRouterClient(), openRouterModelsURL)
}

// fetchOpenRouterModelsFrom fetches provider-prefixed model IDs from url. It
// refuses redirects, ignores ambient proxies, bounds the body, and returns only
// IDs containing a provider prefix.
func fetchOpenRouterModelsFrom(ctx context.Context, client *http.Client, url string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected model catalog status")
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, catalogBodyLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > catalogBodyLimit {
		return nil, errors.New("model catalog response exceeds limit")
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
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
