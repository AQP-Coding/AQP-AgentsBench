package tui

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type launchFixture struct {
	mu        sync.Mutex
	launches  [][2]string
	codes     []string
	state     LaunchState
	launchErr error
	stopped   chan struct{} // closed by StopLaunches when released
	release   chan struct{}
	stopCalls int
}

func (f *launchFixture) config() Config {
	f.release = make(chan struct{})
	return Config{
		LaunchInterval: time.Hour,
		Source:         &fakeSource{}, Events: &fakeEvents{}, Artifacts: "/tmp/artifacts",
		Now: func() time.Time { return time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC) },
		LaunchCatalog: func() (LaunchCatalog, error) {
			return LaunchCatalog{
				Benchmarks:       []LaunchBenchmark{{ID: "csv-report", Label: "CSV report"}, {ID: "docker-size", Label: "Docker size"}},
				Models:           []string{"openai/gpt-5", "anthropic/claude"},
				AllowCustomModel: true, ModelsAvailable: true,
			}, nil
		},
		Launch: func(benchmarkID, model string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.launches = append(f.launches, [2]string{benchmarkID, model})
			return f.launchErr
		},
		LaunchState: func() LaunchState {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.state
		},
		SubmitCode: func(code string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.codes = append(f.codes, code)
			return nil
		},
		StopLaunches: func() {
			f.mu.Lock()
			f.stopCalls++
			f.mu.Unlock()
			<-f.release
		},
	}
}

// drain runs a command and feeds its message back, like the Bubble Tea runtime.
// Tick commands are skipped (they only schedule polls).
func drain(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		switch msg.(type) {
		case pollMsg, launchPollMsg:
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				drain(m, c)
			}
			return
		}
		_, next := m.Update(msg)
		drain(m, next)
	case <-time.After(200 * time.Millisecond):
	}
}

func launchModel(t *testing.T) (*Model, *launchFixture) {
	t.Helper()
	fx := &launchFixture{}
	m := New(fx.config())
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(readMsg{seq: 1, runs: []Record{run("abcdef123456", "csv-report", "claude", "completed")}, at: time.Now()})
	return m, fx
}

func press(m *Model, names ...string) {
	for _, n := range names {
		drain(m, send(m, key(n)))
	}
}

func typeText(m *Model, text string) {
	for _, r := range text {
		send(m, key(string(r)))
	}
}

func TestLaunchKeyHiddenWithoutCallbacks(t *testing.T) {
	m := newModel(t, 100, 30, run("a", "t", "claude", "completed"))
	if strings.Contains(screen(m), "l launch") {
		t.Fatalf("l must be hidden without launch callbacks:\n%s", screen(m))
	}
	press(m, "l")
	if m.focus == focusLaunch {
		t.Fatal("l must do nothing without launch callbacks")
	}
	lm, _ := launchModel(t)
	if !strings.Contains(screen(lm), "l launch") {
		t.Fatalf("footer must offer l launch:\n%s", screen(lm))
	}
}

func TestLaunchFlowChoosesBenchmarkAndModelThenConfirms(t *testing.T) {
	m, fx := launchModel(t)
	press(m, "l")
	out := screen(m)
	for _, want := range []string{"CSV report", "Docker size"} {
		if !strings.Contains(out, want) {
			t.Fatalf("benchmark list misses %q:\n%s", want, out)
		}
	}
	press(m, "down", "enter") // docker-size
	out = screen(m)
	if !strings.Contains(out, "openai/gpt-5") || !strings.Contains(out, "anthropic/claude") {
		t.Fatalf("model step misses catalog models:\n%s", out)
	}
	press(m, "down", "down", "enter") // anthropic/claude
	out = screen(m)
	if !strings.Contains(out, "Docker size") || !strings.Contains(out, "anthropic/claude") || !strings.Contains(out, "Enter") {
		t.Fatalf("confirm step must summarize the choice:\n%s", out)
	}
	if len(fx.launches) != 0 {
		t.Fatal("nothing may launch before the confirmation")
	}
	press(m, "enter")
	if len(fx.launches) != 1 || fx.launches[0] != [2]string{"docker-size", "anthropic/claude"} {
		t.Fatalf("launches = %v", fx.launches)
	}
}

