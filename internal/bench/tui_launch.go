package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/AQP-Coding/AQP-AgentsBench/internal/tui"
)

const (
	tuiLogLimit = 200
	tuiLogLine  = 500
	// containerOAuthPrompt starts the warning the runner emits right before an
	// interactive container login that waits for an authorization code.
	containerOAuthPrompt = "WARNING [container-oauth]"
)

// tuiLaunchOptions configures campaign launching from the TUI.
type tuiLaunchOptions struct {
	// BenchmarksRoot is the catalog directory; empty selects the dashboard's
	// default (./benchmarks).
	BenchmarksRoot string
	// APIKeyEnv names the environment variable holding the gateway key.
	APIKeyEnv string
	// AllowContainerOAuth is the explicit opt-in of `run --allow-container-oauth`.
	AllowContainerOAuth bool
	ModelFetcher        func(context.Context) ([]string, error)
	// RunCampaign overrides the runner in tests.
	RunCampaign         func(context.Context, Record, *Store, RunOptions) ([]Record, error)
	tempRoot            string
	disallowCustomModel bool
}

// launchedCampaign tracks one in-process campaign: the pipe that carries its
// container OAuth authorization codes and the logins waiting for one.
type launchedCampaign struct {
	input   *io.PipeWriter
	pending int
	done    bool   // the runner returned; later login notices are ignored
	url     string // the latest sign-in URL relayed by its login
}

// loginURLPattern finds a sign-in URL in a relayed login line.
var loginURLPattern = regexp.MustCompile(`https://[^\s"'<>]+`)

// tuiLauncher runs campaigns in-process for the TUI with a context it owns.
// The dashboard's catalog scan, request validation, manifest preparation and
// custom-model policy are reused through resolveLaunchCampaign.
type tuiLauncher struct {
	store       *Store
	root        string
	catalog     *modelCatalog
	apiKeyEnv   string
	allowOAuth  bool
	allowCustom bool
	runner      func(context.Context, Record, *Store, RunOptions) ([]Record, error)
	tempRoot    string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	closed    bool
	log       []string
	running   int
	login     int
	campaigns []*launchedCampaign
}

func newTUILauncher(store *Store, options tuiLaunchOptions) *tuiLauncher {
	root := options.BenchmarksRoot
	if root == "" {
		root = defaultBenchmarksRoot
	}
	fetcher := options.ModelFetcher
	if fetcher == nil {
		fetcher = fetchOpenRouterModels
	}
	runner := options.RunCampaign
	if runner == nil {
		runner = RunCampaign
	}
	env := options.APIKeyEnv
	if env == "" {
		env = defaultAPIKeyEnvName
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &tuiLauncher{
		store: store, root: root, catalog: newModelCatalog(fetcher), apiKeyEnv: env,
		allowOAuth: options.AllowContainerOAuth, allowCustom: allowCustomModel && !options.disallowCustomModel,
		runner: runner, tempRoot: options.tempRoot, ctx: ctx, cancel: cancel,
	}
}

// attach wires the launcher into the TUI configuration.
func (l *tuiLauncher) attach(cfg *tui.Config) {
	cfg.LaunchCatalog = func() (tui.LaunchCatalog, error) {
		ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
		defer cancel()
		return l.Catalog(ctx)
	}
	cfg.Launch = l.Start
	cfg.LaunchState = l.State
	cfg.SubmitCode = l.SubmitCode
	cfg.StopLaunches = l.Stop
}

// Catalog lists the launchable benchmarks and the models offered for them.
func (l *tuiLauncher) Catalog(ctx context.Context) (tui.LaunchCatalog, error) {
	benchmarks, paths, manifestModels, err := scanCatalog(l.root)
	if err != nil {
		return tui.LaunchCatalog{}, errors.New("Cannot read the benchmark catalog")
	}
	if len(benchmarks) == 0 {
		return tui.LaunchCatalog{}, fmt.Errorf("No benchmarks found under %s; run aqp-bench from the repository root", l.root)
	}
	models, available := l.catalog.Models(ctx, manifestModels)
	result := tui.LaunchCatalog{Models: models, AllowCustomModel: l.allowCustom, ModelsAvailable: available}
	for _, benchmark := range benchmarks {
		entry := tui.LaunchBenchmark{ID: benchmark.ID, Label: benchmark.Label}
		if campaign, err := LoadCampaign(paths[benchmark.ID]); err == nil {
			entry.Models = stringsOf(campaign["models"])
		}
		result.Benchmarks = append(result.Benchmarks, entry)
	}
	return result, nil
}

// Start validates and prepares a launch, then runs the campaign in a goroutine.
// Errors carry the same messages as the dashboard and `run`, with host paths
// and the credential removed.
func (l *tuiLauncher) Start(benchmarkID, model string) error {
	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	if closed {
		return errors.New("Launch is shutting down")
	}
	request := launchRequest{BenchmarkID: benchmarkID, Model: model, IdempotencyKey: "tui-launch"}
	if err := request.validate(); err != nil {
		return err
	}
	campaign, dir, err := resolveLaunchCampaign(l.ctx, l.root, l.catalog, l.allowCustom, l.tempRoot, request)
	if err != nil {
		var launchErr *launchError
		if errors.As(err, &launchErr) {
			return errors.New(launchErr.message)
		}
		return errors.New("Cannot prepare launch")
	}
	if campaignNeedsContainerOAuth(campaign) && !l.allowOAuth {
		_ = os.RemoveAll(dir)
		return errors.New(containerOAuthOptInError)
	}
	var key string
	if campaignNeedsGatewayKey(campaign) {
		key, err = selectedAPIKey(l.apiKeyEnv)
		if err != nil {
			_ = os.RemoveAll(dir)
			return err
		}
	}
	reader, writer := io.Pipe()
	launched := &launchedCampaign{input: writer}
	label := sanitizeText(request.BenchmarkID)
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = os.RemoveAll(dir)
		return errors.New("Launch is shutting down")
	}
	l.running++
	l.campaigns = append(l.campaigns, launched)
	l.wg.Add(1)
	l.mu.Unlock()
	l.addLog("Launching " + label + " with " + sanitizeText(model))
	go l.run(campaign, dir, key, label, launched, reader)
	return nil
}

