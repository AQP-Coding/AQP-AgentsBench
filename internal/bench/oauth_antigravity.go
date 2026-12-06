package bench

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// containerOAuthOptInError gates every container OAuth run behind explicit consent.
	containerOAuthOptInError = "Container OAuth agents (antigravity, claude-code) require explicit --allow-container-oauth opt-in (each run signs in inside the container, which keeps a refresh token in container tmpfs during the run; see docs/security.md)"
	// antigravityOAuthWarning is emitted immediately before each interactive container login.
	antigravityOAuthWarning = "WARNING [container-oauth]: Antigravity login (agy acp --login) requests " +
		"access_type=offline (refresh token) and scope=https://www.googleapis.com/auth/cloud-platform inside " +
		"the container's /home/agent tmpfs. Untrusted workspace code or commands running during the benchmark " +
		"can read and exfiltrate this token. Use a dedicated benchmark-only Google account, not your primary " +
		"account. task.setup has already finished; ACP logout and container credential cleanup run immediately " +
		"after the agent finishes. See docs/security.md."
	// claudeCodeOAuthWarning is emitted immediately before each interactive Claude Code login.
	claudeCodeOAuthWarning = "WARNING [container-oauth]: Claude Code login (claude auth login --claudeai) stores a claude.ai " +
		"OAuth access token and refresh token (scopes include user:inference, user:file_upload, user:mcp_servers, " +
		"user:sessions:claude_code; the login lasts about 30 days) in the container's /home/agent tmpfs. Untrusted " +
		"workspace code or commands running during the benchmark can read and exfiltrate them. Use a dedicated " +
		"benchmark-only account or an isolated Team seat, not your primary account. task.setup has already finished; " +
		"claude auth logout and container credential cleanup run immediately after the agent finishes. Open the URL " +
		"below in a browser on this machine, sign in, and paste the code here. See docs/security.md."
)

// containerOAuthKind reports whether an agent kind signs in inside its own
// container and therefore bypasses the OpenRouter gateway.
func containerOAuthKind(kind string) bool {
	return kind == "antigravity" || kind == "claude-code"
}

// containerOAuthLabel names a container OAuth agent kind in warnings and errors.
func containerOAuthLabel(kind string) string {
	if kind == "claude-code" {
		return "Claude Code"
	}
	return "Antigravity"
}

func campaignNeedsGatewayKey(campaign Record) bool {
	for _, agent := range records(campaign["agents"]) {
		if !containerOAuthKind(text(agent["kind"])) {
			return true
		}
	}
	return false
}

func campaignNeedsContainerOAuth(campaign Record) bool {
	for _, agent := range records(campaign["agents"]) {
		if containerOAuthKind(text(agent["kind"])) {
			return true
		}
	}
	return false
}

type oauthLine struct {
	text string
	err  error
}

// oauthLineSource owns one bufio.Reader and one reader goroutine over an
// operator input stream so sequential trials never over-read/discard buffered
// lines or leak competing readers onto the same io.Reader.
type oauthLineSource struct {
	input io.Reader
	once  sync.Once
	lines chan oauthLine
}

func newOAuthLineSource(input io.Reader) *oauthLineSource {
	if input == nil {
		input = os.Stdin
	}
	return &oauthLineSource{input: input, lines: make(chan oauthLine)}
}

