package bench

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func claudeCodeCampaign(t *testing.T, withCostLimit bool, agents ...Record) Record {
	t.Helper()
	campaign := antigravityCampaign(t, withCostLimit)
	if len(agents) == 0 {
		agents = []Record{{"id": "cc", "kind": "claude-code"}}
	}
	list := make([]any, len(agents))
	for i, agent := range agents {
		list[i] = agent
	}
	campaign["agents"], campaign["models"] = list, []any{"haiku"}
	return campaign
}

func TestRunCampaignClaudeCodeRequiresOAuthOptInButNoGatewayKey(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	runtimeCalled := false
	_, err = RunCampaign(context.Background(), claudeCodeCampaign(t, false), store, RunOptions{
		RuntimeFactory: func() (Runtime, error) { runtimeCalled = true; return newRunnerTestRuntime(), nil },
	})
	if err == nil || !strings.Contains(err.Error(), "--allow-container-oauth") || !strings.Contains(err.Error(), "claude-code") {
		t.Fatalf("expected a container OAuth opt-in error naming claude-code, got %v", err)
	}
	if runtimeCalled {
		t.Fatal("runtime was created before verifying OAuth opt-in")
	}
	if campaignNeedsGatewayKey(claudeCodeCampaign(t, false)) {
		t.Fatal("a claude-code-only campaign must not require an OpenRouter key")
	}
	if !campaignNeedsGatewayKey(claudeCodeCampaign(t, false, Record{"id": "cc", "kind": "claude-code"}, Record{"id": "pi", "kind": "pi"})) {
		t.Fatal("a campaign with a gateway agent still requires an OpenRouter key")
	}
}