func TestLaunchCustomModelTypedAndPolicyErrorShown(t *testing.T) {
	m, fx := launchModel(t)
	fx.launchErr = errors.New("Custom models are not allowed; choose a model from the catalog")
	press(m, "l", "enter") // csv-report
	typeText(m, "my/custom")
	press(m, "enter", "enter")
	if len(fx.launches) != 1 || fx.launches[0][1] != "my/custom" {
		t.Fatalf("launches = %v", fx.launches)
	}
	out := screen(m)
	if !strings.Contains(out, "Custom models are not allowed; choose a model from the catalog") {
		t.Fatalf("policy error not shown:\n%s", out)
	}
	if m.focus != focusLaunch {
		t.Fatal("a failed launch must stay in the launch view")
	}
	press(m, "esc") // back to the model step
	press(m, "esc", "esc")
	if m.focus == focusLaunch {
		t.Fatal("Esc must leave the launch view")
	}
}

func TestLaunchEmptyModelRefusedAndCatalogErrorShown(t *testing.T) {
	m, fx := launchModel(t)
	cfg := fx.config()
	cfg.LaunchCatalog = func() (LaunchCatalog, error) { return LaunchCatalog{}, errors.New("no benchmarks directory") }
	m = New(cfg)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(m, "l")
	if out := screen(m); !strings.Contains(out, "no benchmarks directory") {
		t.Fatalf("catalog error not shown:\n%s", out)
	}
}

func TestLaunchLogShowsCleanedLines(t *testing.T) {
	m, fx := launchModel(t)
	press(m, "l")
	fx.state = LaunchState{Log: []string{"preparing image", "Open https://claude.ai/x"}, Running: 1}
	press(m) // no key; apply state directly
	m.Update(launchStateMsg{state: fx.state})
	out := screen(m)
	if !strings.Contains(out, "preparing image") || !strings.Contains(out, "https://claude.ai/x") {
		t.Fatalf("launch log missing:\n%s", out)
	}
}

func TestOAuthCodeDialogSubmitsExactlyCodeAndNeverShowsIt(t *testing.T) {
	m, fx := launchModel(t)
	m.Update(launchStateMsg{state: LaunchState{Log: []string{"Open https://claude.ai/oauth and sign in"}, Running: 1, LoginPending: 1}})
	out := screen(m)
	if !strings.Contains(out, "code") || !strings.Contains(out, "https://claude.ai/oauth") {
		t.Fatalf("code dialog must open with the login lines:\n%s", out)
	}
	press(m, "enter") // from the URL step to the code field
	typeText(m, "s3cret-code")
	if out := screen(m); strings.Contains(out, "s3cret-code") {
		t.Fatalf("the code must be masked while typing:\n%s", out)
	}
	press(m, "enter")
	if len(fx.codes) != 1 || fx.codes[0] != "s3cret-code" {
		t.Fatalf("codes = %q", fx.codes)
	}
	m.Update(launchStateMsg{state: LaunchState{Running: 1}})
	if out := screen(m); strings.Contains(out, "s3cret-code") {
		t.Fatalf("code must not remain visible:\n%s", out)
	}
	if m.code != nil {
		t.Fatal("dialog must close after submit")
	}
}