func (s *oauthLineSource) readLine(ctx context.Context) (string, error) {
	s.once.Do(func() {
		go func() {
			defer close(s.lines)
			reader := bufio.NewReader(s.input)
			for {
				line, err := reader.ReadString('\n')
				if line != "" || err == nil {
					s.lines <- oauthLine{text: line, err: err}
				} else {
					s.lines <- oauthLine{err: err}
				}
				if err != nil {
					return
				}
			}
		}()
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case item, ok := <-s.lines:
		if !ok {
			return "", io.EOF
		}
		return item.text, item.err
	}
}

// defaultContainerOAuthLogin runs the per-run login of a container OAuth agent kind.
func defaultContainerOAuthLogin(ctx context.Context, runtimeHandle Runtime, container, kind string, command []string, runID string, source *oauthLineSource, notify func(string)) error {
	if kind == "claude-code" {
		return defaultClaudeCodeOAuthLogin(ctx, runtimeHandle, container, command, source, notify)
	}
	return defaultAntigravityOAuthLogin(ctx, runtimeHandle, container, command, runID, source, notify)
}

// defaultAntigravityOAuthLogin emits the security warning and drives one
// ephemeral `agy acp --login --disable-telemetry` inside the container.
// The pasted authorization code is sent only to the container's stdin and is
// never logged, notified, or persisted in run artifacts.
func defaultAntigravityOAuthLogin(ctx context.Context, runtimeHandle Runtime, container string, command []string, _ string, source *oauthLineSource, notify func(string)) error {
	if len(command) == 0 {
		command = []string{"agy"}
	}
	argv := append(append([]string(nil), command...), "acp", "--login", "--disable-telemetry")
	return runContainerOAuthLogin(ctx, runtimeHandle, container, argv, "Antigravity", antigravityOAuthWarning, source, notify)
}

// defaultClaudeCodeOAuthLogin emits the security warning and drives one
// ephemeral `claude auth login --claudeai` inside the container. Only the
// command's executable is used: extra agent argv such as --effort is not a
// login option. The pasted code goes only to the container's stdin.
func defaultClaudeCodeOAuthLogin(ctx context.Context, runtimeHandle Runtime, container string, command []string, source *oauthLineSource, notify func(string)) error {
	executable := "claude"
	if len(command) > 0 {
		executable = command[0]
	}
	argv := []string{executable, "auth", "login", "--claudeai"}
	return runContainerOAuthLogin(ctx, runtimeHandle, container, argv, "Claude Code", claudeCodeOAuthWarning, source, notify)
}

// runContainerOAuthLogin emits warning, runs argv in the container, relays its
// output lines to notify, and sends one operator line to its stdin. The line is
// never logged, notified, or persisted in run artifacts.
func runContainerOAuthLogin(ctx context.Context, runtimeHandle Runtime, container string, argv []string, label, warning string, source *oauthLineSource, notify func(string)) error {
	ctx = adapterContext(ctx)
	if notify == nil {
		notify = func(string) {}
	}
	if source == nil {
		source = newOAuthLineSource(os.Stdin)
	}
	var notifyMu sync.Mutex
	safeNotify := func(msg string) {
		notifyMu.Lock()
		notify(msg)
		notifyMu.Unlock()
	}
	safeNotify(warning)
	process, err := runtimeHandle.Spawn(ctx, container, argv, true)
	if err != nil {
		return fmt.Errorf("start %s OAuth login: %w", label, err)
	}
	if process == nil {
		return fmt.Errorf("%s OAuth login process was not created", label)
	}
	waitDone := adapterWaitProcess(process)
	if process.Stdin() == nil || process.Stdout() == nil {
		adapterFinishProcess(process, waitDone)
		return fmt.Errorf("%s OAuth login process did not provide stdin and stdout", label)
	}
	stdin, stdout := process.Stdin(), process.Stdout()
	stderr := process.Stderr()
	if stderr == nil {
		stderr = io.NopCloser(strings.NewReader(""))
	}

	loginCtx, loginCancel := context.WithCancel(ctx)
	defer loginCancel()

	var ioWait sync.WaitGroup
	streamLines := func(reader io.Reader) {
		defer ioWait.Done()
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 64*1024)
		scanner.Split(scanOAuthLoginOutput)
		for scanner.Scan() {
			if loginCtx.Err() != nil {
				return
			}
			safeNotify(scanner.Text())
		}
	}
	ioWait.Add(2)
	go streamLines(stdout)
	go streamLines(stderr)

	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		line, readErr := source.readLine(loginCtx)
		if loginCtx.Err() != nil {
			return
		}
		if readErr != nil && line == "" {
			_ = stdin.Close()
			return
		}
		if !strings.HasSuffix(line, "\n") {
			line += "\n"
		}
		_, _ = io.WriteString(stdin, line)
		_ = stdin.Close()
	}()

	drainStreams := func() {
		loginCancel()
		_ = stdout.Close()
		_ = stderr.Close()
		done := make(chan struct{})
		go func() {
			ioWait.Wait()
			<-inputDone
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}

	var exitCode int
	var waitErr error
	select {
	case <-ctx.Done():
		loginCancel()
		adapterStopContainer(runtimeHandle, container)
		adapterFinishProcess(process, waitDone)
		drainStreams()
		return ctx.Err()
	case <-waitDone.done:
		exitCode, waitErr = waitDone.result.code, waitDone.result.err
	}
	drainStreams()
	if waitErr != nil {
		return fmt.Errorf("%s OAuth login failed: %w", label, waitErr)
	}
	if exitCode != 0 {
		return fmt.Errorf("%s OAuth login failed (exit code %d)", label, exitCode)
	}
	return nil
}