func TestRunCampaignClaudeCodeHardeningOrderWarningCleanupAndAccounting(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var mu sync.Mutex
	var steps, notifications []string
	gatewayCalled := false
	rt := newRunnerTestRuntime()
	spy := &antigravitySpyRuntime{runnerTestRuntime: rt, onExec: func(cmd []string) {
		mu.Lock()
		steps = append(steps, "exec:"+strings.Join(cmd, " "))
		mu.Unlock()
	}, onSpawn: func(argv []string) Process {
		mu.Lock()
		steps = append(steps, "spawn:"+strings.Join(argv, " "))
		mu.Unlock()
		return nil
	}}
	spy.loginPrompt = "Opening browser to sign in…\nIf the browser didn't open, visit:\nhttps://claude.ai/oauth/authorize?code=true\n"
	results, err := RunCampaign(context.Background(), claudeCodeCampaign(t, true), store, RunOptions{
		AllowContainerOAuth: true,
		OAuthInput:          strings.NewReader("secret-claude-code-456\n"),
		RuntimeFactory:      func() (Runtime, error) { return spy, nil },
		GatewayFactory: func(string, *float64) (RunGateway, error) {
			gatewayCalled = true
			return RunGateway{}, nil
		},
		AdapterFactory: func(_ Runtime, cid string, _ []string, kind string) AgentAdapter {
			return antigravityTestAdapter(func(_ context.Context, _ string, _ string, onEvent EventHandler, _ AskHandler) error {
				mu.Lock()
				steps = append(steps, "adapter:"+kind)
				mu.Unlock()
				if err := os.WriteFile(filepath.Join(rt.containers[cid].workspace, "answer.txt"), []byte("ok\n"), 0o644); err != nil {
					return err
				}
				onEvent(Record{"type": "agent_usage", "agent_id": "main", "parent_id": nil,
					"input_tokens": 4.0, "output_tokens": 149.0, "cached_read_tokens": 37867.0, "cached_write_tokens": 13482.0,
					"cost_usd": nil, "usage_source": "agent_reported", "gateway_bypassed": true})
				return nil
			})
		},
		Notify: func(msg string) {
			mu.Lock()
			notifications = append(notifications, msg)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("RunCampaign failed: %v", err)
	}
	if gatewayCalled {
		t.Fatal("claude-code OAuth run must not open the OpenRouter gateway")
	}
	if len(results) != 1 || text(results[0]["status"]) != "completed" {
		t.Fatalf("unexpected results: %#v", results)
	}
	joined := strings.Join(notifications, "\n")
	for _, needle := range []string{"Claude Code", "refresh token", "user:inference", "dedicated", "docs/security.md"} {
		if !strings.Contains(joined, needle) {
			t.Errorf("login output missing %q in:\n%s", needle, joined)
		}
	}
	if strings.Contains(joined, "secret-claude-code-456") {
		t.Fatal("pasted login code leaked into notifications")
	}
	order := strings.Join(steps, " -> ")
	setupIdx := strings.Index(order, "exec:sh -c echo setup")
	loginIdx := strings.Index(order, "spawn:claude auth login --claudeai")
	adapterIdx := strings.Index(order, "adapter:claude-code")
	logoutIdx := strings.Index(order, "exec:claude auth logout")
	wipeIdx := strings.Index(order, "exec:rm -rf /home/agent/.claude /home/agent/.claude.json")
	if setupIdx < 0 || loginIdx < 0 || adapterIdx < 0 || logoutIdx < 0 || wipeIdx < 0 ||
		!(setupIdx < loginIdx && loginIdx < adapterIdx && adapterIdx < logoutIdx && logoutIdx < wipeIdx) {
		t.Fatalf("hardening execution order violated: %s", order)
	}
	metrics := object(results[0]["metrics"])
	if metrics["gateway_bypassed"] != true || metrics["usage_source"] != "agent_reported" || metrics["cost_usd"] != nil || metrics["accounting_complete"] != false {
		t.Fatalf("unexpected gateway-bypassed metrics: %#v", metrics)
	}
	if number(metrics["input_tokens"]) != 4 || number(metrics["output_tokens"]) != 149 || number(metrics["cached_write_tokens"]) != 13482 {
		t.Fatalf("missing agent-reported token counts: %#v", metrics)
	}
	if cleanup := object(results[0]["credential_cleanup"]); cleanup["status"] != "verified" {
		t.Fatalf("successful cleanup must be recorded as verified: %#v", results[0]["credential_cleanup"])
	}
	if statusIdx := strings.Index(order, "exec:claude auth status --json"); statusIdx < logoutIdx || statusIdx > wipeIdx {
		t.Fatalf("auth status must be checked between logout and wipe: %s", order)
	}
	if caps := object(results[0]["measurement_capabilities"]); caps["gateway_bypassed"] != true {
		t.Fatalf("unexpected measurement_capabilities: %#v", caps)
	}
	if warnings := strings.Join(stringsOf(results[0]["warnings"]), "\n"); !strings.Contains(warnings, "cost_usd limit is not enforced for gateway-bypassed Claude Code OAuth runs.") {
		t.Fatalf("expected Claude Code cost_usd warning, got %q", warnings)
	}
}

func TestRunCampaignClaudeCodeLoginFailureSkipsAgentAndStillCleansUp(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var mu sync.Mutex
	var steps []string
	spy := &antigravitySpyRuntime{runnerTestRuntime: newRunnerTestRuntime(), onExec: func(cmd []string) {
		mu.Lock()
		steps = append(steps, strings.Join(cmd, " "))
		mu.Unlock()
	}}
	adapterCalled := false
	results, err := RunCampaign(context.Background(), claudeCodeCampaign(t, false), store, RunOptions{
		AllowContainerOAuth: true,
		RuntimeFactory:      func() (Runtime, error) { return spy, nil },
		OAuthLogin: func(_ context.Context, _ Runtime, _ string, kind string, _ []string, _ string, _ func(string)) error {
			if kind != "claude-code" {
				t.Errorf("login kind=%q", kind)
			}
			return io.ErrUnexpectedEOF
		},
		AdapterFactory: func(Runtime, string, []string, string) AgentAdapter {
			adapterCalled = true
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if adapterCalled || text(results[0]["status"]) != "infrastructure_failed" || results[0]["evaluation"] != nil {
		t.Fatalf("failed login must skip agent and evaluation: adapter=%v result=%#v", adapterCalled, results[0])
	}
	joined := strings.Join(steps, "\n")
	if !strings.Contains(joined, "claude auth logout") || !strings.Contains(joined, "rm -rf /home/agent/.claude /home/agent/.claude.json") {
		t.Fatalf("failed login must still log out and wipe credentials: %s", joined)
	}
}

func TestClaudeCodeOAuthLoginRelaysURLAndSendsCodeOnlyToStdin(t *testing.T) {
	urlRelayed := make(chan struct{})
	var relayOnce sync.Once
	reader, writer := io.Pipe()
	stdin := &adapterTestWriter{}
	process := &adapterTestProcess{stdin: stdin, stdout: reader, stderr: io.NopCloser(strings.NewReader("")),
		running: true, closeOutput: func() { _ = writer.Close() }}
	// The operator answers only after seeing the URL, so the fake process
	// exits only after the URL line has reached notify.
	stdin.write = func(p []byte) error {
		select {
		case <-urlRelayed:
		case <-time.After(5 * time.Second):
			t.Error("login URL was never relayed")
		}
		go func() { _ = writer.Close(); _ = process.Terminate() }()
		return nil
	}
	go func() {
		_, _ = writer.Write([]byte("If the browser didn't open, visit:\nhttps://claude.ai/oauth/authorize?code=true\n"))
	}()
	runtime := &adapterTestRuntime{process: process}
	var mu sync.Mutex
	var notes []string
	err := defaultClaudeCodeOAuthLogin(context.Background(), runtime, "cid", []string{"/opt/bin/claude", "--effort", "low"},
		newOAuthLineSource(strings.NewReader("pasted-code-789\n")), func(msg string) {
			mu.Lock()
			notes = append(notes, msg)
			mu.Unlock()
			if strings.Contains(msg, "https://claude.ai/oauth/authorize") {
				relayOnce.Do(func() { close(urlRelayed) })
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(runtime.argv, " "); got != "/opt/bin/claude auth login --claudeai" {
		t.Fatalf("login argv=%q", got)
	}
	mu.Lock()
	joined := strings.Join(notes, "\n")
	mu.Unlock()
	if !strings.HasPrefix(joined, "WARNING [container-oauth]: Claude Code login") || !strings.Contains(joined, "https://claude.ai/oauth/authorize?code=true") {
		t.Fatalf("warning must precede the relayed login URL: %q", joined)
	}
	if strings.Contains(joined, "pasted-code-789") || stdin.bytes.String() != "pasted-code-789\n" {
		t.Fatalf("code must reach only stdin: notes=%q stdin=%q", joined, stdin.bytes.String())
	}
}

// orderSpyRuntime records execs and stops in one sequence, serializing calls
// into the shared fake so watcher and runner stops cannot race in the test.
type orderSpyRuntime struct {
	*runnerTestRuntime
	mu    sync.Mutex
	steps []string
}

func (r *orderSpyRuntime) record(step string) {
	r.mu.Lock()
	r.steps = append(r.steps, step)
	r.mu.Unlock()
}

func (r *orderSpyRuntime) Exec(ctx context.Context, id string, command []string, timeout time.Duration) (ExecResult, error) {
	r.record("exec:" + strings.Join(command, " "))
	if strings.Join(command, " ") == "claude auth status --json" {
		return ExecResult{ReturnCode: 1, Stdout: `{"loggedIn":false}`}, nil
	}
	if len(command) > 0 && (command[0] == "rm" || command[0] == "claude") {
		return ExecResult{}, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runnerTestRuntime.Exec(ctx, id, command, timeout)
}

func (r *orderSpyRuntime) Stop(ctx context.Context, id string) error {
	r.record("stop")
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runnerTestRuntime.Stop(ctx, id)
}

func TestRunCampaignClaudeCodeManualStopLogsOutBeforeContainerStop(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	spy := &orderSpyRuntime{runnerTestRuntime: newRunnerTestRuntime()}
	results, err := RunCampaign(context.Background(), claudeCodeCampaign(t, false), store, RunOptions{
		AllowContainerOAuth: true,
		RuntimeFactory:      func() (Runtime, error) { return spy, nil },
		OAuthLogin: func(context.Context, Runtime, string, string, []string, string, func(string)) error {
			return nil
		},
		AdapterFactory: func(Runtime, string, []string, string) AgentAdapter {
			return antigravityTestAdapter(func(ctx context.Context, _ string, _ string, _ EventHandler, _ AskHandler) error {
				rows, err := store.List()
				if err != nil || len(rows) == 0 {
					return err
				}
				if err := store.Stop(text(rows[0]["id"])); err != nil {
					return err
				}
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					t.Error("manual stop did not cancel the agent")
				}
				return nil
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if text(results[0]["status"]) != "incomplete" || text(results[0]["stop_reason"]) != "manual_stop" {
		t.Fatalf("unexpected result: %#v", results[0])
	}
	spy.mu.Lock()
	order := strings.Join(spy.steps, " -> ")
	spy.mu.Unlock()
	logout := strings.Index(order, "exec:claude auth logout")
	wipe := strings.Index(order, "exec:rm -rf /home/agent/.claude /home/agent/.claude.json")
	stop := strings.Index(order, "stop")
	if logout < 0 || wipe < 0 || stop < 0 || !(logout < wipe && wipe < stop) {
		t.Fatalf("logout and wipe must run before the first container stop: %s", order)
	}
	if strings.Count(order, "exec:claude auth logout") != 1 {
		t.Fatalf("watcher and runner must share one cleanup: %s", order)
	}
	if cleanup := object(results[0]["credential_cleanup"]); cleanup["status"] != "verified" {
		t.Fatalf("cleanup outcome missing: %#v", results[0]["credential_cleanup"])
	}
}

func TestContainerOAuthLoginRelaysPromptWithoutNewlineBeforeReadingCode(t *testing.T) {
	promptRelayed := make(chan struct{})
	var once sync.Once
	reader, writer := io.Pipe()
	stdin := &adapterTestWriter{}
	process := &adapterTestProcess{stdin: stdin, stdout: reader, stderr: io.NopCloser(strings.NewReader("")),
		running: true, closeOutput: func() { _ = writer.Close() }}
	stdin.write = func(p []byte) error {
		go func() {
			_, _ = writer.Write([]byte("Login successful.\n"))
			_ = writer.Close()
			_ = process.Terminate()
		}()
		return nil
	}
	go func() { _, _ = writer.Write([]byte("Paste code here if prompted > ")) }()
	// The operator only types after seeing the prompt.
	input, inputWriter := io.Pipe()
	go func() {
		select {
		case <-promptRelayed:
			_, _ = inputWriter.Write([]byte("code-1\n"))
		case <-time.After(3 * time.Second):
			t.Error("prompt without a trailing newline was not relayed before the code was read")
			_ = inputWriter.Close()
			_ = writer.Close()
			_ = process.Terminate()
		}
	}()
	var mu sync.Mutex
	var notes []string
	err := defaultClaudeCodeOAuthLogin(context.Background(), &adapterTestRuntime{process: process}, "cid", nil, newOAuthLineSource(input), func(msg string) {
		mu.Lock()
		notes = append(notes, msg)
		mu.Unlock()
		if strings.Contains(msg, "Paste code here if prompted >") {
			once.Do(func() { close(promptRelayed) })
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if notes[len(notes)-1] != "Login successful." {
		t.Fatalf("later output must still be relayed line by line: %q", notes)
	}
}

// scriptedExecRuntime answers Exec from a script keyed by the joined argv.
type scriptedExecRuntime struct {
	adapterTestRuntime
	mu     sync.Mutex
	execs  []string
	script func(argv string) (ExecResult, error)
}

func (r *scriptedExecRuntime) Exec(_ context.Context, _ string, command []string, _ time.Duration) (ExecResult, error) {
	argv := strings.Join(command, " ")
	r.mu.Lock()
	r.execs = append(r.execs, argv)
	r.mu.Unlock()
	return r.script(argv)
}

func cleanupScript(override map[string]ExecResult, failing map[string]error) func(string) (ExecResult, error) {
	return func(argv string) (ExecResult, error) {
		if err := failing[argv]; err != nil {
			return ExecResult{}, err
		}
		if result, ok := override[argv]; ok {
			return result, nil
		}
		if strings.HasPrefix(argv, "python3 -c ") {
			return ExecResult{Stdout: "revoked\n"}, nil
		}
		if argv == "claude auth status --json" {
			return ExecResult{ReturnCode: 1, Stdout: `{"loggedIn":false,"authMethod":"none"}`}, nil
		}
		return ExecResult{}, nil
	}
}

func TestCleanupContainerOAuthVerifiesLogoutAndWipe(t *testing.T) {
	const verify = "sh -c for p in \"$@\"; do if [ -e \"$p\" ]; then echo \"$p\"; exit 1; fi; done sh /home/agent/.claude /home/agent/.claude.json"
	ok := &scriptedExecRuntime{script: cleanupScript(nil, nil)}
	if err := cleanupContainerOAuth(ok, "cid", "claude-code", nil); err != nil {
		t.Fatalf("verified cleanup failed: %v", err)
	}
	want := []string{"claude auth logout", "claude auth status --json", "rm -rf /home/agent/.claude /home/agent/.claude.json", verify}
	if strings.Join(ok.execs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("cleanup steps:\n%s", strings.Join(ok.execs, "\n"))
	}
	for _, tt := range []struct {
		name     string
		override map[string]ExecResult
		failing  map[string]error
		want     string
	}{
		{"logout exits nonzero", map[string]ExecResult{"claude auth logout": {ReturnCode: 1, Stderr: "network error\n"}}, nil, "claude auth logout exited with code 1: network error"},
		{"logout exec fails", nil, map[string]error{"claude auth logout": io.ErrClosedPipe}, "claude auth logout"},
		{"still logged in", map[string]ExecResult{"claude auth status --json": {Stdout: `{"loggedIn":true,"email":"secret@example.com"}`}}, nil, "does not report loggedIn: false"},
		{"status not JSON", map[string]ExecResult{"claude auth status --json": {Stdout: "oops"}}, nil, "does not report loggedIn: false"},
		{"wipe fails", map[string]ExecResult{"rm -rf /home/agent/.claude /home/agent/.claude.json": {ReturnCode: 1, Stderr: "busy"}}, nil, "rm -rf exited with code 1: busy"},
		{"files remain", map[string]ExecResult{verify: {ReturnCode: 1, Stdout: "/home/agent/.claude\n"}}, nil, "credential files remain: /home/agent/.claude"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runtime := &scriptedExecRuntime{script: cleanupScript(tt.override, tt.failing)}
			err := cleanupContainerOAuth(runtime, "cid", "claude-code", nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err=%v want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "secret@example.com") {
				t.Fatal("auth status output must not leak into errors")
			}
			if !strings.Contains(strings.Join(runtime.execs, "\n"), "rm -rf /home/agent/.claude /home/agent/.claude.json") {
				t.Fatal("the wipe must run even when logout fails")
			}
		})
	}
	agy := &acpScriptRuntime{scriptedExecRuntime: scriptedExecRuntime{script: cleanupScript(nil, nil)}, reply: signedOutAgy(nil)}
	if err := cleanupContainerOAuth(agy, "cid", "antigravity", nil); err != nil {
		t.Fatal(err)
	}
	if len(agy.execs) != 5 || !strings.HasPrefix(agy.execs[0], "python3 -c ") || agy.execs[3] != "rm -rf /home/agent/.config/antigravity /home/agent/.gemini" || !strings.Contains(agy.execs[4], "/home/agent/.gemini") {
		t.Fatalf("antigravity cleanup steps: %q", agy.execs)
	}
}

func TestRunCampaignClaudeCodeCleanupFailureFailsRunButKeepsEvaluation(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	spy := &antigravitySpyRuntime{runnerTestRuntime: newRunnerTestRuntime(), logoutCode: 1}
	results, err := RunCampaign(context.Background(), claudeCodeCampaign(t, false), store, RunOptions{
		AllowContainerOAuth: true,
		RuntimeFactory:      func() (Runtime, error) { return spy, nil },
		OAuthLogin:          func(context.Context, Runtime, string, string, []string, string, func(string)) error { return nil },
		AdapterFactory: func(_ Runtime, cid string, _ []string, _ string) AgentAdapter {
			return antigravityTestAdapter(func(context.Context, string, string, EventHandler, AskHandler) error {
				return os.WriteFile(filepath.Join(spy.containers[cid].workspace, "answer.txt"), []byte("ok\n"), 0o644)
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	result := results[0]
	cleanup := object(result["credential_cleanup"])
	if text(result["status"]) != "infrastructure_failed" || result["infrastructure_incidents"] != true ||
		cleanup["status"] != "failed" || !strings.Contains(text(cleanup["error"]), "claude auth logout exited with code 1") {
		t.Fatalf("cleanup failure must fail the run and be recorded: %#v", result)
	}
	if object(result["evaluation"])["score_percent"] == nil {
		t.Fatalf("evaluation still runs on the exported workspace: %#v", result["evaluation"])
	}
}
