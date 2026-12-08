package bench

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeLauncherCampaign(t *testing.T, root, name, kind, model string) {
	t.Helper()
	manifest := fmt.Sprintf(`{"version":1,"tasks":[{"id":"t","prompt":"p","image":"img","evaluation":{"tests":[{"id":"x","score":1,"command":["true"]}]}}],"agents":[{"id":"a","kind":%q}],"models":[%q]}`, kind, model)
	if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name, "campaign.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

type launcherRun struct {
	mu       sync.Mutex
	campaign Record
	options  RunOptions
	started  chan struct{}
}

func newLauncherForTest(t *testing.T, root string, mutate func(*tuiLaunchOptions), runner func(context.Context, Record, *Store, RunOptions) ([]Record, error)) *tuiLauncher {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	options := tuiLaunchOptions{
		BenchmarksRoot: root,
		ModelFetcher:   func(context.Context) ([]string, error) { return []string{"openai/gpt-5"}, nil },
		RunCampaign:    runner,
		tempRoot:       t.TempDir(),
		APIKeyEnv:      "TUI_LAUNCH_TEST_KEY",
	}
	if mutate != nil {
		mutate(&options)
	}
	launcher := newTUILauncher(store, options)
	t.Cleanup(func() {
		launcher.Stop()
		_ = store.Close()
	})
	return launcher
}

func waitLauncherIdle(t *testing.T, l *tuiLauncher) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for l.State().Running > 0 {
		if time.Now().After(deadline) {
			t.Fatal("launched campaign did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTUILauncherCatalogListsBenchmarksAndModels(t *testing.T) {
	root := t.TempDir()
	writeLauncherCampaign(t, root, "alpha", "pi", "preset/model")
	l := newLauncherForTest(t, root, nil, nil)
	catalog, err := l.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Benchmarks) != 1 || catalog.Benchmarks[0].ID != "alpha" {
		t.Fatalf("benchmarks = %+v", catalog.Benchmarks)
	}
	if got := catalog.Benchmarks[0].Models; len(got) != 1 || got[0] != "preset/model" {
		t.Fatalf("campaign models = %v", got)
	}
	if got := strings.Join(catalog.Models, ","); !strings.Contains(got, "preset/model") || !strings.Contains(got, "openai/gpt-5") {
		t.Fatalf("models = %q", got)
	}
	if !catalog.AllowCustomModel || !catalog.ModelsAvailable {
		t.Fatalf("policy = %+v", catalog)
	}
}

func TestTUILauncherStartRunsCampaignWithChosenModelAndCleanLog(t *testing.T) {
	t.Setenv("TUI_LAUNCH_TEST_KEY", "sk-secret-key")
	root := t.TempDir()
	writeLauncherCampaign(t, root, "alpha", "pi", "preset/model")
	rec := &launcherRun{}
	l := newLauncherForTest(t, root, nil, func(ctx context.Context, campaign Record, _ *Store, options RunOptions) ([]Record, error) {
		rec.mu.Lock()
		rec.campaign, rec.options = campaign, options
		rec.mu.Unlock()
		options.Notify("preparing \x1b[31mimage\x1b[0m with key sk-secret-key")
		return []Record{{"status": "completed", "campaign_id": "c1"}}, nil
	})
	if err := l.Start("alpha", "custom/model"); err != nil {
		t.Fatal(err)
	}
	waitLauncherIdle(t, l)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if models := stringsOf(rec.campaign["models"]); len(models) != 1 || models[0] != "custom/model" {
		t.Fatalf("models = %v", models)
	}
	if rec.options.APIKey != "sk-secret-key" || rec.options.AllowContainerOAuth {
		t.Fatalf("options = %+v", rec.options)
	}
	log := strings.Join(l.State().Log, "\n")
	if !strings.Contains(log, "preparing image with key") || strings.Contains(log, "\x1b") || strings.Contains(log, "sk-secret-key") {
		t.Fatalf("log not clean: %q", log)
	}
	if matches, _ := filepath.Glob(filepath.Join(l.tempRoot, "aqp-bench-launch-*")); len(matches) != 0 {
		t.Fatalf("temp manifest left behind: %v", matches)
	}
}

func TestTUILauncherStartErrors(t *testing.T) {
	root := t.TempDir()
	writeLauncherCampaign(t, root, "alpha", "pi", "preset/model")
	writeLauncherCampaign(t, root, "native", "claude-code", "sonnet")
	never := func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		t.Error("runner must not start")
		return nil, nil
	}
	t.Run("unknown benchmark", func(t *testing.T) {
		l := newLauncherForTest(t, root, nil, never)
		if err := l.Start("missing", "a/b"); err == nil || err.Error() != "Unknown benchmark" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("custom model policy", func(t *testing.T) {
		l := newLauncherForTest(t, root, func(o *tuiLaunchOptions) { o.disallowCustomModel = true }, never)
		err := l.Start("alpha", "other/model")
		if err == nil || err.Error() != "Custom models are not allowed; choose a model from the catalog" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("invalid model text", func(t *testing.T) {
		l := newLauncherForTest(t, root, nil, never)
		if err := l.Start("alpha", "bad\x01model"); err == nil || !strings.Contains(err.Error(), "control characters") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing api key", func(t *testing.T) {
		t.Setenv("TUI_LAUNCH_TEST_KEY", "")
		l := newLauncherForTest(t, root, nil, never)
		err := l.Start("alpha", "a/b")
		if err == nil || err.Error() != "Set the explicitly selected API-key environment variable TUI_LAUNCH_TEST_KEY" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("container oauth needs opt-in", func(t *testing.T) {
		l := newLauncherForTest(t, root, nil, never)
		err := l.Start("native", "sonnet")
		if err == nil || err.Error() != containerOAuthOptInError {
			t.Fatalf("err = %v", err)
		}
	})
	if entries, _ := filepath.Glob(filepath.Join(os.TempDir(), "aqp-bench-launch-*")); len(entries) > 0 {
		t.Logf("note: unrelated launch dirs present: %d", len(entries))
	}
}

func TestTUILauncherOAuthCodeReachesRunnerInputOnly(t *testing.T) {
	root := t.TempDir()
	writeLauncherCampaign(t, root, "native", "claude-code", "sonnet")
	line := make(chan string, 1)
	l := newLauncherForTest(t, root, func(o *tuiLaunchOptions) { o.AllowContainerOAuth = true }, func(ctx context.Context, campaign Record, _ *Store, options RunOptions) ([]Record, error) {
		if !options.AllowContainerOAuth || options.APIKey != "" {
			t.Errorf("options = %+v", options)
		}
		options.Notify(claudeCodeOAuthWarning)
		options.Notify("Open https://claude.ai/oauth/authorize?x=1 and sign in")
		text, _ := bufio.NewReader(options.OAuthInput).ReadString('\n')
		line <- text
		return []Record{{"status": "completed"}}, nil
	})
	if err := l.Start("native", "sonnet"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for l.State().LoginPending == 0 {
		if time.Now().After(deadline) {
			t.Fatal("login prompt was not detected")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := l.SubmitCode("abc-123"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-line:
		if got != "abc-123\n" {
			t.Fatalf("runner input = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner never received the code")
	}
	waitLauncherIdle(t, l)
	state := l.State()
	if state.LoginPending != 0 {
		t.Fatalf("pending = %d", state.LoginPending)
	}
	if log := strings.Join(state.Log, "\n"); strings.Contains(log, "abc-123") || !strings.Contains(log, "https://claude.ai/oauth/authorize") {
		t.Fatalf("log = %q", log)
	}
	if err := l.SubmitCode("late"); err == nil {
		t.Fatal("a code with no login waiting must be rejected")
	}
}

func TestTUILauncherStopCancelsAndWaits(t *testing.T) {
	t.Setenv("TUI_LAUNCH_TEST_KEY", "k")
	root := t.TempDir()
	writeLauncherCampaign(t, root, "alpha", "pi", "preset/model")
	started := make(chan struct{})
	l := newLauncherForTest(t, root, nil, func(ctx context.Context, _ Record, _ *Store, _ RunOptions) ([]Record, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err := l.Start("alpha", "a/b"); err != nil {
		t.Fatal(err)
	}
	<-started
	if l.State().Running != 1 {
		t.Fatalf("running = %d", l.State().Running)
	}
	l.Stop()
	if l.State().Running != 0 {
		t.Fatalf("running after stop = %d", l.State().Running)
	}
	if err := l.Start("alpha", "a/b"); err == nil {
		t.Fatal("a stopped launcher must refuse new launches")
	}
}

func TestTUILauncherRunFailureIsSanitized(t *testing.T) {
	t.Setenv("TUI_LAUNCH_TEST_KEY", "sk-secret-key")
	root := t.TempDir()
	writeLauncherCampaign(t, root, "alpha", "pi", "preset/model")
	l := newLauncherForTest(t, root, nil, func(context.Context, Record, *Store, RunOptions) ([]Record, error) {
		return nil, errors.New("docker failed for sk-secret-key at /home/user/secret/dir")
	})
	if err := l.Start("alpha", "a/b"); err != nil {
		t.Fatal(err)
	}
	waitLauncherIdle(t, l)
	log := strings.Join(l.State().Log, "\n")
	if !strings.Contains(log, "Launch failed") || strings.Contains(log, "sk-secret-key") || strings.Contains(log, "/home/user") {
		t.Fatalf("log = %q", log)
	}
}

func TestCLITUIAcceptsLaunchOptions(t *testing.T) {
	parsed, help, err := parseCLIArgs([]string{"tui", "--api-key-env", "MY_KEY", "--allow-container-oauth"})
	if err != nil || help != "" || parsed.apiKeyEnv != "MY_KEY" || !parsed.allowContainerOAuth {
		t.Fatalf("parsed=%+v help=%q err=%v", parsed, help, err)
	}
	code, stdout, _ := invokeCLI(t, context.Background(), "tui", "--help")
	for _, want := range []string{"usage: aqp-bench tui [-h] [--api-key-env API_KEY_ENV] [--allow-container-oauth]", "--api-key-env API_KEY_ENV", "--allow-container-oauth", "launch"} {
		if code != 0 || !strings.Contains(stdout, want) {
			t.Fatalf("tui help misses %q: code=%d %q", want, code, stdout)
		}
	}
	if code, _, stderr := invokeCLI(t, context.Background(), "tui", "--json"); code != 2 || !strings.Contains(stderr, "unrecognized arguments: --json") {
		t.Fatalf("tui must still reject --json: code=%d %q", code, stderr)
	}
}

func TestTUILaunchLogRedactsTheKeyInQuestionText(t *testing.T) {
	line := launchLogLine(`{"request_id":"r1","run_id":"abcdef123456","question":"Use sk-secret-key here?"}`, "sk-secret-key")
	if strings.Contains(line, "sk-secret-key") || !strings.Contains(line, "Question pending") {
		t.Fatalf("line = %q", line)
	}
}

func TestTUILauncherIgnoresLoginNoticeAfterTheCampaignEnded(t *testing.T) {
	l := newLauncherForTest(t, t.TempDir(), nil, nil)
	launched := &launchedCampaign{done: true}
	l.notify("alpha", "", launched, containerOAuthPrompt+" sign in")
	if got := l.State().LoginPending; got != 0 {
		t.Fatalf("LoginPending = %d", got)
	}
}

func TestTUILauncherReportsTheWholeLoginURL(t *testing.T) {
	l := newLauncherForTest(t, t.TempDir(), nil, nil)
	launched := &launchedCampaign{}
	l.mu.Lock()
	l.campaigns = append(l.campaigns, launched)
	l.mu.Unlock()
	url := "https://claude.ai/oauth/authorize?state=" + strings.Repeat("y", 700)
	l.notify("alpha", "", launched, containerOAuthPrompt+" scope=https://www.googleapis.com/auth/cloud-platform inside")
	if got := l.State().LoginURL; got != "" {
		t.Fatalf("a URL inside the warning is not the sign-in URL: %q", got)
	}
	l.notify("alpha", "", launched, "Browser didn't open? Use the url below to sign in: "+url)
	if got := l.State().LoginURL; got != url {
		t.Fatalf("LoginURL = %q", got)
	}
}