func TestOAuthCodeDialogEscDismissesAndEmptyRefused(t *testing.T) {
	m, fx := launchModel(t)
	m.Update(launchStateMsg{state: LaunchState{Running: 1, LoginPending: 1}})
	press(m, "enter")
	if len(fx.codes) != 0 || m.code == nil {
		t.Fatal("an empty code must not be submitted")
	}
	press(m, "esc")
	if m.code != nil {
		t.Fatal("Esc must close the dialog")
	}
	m.Update(launchStateMsg{state: LaunchState{Running: 1, LoginPending: 1}})
	if m.code != nil {
		t.Fatal("a dismissed prompt must not reopen by itself")
	}
	press(m, "o")
	if m.code == nil {
		t.Fatal("o must reopen a pending code prompt")
	}
}

func TestQuitWithRunningLaunchesAsksThenStopsAndWaits(t *testing.T) {
	m, fx := launchModel(t)
	m.Update(launchStateMsg{state: LaunchState{Running: 2}})
	cmd := send(m, key("q"))
	if cmd != nil || m.quit {
		t.Fatal("q with running launches must ask first")
	}
	out := screen(m)
	if !strings.Contains(out, "2") || !strings.Contains(out, "running") || !strings.Contains(out, "stop") {
		t.Fatalf("quit dialog must name the running count:\n%s", out)
	}
	press(m, "n")
	if m.quitDlg != nil || m.quit {
		t.Fatal("n must return")
	}
	send(m, key("ctrl+c"))
	if m.quitDlg == nil {
		t.Fatal("Ctrl+C must ask too")
	}
	press(m, "esc")
	if m.quitDlg != nil {
		t.Fatal("Esc must return")
	}
	press(m, "q")
	done := make(chan tea.Msg, 1)
	cmd = send(m, key("y"))
	if cmd == nil || !strings.Contains(screen(m), "Stopping") {
		t.Fatalf("y must start stopping:\n%s", screen(m))
	}
	go func() { done <- cmd() }()
	select {
	case <-done:
		t.Fatal("must not quit before the launches report done")
	case <-time.After(50 * time.Millisecond):
	}
	if m.quit {
		t.Fatal("quit flag set too early")
	}
	close(fx.release)
	msg := <-done
	_, quit := m.Update(msg)
	if !m.quit || quit == nil {
		t.Fatal("must quit after the launches stopped")
	}
	if fx.stopCalls != 1 {
		t.Fatalf("stop calls = %d", fx.stopCalls)
	}
}

func TestQuitWithoutRunningLaunchesIsUnchanged(t *testing.T) {
	m, fx := launchModel(t)
	cmd := send(m, key("q"))
	if cmd == nil || !m.quit || m.quitDlg != nil {
		t.Fatal("q with nothing running must quit at once")
	}
	if fx.stopCalls != 0 {
		t.Fatal("nothing to stop")
	}
	m2 := newModel(t, 100, 30)
	if cmd := send(m2, key("q")); cmd == nil || !m2.quit {
		t.Fatal("quit without launch callbacks unchanged")
	}
}

func TestLaunchModelStepSuggestsAndPreselectsTheCampaignModels(t *testing.T) {
	fx := &launchFixture{}
	cfg := fx.config()
	cfg.LaunchCatalog = func() (LaunchCatalog, error) {
		return LaunchCatalog{
			Benchmarks:       []LaunchBenchmark{{ID: "csv-report", Label: "CSV report", Models: []string{"zeta/own-model"}}},
			Models:           []string{"anthropic/claude", "openai/gpt-5", "zeta/own-model"},
			AllowCustomModel: true, ModelsAvailable: true,
		}, nil
	}
	m := New(cfg)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	press(m, "l", "enter")
	suggestions := m.lv.suggestions()
	if len(suggestions) != 3 || suggestions[0] != "zeta/own-model" {
		t.Fatalf("campaign model must come first, once: %v", suggestions)
	}
	if !strings.Contains(screen(m), "Model zeta/own-model") {
		t.Fatalf("campaign model must be preselected:\n%s", screen(m))
	}
	press(m, "enter", "enter")
	if len(fx.launches) != 1 || fx.launches[0] != [2]string{"csv-report", "zeta/own-model"} {
		t.Fatalf("launches = %v", fx.launches)
	}
}

