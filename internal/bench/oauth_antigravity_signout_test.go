package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAgyACP returns a fake `agy acp` process. reply receives each request
// and returns the JSON-RPC response record, or nil to stay silent; closing
// stdout early is requested by returning a record with "close": true.
func fakeAgyACP(reply func(method string, request Record) Record) *adapterTestProcess {
	reader, writer := io.Pipe()
	stdin := &adapterTestWriter{}
	process := &adapterTestProcess{stdin: stdin, stdout: reader, stderr: io.NopCloser(strings.NewReader("")),
		running: true, closeOutput: func() { _ = writer.Close() }}
	stdin.write = func(p []byte) error {
		for _, line := range bytes.Split(bytes.TrimSpace(p), []byte("\n")) {
			var request Record
			if err := json.Unmarshal(line, &request); err != nil {
				return err
			}
			response := reply(text(request["method"]), request)
			switch {
			case response == nil:
			case response["close"] == true:
				go func() { _ = writer.Close() }()
			default:
				response["jsonrpc"], response["id"] = "2.0", request["id"]
				go func() { _, _ = writer.Write(adapterTestJSONLine(response)) }()
			}
		}
		return nil
	}
	return process
}

// signedOutAgy answers like the pinned agy 1.5.20 after a successful logout.
func signedOutAgy(overrides map[string]Record) func(string, Record) Record {
	return func(method string, _ Record) Record {
		if response, ok := overrides[method]; ok {
			if response == nil {
				return nil
			}
			return cloneRecord(response)
		}
		switch method {
		case "initialize":
			return Record{"result": Record{"protocolVersion": 1}}
		case "logout":
			return Record{"result": Record{}}
		case "session/new":
			return Record{"error": Record{"code": -32000, "message": "Authentication required"}}
		}
		return Record{"error": Record{"code": -32601, "message": "Method not found"}}
	}
}

// acpScriptRuntime scripts Exec like scriptedExecRuntime and returns a new
// fake ACP process for every Spawn.
type acpScriptRuntime struct {
	scriptedExecRuntime
	spawnErr error
	reply    func(string, Record) Record
}

func (r *acpScriptRuntime) Spawn(_ context.Context, _ string, argv []string, _ bool) (Process, error) {
	r.mu.Lock()
	r.execs = append(r.execs, "spawn:"+strings.Join(argv, " "))
	r.mu.Unlock()
	if r.spawnErr != nil {
		return nil, r.spawnErr
	}
	return fakeAgyACP(r.reply), nil
}

