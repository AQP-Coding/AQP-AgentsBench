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

func antigravityCampaign(t *testing.T, withCostLimit bool) Record {
	t.Helper()
	limits := Record{"agent_seconds": 30}
	if withCostLimit {
		limits["cost_usd"] = 1.0
	}
	return Record{
		"version": 1, "trials": 1, "concurrency": 1, "limits": limits,
		"models":    []any{"gemini-3.8-flash"},
		"agents":    []any{Record{"id": "agy", "kind": "antigravity"}},
		"harnesses": []any{Record{"id": "none", "mode": "explicit", "files": []any{}}},
		"tasks": []any{Record{
			"id": "hello", "prompt": "create answer.txt", "image": "aqp-agentsbench/antigravity-gentle-python:0.1.0",
			"setup":       []any{[]any{"sh", "-c", "echo setup"}},
			"attachments": []any{},
			"evaluation": Record{
				"image": "aqp-agentsbench/antigravity-gentle-python:0.1.0", "timeout_seconds": 30, "files": []any{},
				"tests": []any{Record{"id": "ok", "score": 5, "command": []any{"python", "-c", "pass"}}},
			},
		}},
	}
}

func TestRunCampaignAntigravityRequiresExplicitOAuthOptIn(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	runtimeCalled := false
	_, err = RunCampaign(context.Background(), antigravityCampaign(t, false), store, RunOptions{
		RuntimeFactory: func() (Runtime, error) {
			runtimeCalled = true
			return newRunnerTestRuntime(), nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "--allow-container-oauth") {
		t.Fatalf("expected --allow-container-oauth opt-in error, got %v", err)
	}
	if runtimeCalled {
		t.Fatal("runtime was created before verifying OAuth opt-in")
	}
}

func TestRunCampaignAntigravityHardeningOrderWarningCleanupAndAccounting(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var mu sync.Mutex
	var steps []string
	var notifications []string
	gatewayCalled := false

	rt := newRunnerTestRuntime()
	// Wrap Exec/Spawn tracking by spying through a thin runtime wrapper.
	spy := &antigravitySpyRuntime{runnerTestRuntime: rt, onExec: func(cmd []string) {
		mu.Lock()
		steps = append(steps, "exec:"+strings.Join(cmd, " "))
		mu.Unlock()
	}, onSpawn: func(argv []string) Process {
		mu.Lock()
		steps = append(steps, "spawn:"+strings.Join(argv, " "))
		mu.Unlock()
		return adapterTestPiProcess(t, "", 0, func(line []byte, out *io.PipeWriter) error {
			// Login process reads pasted code and exits 0.
			if strings.Contains(string(line), "secret-oauth-code-123") {
				_ = out.Close()
			}
			return nil
		})
	}}
	// Pre-populate login stdout prompt via custom Spawn process.
	spy.loginPrompt = "Open this link in a browser to log in with Google:\n  https://accounts.google.com/o/oauth2/auth?scope=cloud-platform\nThen paste the authorization code:\n"

	results, err := RunCampaign(context.Background(), antigravityCampaign(t, true), store, RunOptions{
		AllowContainerOAuth: true,
		OAuthInput:          strings.NewReader("secret-oauth-code-123\n"),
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
				onEvent(Record{"type": "agent_start", "agent_id": "main", "parent_id": nil})
				if err := os.WriteFile(filepath.Join(rt.containers[cid].workspace, "answer.txt"), []byte("ok\n"), 0o644); err != nil {
					return err
				}
				onEvent(Record{
					"type": "agent_usage", "agent_id": "main", "parent_id": nil,
					"input_tokens": 120.0, "output_tokens": 30.0, "cached_read_tokens": 40.0,
					"total_tokens": 150.0, "cost_usd": nil, "usage_source": "agent_reported", "gateway_bypassed": true,
				})
				onEvent(Record{"type": "agent_end", "agent_id": "main", "parent_id": nil})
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
		t.Fatal("antigravity OAuth run must not open the OpenRouter gateway")
	}
	if len(results) != 1 || text(results[0]["status"]) != "completed" {
		t.Fatalf("unexpected results: %#v", results)
	}
	// 1. Verify pre-login security warning mentions cloud-platform, offline/refresh, and dedicated account.
	joinedNotify := strings.Join(notifications, "\n")
	for _, needle := range []string{"cloud-platform", "offline", "dedicated", "docs/security.md"} {
		if !strings.Contains(joinedNotify, needle) {
			t.Errorf("pre-login warning missing %q in:\n%s", needle, joinedNotify)
		}
	}
	if strings.Contains(joinedNotify, "secret-oauth-code-123") {
		t.Fatal("pasted OAuth code leaked into notifications")
	}
	// 2. Verify order: task.setup BEFORE login BEFORE adapter BEFORE credential cleanup.
	order := strings.Join(steps, " -> ")
	setupIdx := strings.Index(order, "exec:sh -c echo setup")
	loginIdx := strings.Index(order, "spawn:agy acp --login --disable-telemetry")
	adapterIdx := strings.Index(order, "adapter:antigravity")
	wipeIdx := strings.Index(order, "exec:rm -rf /home/agent/.config/antigravity /home/agent/.gemini")
	if setupIdx < 0 || loginIdx < 0 || adapterIdx < 0 || wipeIdx < 0 || !(setupIdx < loginIdx && loginIdx < adapterIdx && adapterIdx < wipeIdx) {
		t.Fatalf("hardening execution order violated: %s", order)
	}
	// 3. Verify honest gateway-bypassed accounting (cost_usd: nil, agent_reported tokens, cost_usd warning).
	metrics := object(results[0]["metrics"])
	if metrics["gateway_bypassed"] != true || metrics["usage_source"] != "agent_reported" || metrics["cost_usd"] != nil || metrics["accounting_complete"] != false {
		t.Fatalf("unexpected gateway-bypassed metrics: %#v", metrics)
	}
	if number(metrics["input_tokens"]) != 120 || number(metrics["output_tokens"]) != 30 || number(metrics["total_tokens"]) != 150 {
		t.Fatalf("missing agent-reported token counts: %#v", metrics)
	}
	caps := object(results[0]["measurement_capabilities"])
	if caps["gateway_bypassed"] != true || text(caps["request_attribution"]) != "gateway_bypassed_agent_reported" {
		t.Fatalf("unexpected measurement_capabilities: %#v", caps)
	}
	warnings := strings.Join(stringsOf(results[0]["warnings"]), "\n")
	if !strings.Contains(warnings, "cost_usd") {
		t.Fatalf("expected cost_usd limit warning, got %q", warnings)
	}
}

func TestRunCampaignAntigravityLoginFailureSkipsAgentAndEvaluation(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	adapterCalled := false
	results, err := RunCampaign(context.Background(), antigravityCampaign(t, false), store, RunOptions{
		AllowContainerOAuth: true,
		RuntimeFactory:      func() (Runtime, error) { return newRunnerTestRuntime(), nil },
		OAuthLogin: func(context.Context, Runtime, string, string, []string, string, func(string)) error {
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
	if adapterCalled {
		t.Fatal("adapter was called after OAuth login failure")
	}
	if len(results) != 1 || text(results[0]["status"]) != "infrastructure_failed" || results[0]["evaluation"] != nil {
		t.Fatalf("unexpected failed-login result: %#v", results)
	}
}

func TestRunCampaignAntigravityMultiTrialInputAndConcurrentNotify(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	campaign := antigravityCampaign(t, false)
	campaign["trials"] = 2
	var gotCodes []string
	var codesMu sync.Mutex
	// Deliberately unsynchronized slice to prove defaultAntigravityOAuthLogin serializes notify.
	var notices []string

	results, err := RunCampaign(context.Background(), campaign, store, RunOptions{
		AllowContainerOAuth: true,
		OAuthInput:          strings.NewReader("code-one\ncode-two\n"),
		RuntimeFactory: func() (Runtime, error) {
			return &antigravityMultiTrialRuntime{
				runnerTestRuntime: newRunnerTestRuntime(),
				onCode: func(code string) {
					codesMu.Lock()
					gotCodes = append(gotCodes, strings.TrimSpace(code))
					codesMu.Unlock()
				},
			}, nil
		},
		AdapterFactory: func(rt Runtime, cid string, _ []string, _ string) AgentAdapter {
			return antigravityTestAdapter(func(_ context.Context, _ string, _ string, onEvent EventHandler, _ AskHandler) error {
				onEvent(Record{"type": "agent_start", "agent_id": "main", "parent_id": nil})
				if err := os.WriteFile(filepath.Join(rt.(*antigravityMultiTrialRuntime).containers[cid].workspace, "answer.txt"), []byte("ok\n"), 0o644); err != nil {
					return err
				}
				onEvent(Record{"type": "agent_end", "agent_id": "main", "parent_id": nil})
				return nil
			})
		},
		Notify: func(msg string) { notices = append(notices, msg) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || text(results[0]["status"]) != "completed" || text(results[1]["status"]) != "completed" {
		t.Fatalf("expected both trials completed, got %#v", results)
	}
	if strings.Join(gotCodes, ",") != "code-one,code-two" {
		t.Fatalf("gotCodes=%v want [code-one code-two]", gotCodes)
	}
	if len(notices) == 0 {
		t.Fatal("expected login notifications")
	}
}

func TestRunCampaignAntigravityLoginFailureWipesCredsAndDoesNotStealNextInput(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	pr, pw := io.Pipe()
	defer pw.Close()

	campaign := antigravityCampaign(t, false)
	campaign["trials"] = 2

	var mu sync.Mutex
	var wipes int
	var trial int
	var trial2Code string

	results, err := RunCampaign(context.Background(), campaign, store, RunOptions{
		AllowContainerOAuth: true,
		OAuthInput:          pr,
		RuntimeFactory: func() (Runtime, error) {
			mu.Lock()
			trial++
			current := trial
			mu.Unlock()
			return &antigravityMultiTrialRuntime{
				runnerTestRuntime: newRunnerTestRuntime(),
				failExit:          current == 1,
				onSpawnReady: func() {
					if current == 2 {
						go func() { _, _ = io.WriteString(pw, "trial-2-code\n") }()
					}
				},
				onCode: func(code string) {
					mu.Lock()
					trial2Code = strings.TrimSpace(code)
					mu.Unlock()
				},
				onWipe: func() {
					mu.Lock()
					wipes++
					mu.Unlock()
				},
			}, nil
		},
		AdapterFactory: func(rt Runtime, cid string, _ []string, _ string) AgentAdapter {
			return antigravityTestAdapter(func(_ context.Context, _ string, _ string, onEvent EventHandler, _ AskHandler) error {
				onEvent(Record{"type": "agent_start", "agent_id": "main", "parent_id": nil})
				if err := os.WriteFile(filepath.Join(rt.(*antigravityMultiTrialRuntime).containers[cid].workspace, "answer.txt"), []byte("ok\n"), 0o644); err != nil {
					return err
				}
				onEvent(Record{"type": "agent_end", "agent_id": "main", "parent_id": nil})
				return nil
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || text(results[0]["status"]) != "infrastructure_failed" || text(results[1]["status"]) != "completed" {
		t.Fatalf("unexpected statuses: %v %v", results[0]["status"], results[1]["status"])
	}
	if trial2Code != "trial-2-code" {
		t.Fatalf("trial 2 received code %q, want trial-2-code", trial2Code)
	}
	if wipes != 2 {
		t.Fatalf("expected credential wipe on both failed and succeeded login trials, got %d", wipes)
	}
}

func TestRunCampaignAntigravityStopDuringLoginMarksIncompleteAndWipesCreds(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	wiped := false
	rt := &antigravitySpyRuntime{
		runnerTestRuntime: newRunnerTestRuntime(),
		onExec: func(cmd []string) {
			if len(cmd) > 0 && cmd[0] == "rm" {
				wiped = true
			}
		},
	}
	results, err := RunCampaign(context.Background(), antigravityCampaign(t, false), store, RunOptions{
		AllowContainerOAuth: true,
		RuntimeFactory:      func() (Runtime, error) { return rt, nil },
		OAuthLogin: func(_ context.Context, _ Runtime, _ string, _ string, _ []string, runID string, _ func(string)) error {
			return store.Stop(runID)
		},
		AdapterFactory: func(Runtime, string, []string, string) AgentAdapter {
			t.Fatal("adapter should not run after stop during login")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || text(results[0]["status"]) != "incomplete" || text(results[0]["stop_reason"]) != "manual_stop" {
		t.Fatalf("expected incomplete/manual_stop, got status=%v stop_reason=%v", results[0]["status"], results[0]["stop_reason"])
	}
	if !wiped {
		t.Fatal("credential wipe did not run when stop occurred during login")
	}
}

func TestRunCampaignAntigravityCancelUnblocksQueuedOAuthWorker(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	campaign := antigravityCampaign(t, false)
	campaign["trials"] = 2
	campaign["concurrency"] = 2

	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{}, 2)
	var calls int
	var mu sync.Mutex
	done := make(chan []Record, 1)
	go func() {
		results, _ := RunCampaign(ctx, campaign, store, RunOptions{
			AllowContainerOAuth: true,
			RuntimeFactory:      func() (Runtime, error) { return newRunnerTestRuntime(), nil },
			OAuthLogin: func(loginCtx context.Context, _ Runtime, _ string, _ string, _ []string, _ string, _ func(string)) error {
				mu.Lock()
				calls++
				mu.Unlock()
				entered <- struct{}{}
				<-loginCtx.Done()
				return loginCtx.Err()
			},
		})
		done <- results
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first worker did not enter OAuthLogin")
	}
	cancel()
	select {
	case results := <-done:
		if len(results) != 2 {
			t.Fatalf("expected 2 results, got %d", len(results))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled campaign blocked on queued OAuth worker")
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("expected queued worker to cancel before calling OAuthLogin, got %d calls", gotCalls)
	}
}

type antigravityMultiTrialRuntime struct {
	*runnerTestRuntime
	failExit     bool
	onSpawnReady func()
	onCode       func(string)
	onWipe       func()
}

func (r *antigravityMultiTrialRuntime) Exec(ctx context.Context, id string, command []string, timeout time.Duration) (ExecResult, error) {
	if len(command) > 0 && command[0] == "python3" {
		return ExecResult{Stdout: "revoked\n"}, nil
	}
	if len(command) > 0 && command[0] == "rm" {
		if r.onWipe != nil {
			r.onWipe()
		}
		return ExecResult{}, nil
	}
	return r.runnerTestRuntime.Exec(ctx, id, command, timeout)
}

func (r *antigravityMultiTrialRuntime) Spawn(_ context.Context, _ string, argv []string, _ bool) (Process, error) {
	// Cleanup's ACP sign-out processes answer like a signed-out agy 1.5.20.
	if len(argv) > 1 && argv[1] == "acp" && !strings.Contains(strings.Join(argv, " "), "--login") {
		return fakeAgyACP(signedOutAgy(nil)), nil
	}
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	stdin := &adapterTestWriter{}
	exitCode := 0
	if r.failExit {
		exitCode = 1
	}
	proc := &adapterTestProcess{
		stdin: stdin, stdout: outR, stderr: errR,
		waitCode: exitCode, running: true,
		closeOutput: func() { _ = outW.Close(); _ = errW.Close() },
	}
	if r.failExit {
		go func() {
			_, _ = outW.Write([]byte("login failed\n"))
			_ = outW.Close()
			_ = errW.Close()
			_ = proc.Terminate()
		}()
		return proc, nil
	}
	stdin.write = func(p []byte) error {
		if r.onCode != nil {
			r.onCode(string(p))
		}
		if strings.Contains(string(p), "\n") {
			go func() {
				_ = outW.Close()
				_ = errW.Close()
				_ = proc.Terminate()
			}()
		}
		return nil
	}
	go func() {
		_, _ = outW.Write([]byte("stdout line 1\nstdout line 2\n"))
	}()
	go func() {
		_, _ = errW.Write([]byte("stderr line 1\nstderr line 2\n"))
	}()
	if r.onSpawnReady != nil {
		r.onSpawnReady()
	}
	return proc, nil
}

type antigravityTestAdapter func(context.Context, string, string, EventHandler, AskHandler) error

func (f antigravityTestAdapter) Run(ctx context.Context, prompt, model string, onEvent EventHandler, ask AskHandler) error {
	return f(ctx, prompt, model, onEvent, ask)
}

type antigravitySpyRuntime struct {
	*runnerTestRuntime
	onExec      func([]string)
	onSpawn     func([]string) Process
	loginPrompt string
	// logoutCode is the exit code returned for `claude auth logout`.
	logoutCode int
}

func (r *antigravitySpyRuntime) Exec(ctx context.Context, id string, command []string, timeout time.Duration) (ExecResult, error) {
	if r.onExec != nil {
		r.onExec(command)
	}
	if len(command) > 0 && command[0] == "python3" {
		return ExecResult{Stdout: "revoked\n"}, nil
	}
	switch strings.Join(command, " ") {
	case "claude auth logout":
		return ExecResult{ReturnCode: r.logoutCode}, nil
	case "claude auth status --json":
		return ExecResult{ReturnCode: 1, Stdout: `{"loggedIn":false}`}, nil
	}
	if len(command) > 0 && command[0] == "rm" {
		return ExecResult{}, nil
	}
	return r.runnerTestRuntime.Exec(ctx, id, command, timeout)
}

func (r *antigravitySpyRuntime) Spawn(_ context.Context, _ string, argv []string, _ bool) (Process, error) {
	if r.onSpawn != nil {
		_ = r.onSpawn(argv)
	}
	// Cleanup's ACP sign-out processes answer like a signed-out agy 1.5.20.
	if len(argv) > 1 && argv[1] == "acp" && !strings.Contains(strings.Join(argv, " "), "--login") {
		return fakeAgyACP(signedOutAgy(nil)), nil
	}
	reader, writer := io.Pipe()
	stdin := &adapterTestWriter{}
	proc := &adapterTestProcess{
		stdin: stdin, stdout: reader, stderr: io.NopCloser(strings.NewReader("")),
		waitCode: 0, running: true, closeOutput: func() { _ = writer.Close() },
	}
	stdin.write = func(p []byte) error {
		if strings.Contains(string(p), "\n") {
			go func() {
				_ = writer.Close()
				_ = proc.Terminate()
			}()
		}
		return nil
	}
	go func() {
		_, _ = writer.Write([]byte(r.loginPrompt))
	}()
	return proc, nil
}