// scanOAuthLoginOutput splits login output into lines, and also emits a
// pending input prompt that ends with "> " and no newline, such as Claude
// Code's "Paste code here if prompted > ", so the operator sees it before typing.
func scanOAuthLoginOutput(data []byte, atEOF bool) (int, []byte, error) {
	advance, token, err := bufio.ScanLines(data, atEOF)
	if advance > 0 || token != nil || err != nil {
		return advance, token, err
	}
	if bytes.HasSuffix(data, []byte("> ")) {
		return len(data), bytes.TrimRight(data, " "), nil
	}
	return 0, nil, nil
}

// cleanupContainerOAuth signs out and wipes ephemeral OAuth files inside
// container /home/agent tmpfs, then verifies the result, before container stop
// and workspace export. For claude-code it requires `claude auth logout` to
// succeed and `claude auth status --json` to report loggedIn false (that
// command exits 1 when logged out, so only its JSON is read, and never logged).
// Logout deletes .credentials.json but keeps ~/.claude.json, so both state
// paths are removed and checked. The wipe runs even when logout fails; every
// failure is returned, joined.
func cleanupContainerOAuth(runtimeHandle Runtime, container, kind string, command []string) error {
	if runtimeHandle == nil || container == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	var failures []error
	run := func(name string, argv []string) (ExecResult, bool) {
		result, err := runtimeHandle.Exec(ctx, container, argv, 15*time.Second)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", name, err))
			return result, false
		}
		return result, true
	}
	paths := []string{"/home/agent/.config/antigravity", "/home/agent/.gemini"}
	if kind == "claude-code" {
		executable := "claude"
		if len(command) > 0 {
			executable = command[0]
		}
		paths = []string{"/home/agent/.claude", "/home/agent/.claude.json"}
		if logout, ok := run("claude auth logout", []string{executable, "auth", "logout"}); ok {
			if logout.ReturnCode != 0 {
				failures = append(failures, fmt.Errorf("claude auth logout exited with code %d: %s", logout.ReturnCode, strings.TrimSpace(logout.Stderr)))
			} else if status, ok := run("claude auth status", []string{executable, "auth", "status", "--json"}); ok {
				var state Record
				if err := decodeJSON([]byte(status.Stdout), &state); err != nil || state["loggedIn"] != false {
					failures = append(failures, errors.New("claude auth status after logout does not report loggedIn: false"))
				}
			}
		}
	}
	if wipe, ok := run("rm -rf", append([]string{"rm", "-rf"}, paths...)); ok && wipe.ReturnCode != 0 {
		failures = append(failures, fmt.Errorf("rm -rf exited with code %d: %s", wipe.ReturnCode, strings.TrimSpace(wipe.Stderr)))
	}
	check := append([]string{"sh", "-c", `for p in "$@"; do if [ -e "$p" ]; then echo "$p"; exit 1; fi; done`, "sh"}, paths...)
	if remain, ok := run("credential file check", check); ok && remain.ReturnCode != 0 {
		failures = append(failures, fmt.Errorf("credential files remain: %s", strings.TrimSpace(remain.Stdout)))
	}
	return errors.Join(failures...)
}

// antigravityBypassedMetrics builds an honest gateway-bypassed metrics record
// from optional agent-reported token usage of any container OAuth agent kind,
// keeping cost_usd nil.
func antigravityBypassedMetrics(usage Record) Record {
	metrics := Record{
		"request_count":       0,
		"accounting_complete": false,
		"gateway_bypassed":    true,
		"usage_source":        "agent_reported",
		"cost_usd":            nil,
		"known_cost_usd":      0.0,
		"input_tokens":        nil,
		"known_input_tokens":  0.0,
		"output_tokens":       nil,
		"known_output_tokens": 0.0,
		"network_failures":    0,
		"agents":              Record{},
	}
	if usage == nil {
		return metrics
	}
	if numeric(usage["input_tokens"]) {
		v := number(usage["input_tokens"])
		metrics["input_tokens"], metrics["known_input_tokens"] = v, v
	}
	if numeric(usage["output_tokens"]) {
		v := number(usage["output_tokens"])
		metrics["output_tokens"], metrics["known_output_tokens"] = v, v
	}
	for _, key := range []string{"cached_read_tokens", "cached_write_tokens", "thought_tokens", "total_tokens"} {
		if numeric(usage[key]) {
			metrics[key] = number(usage[key])
		}
	}
	return metrics
}