func TestCleanupContainerOAuthVerifiesAntigravitySignOut(t *testing.T) {
	previous := antigravitySignOutTimeout
	antigravitySignOutTimeout = 300 * time.Millisecond
	defer func() { antigravitySignOutTimeout = previous }()
	const wipe = "rm -rf /home/agent/.config/antigravity /home/agent/.gemini"

	ok := &acpScriptRuntime{scriptedExecRuntime: scriptedExecRuntime{script: cleanupScript(nil, nil)}, reply: signedOutAgy(nil)}
	if err := cleanupContainerOAuth(ok, "cid", "antigravity", []string{"/opt/agy", "--extra"}); err != nil {
		t.Fatalf("verified sign-out failed: %v", err)
	}
	if len(ok.execs) != 5 || !strings.HasPrefix(ok.execs[0], "python3 -c ") ||
		ok.execs[1] != "spawn:/opt/agy acp --disable-telemetry" || ok.execs[2] != "spawn:/opt/agy acp --disable-telemetry" || ok.execs[3] != wipe {
		t.Fatalf("revocation must come before ACP logout, then the wipe:\n%s", strings.Join(ok.execs, "\n"))
	}
	if !strings.Contains(ok.execs[0], "https://oauth2.googleapis.com/revoke") || !strings.Contains(ok.execs[0], "antigravity-oauth-token") {
		t.Fatalf("revocation must read the container token file and call Google's revocation endpoint: %s", ok.execs[0])
	}
	for _, tt := range []struct {
		name   string
		result ExecResult
		err    error
		want   string
	}{
		{"revocation rejected", ExecResult{Stdout: "revoke-failed 400 invalid_request\n"}, nil, "Antigravity token revocation failed: revoke-failed 400 invalid_request"},
		{"revocation exec fails", ExecResult{}, io.ErrClosedPipe, "Antigravity token revocation"},
		{"unreadable token file", ExecResult{ReturnCode: 1, Stdout: "unreadable-token\n"}, nil, "Antigravity token revocation failed: unreadable-token"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runtime := &acpScriptRuntime{scriptedExecRuntime: scriptedExecRuntime{script: func(argv string) (ExecResult, error) {
				if strings.HasPrefix(argv, "python3 -c ") {
					return tt.result, tt.err
				}
				return cleanupScript(nil, nil)(argv)
			}}, reply: signedOutAgy(nil)}
			err := cleanupContainerOAuth(runtime, "cid", "antigravity", nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err=%v want %q", err, tt.want)
			}
			if !strings.Contains(strings.Join(runtime.execs, "\n"), wipe) {
				t.Fatal("logout and the wipe must still run after a failed revocation")
			}
		})
	}
	noToken := &acpScriptRuntime{scriptedExecRuntime: scriptedExecRuntime{script: func(argv string) (ExecResult, error) {
		if strings.HasPrefix(argv, "python3 -c ") {
			return ExecResult{Stdout: "no-token\n"}, nil
		}
		return cleanupScript(nil, nil)(argv)
	}}, reply: signedOutAgy(nil)}
	if err := cleanupContainerOAuth(noToken, "cid", "antigravity", nil); err != nil {
		t.Fatalf("no token file (login never completed) is not a failure: %v", err)
	}

	for _, tt := range []struct {
		name      string
		overrides map[string]Record
		spawnErr  error
		want      string
	}{
		{"logout error", map[string]Record{"logout": {"error": Record{"code": -32603, "message": "revocation failed"}}}, nil, "Antigravity ACP logout failed: revocation failed"},
		{"logout timeout", map[string]Record{"logout": nil}, nil, "Antigravity ACP logout timed out"},
		{"early exit", map[string]Record{"logout": {"close": true}}, nil, "Antigravity ACP closed before replying to logout"},
		{"still authenticated", map[string]Record{"session/new": {"result": Record{"sessionId": "s1"}}}, nil, "Antigravity session/new succeeded after logout"},
		{"unexpected session/new error", map[string]Record{"session/new": {"error": Record{"code": -32603, "message": "internal"}}}, nil, "Antigravity session/new after logout returned an unexpected error: internal"},
		{"spawn fails", nil, errors.New("exec failed"), "start Antigravity ACP sign-out"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runtime := &acpScriptRuntime{scriptedExecRuntime: scriptedExecRuntime{script: cleanupScript(nil, nil)},
				reply: signedOutAgy(tt.overrides), spawnErr: tt.spawnErr}
			err := cleanupContainerOAuth(runtime, "cid", "antigravity", nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err=%v want %q", err, tt.want)
			}
			if !strings.Contains(strings.Join(runtime.execs, "\n"), wipe) {
				t.Fatal("the wipe must run even when sign-out fails")
			}
		})
	}
}