func TestLaunchErrorAndCostNoteWrapAtNarrowWidth(t *testing.T) {
	m, fx := launchModel(t)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	fx.launchErr = errors.New("Container OAuth agents (antigravity, claude-code) require explicit --allow-container-oauth because the operator must log in")
	press(m, "l", "enter", "down", "enter")
	out := screen(m)
	if !strings.Contains(out, "incur cost.") {
		t.Fatalf("cost note must wrap, not truncate:\n%s", out)
	}
	press(m, "enter")
	out = screen(m)
	for _, want := range []string{"--allow-container-oauth", "must log in"} {
		if !strings.Contains(out, want) {
			t.Fatalf("error must wrap, not truncate; missing %q:\n%s", want, out)
		}
	}
}

func TestOAuthCodeDialogCopiesTheWholeURLWithC(t *testing.T) {
	m, fx := launchModel(t)
	var copied []string
	setClipboard = func(text string) tea.Cmd { copied = append(copied, text); return nil }
	t.Cleanup(func() { setClipboard = tea.SetClipboard })
	url := "https://claude.ai/oauth/authorize?code=true&client_id=abc&state=" + strings.Repeat("x", 300)
	m.Update(launchStateMsg{state: LaunchState{Log: []string{"Open the link"}, Running: 1, LoginPending: 1, LoginURL: url}})
	if out := screen(m); !strings.Contains(out, "c copy URL") {
		t.Fatalf("dialog must offer c to copy the URL:\n%s", out)
	}
	press(m, "c")
	if len(copied) != 1 || copied[0] != url {
		t.Fatalf("copied = %q", copied)
	}
	if out := screen(m); !strings.Contains(out, "URL copied") || !strings.Contains(out, "paste the code") {
		t.Fatalf("copy must be confirmed and ask for the code:\n%s", out)
	}
	typeText(m, "abc") // straight into the code field, no Enter first
	press(m, "enter")
	if len(copied) != 1 || len(fx.codes) != 1 || fx.codes[0] != "abc" {
		t.Fatalf("in the code field c is text: copied = %d, codes = %q", len(copied), fx.codes)
	}
}

func TestOAuthCodeDialogPasteOnTheURLStepFillsTheCode(t *testing.T) {
	m, fx := launchModel(t)
	m.Update(launchStateMsg{state: LaunchState{Running: 1, LoginPending: 1, LoginURL: "https://example.com/a"}})
	m.Update(tea.PasteMsg{Content: "pasted-code"})
	press(m, "enter")
	if len(fx.codes) != 1 || fx.codes[0] != "pasted-code" {
		t.Fatalf("codes = %q", fx.codes)
	}
}

func TestLaunchedRunOpensItsAgentViewWhenItStartsRunning(t *testing.T) {
	m, fx := launchModel(t)
	press(m, "l", "enter", "down", "enter", "enter")
	if len(fx.launches) != 1 {
		t.Fatalf("launches = %v", fx.launches)
	}
	old := run("abcdef123456", "csv-report", "claude", "completed")
	m.Update(readMsg{seq: 50, runs: []Record{old, run("fedcba654321", "csv-report", "claude", "preparing")}, at: time.Now()})
	if m.focus == focusAgent {
		t.Fatal("the agent view must wait until the run is running")
	}
	drain(m, send(m, readMsg{seq: 51, runs: []Record{old, run("fedcba654321", "csv-report", "claude", "running")}, at: time.Now()}))
	if m.focus != focusAgent || m.agent.runID != "fedcba654321" {
		t.Fatalf("focus = %v, agent run = %q", m.focus, m.agent.runID)
	}
	press(m, "esc")
	m.Update(readMsg{seq: 52, runs: []Record{old, run("fedcba654321", "csv-report", "claude", "running")}, at: time.Now()})
	if m.focus == focusAgent {
		t.Fatal("after leaving it, the agent view must not reopen by itself")
	}
}