func (l *tuiLauncher) run(campaign Record, dir, key, label string, launched *launchedCampaign, reader *io.PipeReader) {
	defer l.wg.Done()
	defer os.RemoveAll(dir)
	notify := func(message string) { l.notify(label, key, launched, message) }
	results, err := l.runner(l.ctx, campaign, l.store, RunOptions{
		APIKey:              key,
		AllowContainerOAuth: l.allowOAuth,
		OAuthInput:          reader,
		Notify:              notify,
	})
	_ = launched.input.Close()
	_ = reader.Close()
	var summary string
	switch {
	case err != nil && l.ctx.Err() != nil:
		summary = "Stopped " + label
	case err != nil:
		summary = "Launch failed for " + label + ": " + sanitizeLaunchError(err.Error(), key)
	default:
		completed := 0
		for _, result := range results {
			if text(result["status"]) == jobStatusCompleted {
				completed++
			}
		}
		summary = fmt.Sprintf("Finished %s: %d of %d runs completed", label, completed, len(results))
	}
	l.mu.Lock()
	l.login -= launched.pending
	launched.pending = 0
	launched.done = true
	l.running--
	l.appendLogLocked(summary)
	l.mu.Unlock()
}

// notify records one runner message in the launch log. A container login
// warning marks the campaign as waiting for an authorization code.
func (l *tuiLauncher) notify(label, key string, launched *launchedCampaign, message string) {
	line := launchLogLine(message, key)
	l.mu.Lock()
	defer l.mu.Unlock()
	if url := loginURLPattern.FindString(cleanText(message)); url != "" && !launched.done && !strings.HasPrefix(message, containerOAuthPrompt) {
		launched.url = url
	}
	if strings.HasPrefix(message, containerOAuthPrompt) && !launched.done {
		launched.pending++
		l.login++
	}
	if line != "" {
		l.appendLogLocked("[" + label + "] " + line)
	}
}

// launchLogLine makes one runner message readable: control sequences removed,
// whitespace collapsed, the credential redacted, and agent question records
// (JSON) turned into a sentence.
func launchLogLine(message, key string) string {
	if strings.HasPrefix(message, "{") {
		var question Record
		if decodeJSON([]byte(message), &question) == nil && question["request_id"] != nil {
			return "Question pending in run " + shortID(text(question["run_id"])) + ": " + sanitizeText(redactedText(text(question["question"]), key)) + " (press u to answer)"
		}
	}
	line := sanitizeText(redactedText(message, key))
	if runes := []rune(line); len(runes) > tuiLogLine {
		line = string(runes[:tuiLogLine]) + "…"
	}
	return line
}

// redactedText removes the credential from one message.
func redactedText(message, key string) string {
	if redacted, ok := Redact(message, []string{key}).(string); ok {
		return redacted
	}
	return message
}

func sanitizeText(value string) string { return strings.Join(strings.Fields(cleanText(value)), " ") }

func (l *tuiLauncher) addLog(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.appendLogLocked(line)
}

func (l *tuiLauncher) appendLogLocked(line string) {
	l.log = append(l.log, line)
	if len(l.log) > tuiLogLimit {
		l.log = append([]string(nil), l.log[len(l.log)-tuiLogLimit:]...)
	}
}

// State snapshots the launched campaigns.
func (l *tuiLauncher) State() tui.LaunchState {
	l.mu.Lock()
	defer l.mu.Unlock()
	state := tui.LaunchState{Log: append([]string(nil), l.log...), Running: l.running, LoginPending: l.login}
	// The URL of the login SubmitCode would answer: the oldest one waiting.
	for _, campaign := range l.campaigns {
		if campaign.pending > 0 {
			state.LoginURL = campaign.url
			break
		}
	}
	return state
}

// SubmitCode sends one authorization code, followed by a newline, to the
// campaign whose container login has waited the longest. The code is neither
// stored, logged nor notified; it only travels through the campaign's pipe.
func (l *tuiLauncher) SubmitCode(code string) error {
	l.mu.Lock()
	var target *launchedCampaign
	for _, campaign := range l.campaigns {
		if campaign.pending > 0 {
			target = campaign
			break
		}
	}
	if target == nil {
		l.mu.Unlock()
		return errors.New("No container login is waiting for a code")
	}
	target.pending--
	l.login--
	writer := target.input
	l.mu.Unlock()
	// The runner reads the line when its login starts; do not block the TUI.
	go func() { _, _ = io.WriteString(writer, code+"\n") }()
	return nil
}

// Stop refuses new launches, cancels running campaigns and waits for them to
// finish their cleanup. It has no deadline of its own: the runner bounds
// container OAuth sign-out and the wipe, and leaving earlier could exit before
// a login was revoked.
func (l *tuiLauncher) Stop() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.cancel()
	l.wg.Wait()
}