func TestRunCampaignAntigravityRecordsVerifiedSignOut(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var mu sync.Mutex
	var steps []string
	spy := &antigravitySpyRuntime{runnerTestRuntime: newRunnerTestRuntime(), onSpawn: func(argv []string) Process {
		mu.Lock()
		steps = append(steps, "spawn:"+strings.Join(argv, " "))
		mu.Unlock()
		return nil
	}}
	results, err := RunCampaign(context.Background(), antigravityCampaign(t, false), store, RunOptions{
		AllowContainerOAuth: true,
		RuntimeFactory:      func() (Runtime, error) { return spy, nil },
		OAuthLogin:          func(context.Context, Runtime, string, string, []string, string, func(string)) error { return nil },
		AdapterFactory: func(Runtime, string, []string, string) AgentAdapter {
			return antigravityTestAdapter(func(context.Context, string, string, EventHandler, AskHandler) error { return nil })
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleanup := object(results[0]["credential_cleanup"]); cleanup["status"] != "verified" {
		t.Fatalf("antigravity sign-out must be verified and recorded: %#v", results[0]["credential_cleanup"])
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Count(strings.Join(steps, "\n"), "spawn:agy acp --disable-telemetry") != 2 {
		t.Fatalf("expected logout and verification ACP processes: %q", steps)
	}
}

// slowSignOutRuntime never answers ACP logout and records the context state
// of every Exec, to prove the wipe gets its own deadline.
type slowSignOutRuntime struct {
	acpScriptRuntime
	ctxErrs []error
}

func (r *slowSignOutRuntime) Exec(ctx context.Context, id string, command []string, timeout time.Duration) (ExecResult, error) {
	r.mu.Lock()
	r.ctxErrs = append(r.ctxErrs, ctx.Err())
	r.mu.Unlock()
	return r.acpScriptRuntime.Exec(ctx, id, command, timeout)
}

func TestCleanupContainerOAuthWipeKeepsItsOwnDeadlineAfterSlowSignOut(t *testing.T) {
	previousTimeout, previousBudget := antigravitySignOutTimeout, containerOAuthSignOutBudget
	antigravitySignOutTimeout, containerOAuthSignOutBudget = time.Second, 200*time.Millisecond
	defer func() { antigravitySignOutTimeout, containerOAuthSignOutBudget = previousTimeout, previousBudget }()
	runtime := &slowSignOutRuntime{acpScriptRuntime: acpScriptRuntime{
		scriptedExecRuntime: scriptedExecRuntime{script: cleanupScript(nil, nil)}, reply: signedOutAgy(map[string]Record{"logout": nil})}}
	started := time.Now()
	err := cleanupContainerOAuth(runtime, "cid", "antigravity", nil)
	if err == nil || !strings.Contains(err.Error(), "Antigravity ACP logout timed out: sign-out budget exhausted") {
		t.Fatalf("slow sign-out must fail on the budget: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 900*time.Millisecond {
		t.Fatalf("the budget (200ms) must stop sign-out before the 1s reply timeout: %s", elapsed)
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	// Revocation runs first in the sign-out budget, then the wipe and check.
	if len(runtime.ctxErrs) != 3 || runtime.ctxErrs[1] != nil || runtime.ctxErrs[2] != nil {
		t.Fatalf("wipe and check must run with a live context: %v", runtime.ctxErrs)
	}
}

func TestRunCampaignAntigravityFailedSignOutFailsRunButKeepsEvaluation(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	spy := &stillSignedInSpyRuntime{antigravitySpyRuntime{runnerTestRuntime: newRunnerTestRuntime()}}
	results, err := RunCampaign(context.Background(), antigravityCampaign(t, false), store, RunOptions{
		AllowContainerOAuth: true,
		RuntimeFactory:      func() (Runtime, error) { return spy, nil },
		OAuthLogin:          func(context.Context, Runtime, string, string, []string, string, func(string)) error { return nil },
		AdapterFactory: func(_ Runtime, cid string, _ []string, _ string) AgentAdapter {
			return antigravityTestAdapter(func(context.Context, string, string, EventHandler, AskHandler) error { return nil })
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	result := results[0]
	cleanup := object(result["credential_cleanup"])
	if text(result["status"]) != "infrastructure_failed" || result["infrastructure_incidents"] != true || cleanup["status"] != "failed" ||
		!strings.Contains(text(cleanup["error"]), "Antigravity session/new succeeded after logout") {
		t.Fatalf("a failed sign-out must fail the run and be recorded: %#v", result)
	}
	if object(result["evaluation"])["score_percent"] == nil {
		t.Fatalf("evaluation still runs: %#v", result["evaluation"])
	}
}

// stillSignedInSpyRuntime answers ACP sign-out as if logout did not take effect.
type stillSignedInSpyRuntime struct{ antigravitySpyRuntime }

func (r *stillSignedInSpyRuntime) Spawn(ctx context.Context, id string, argv []string, capture bool) (Process, error) {
	if len(argv) > 1 && argv[1] == "acp" && !strings.Contains(strings.Join(argv, " "), "--login") {
		return fakeAgyACP(signedOutAgy(map[string]Record{"session/new": {"result": Record{"sessionId": "s1"}}})), nil
	}
	return r.antigravitySpyRuntime.Spawn(ctx, id, argv, capture)
}
