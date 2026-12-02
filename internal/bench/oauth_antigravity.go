package bench

import (
	"bufio"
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
	// antigravityOAuthOptInError gates every container OAuth run behind explicit consent.
	antigravityOAuthOptInError = "Antigravity runs require explicit --allow-container-oauth opt-in (Google OAuth places an offline cloud-platform token in container tmpfs during the run; see docs/security.md)"
	// antigravityOAuthWarning is emitted immediately before each interactive container login.
	antigravityOAuthWarning = "WARNING [container-oauth]: Antigravity login (agy acp --login) requests " +
		"access_type=offline (refresh token) and scope=https://www.googleapis.com/auth/cloud-platform inside " +
		"the container's /home/agent tmpfs. Untrusted workspace code or commands running during the benchmark " +
		"can read and exfiltrate this token. Use a dedicated benchmark-only Google account, not your primary " +
		"account. task.setup has already finished; ACP logout and container credential cleanup run immediately " +
		"after the agent finishes. See docs/security.md."
)

func campaignNeedsGatewayKey(campaign Record) bool {
	for _, agent := range records(campaign["agents"]) {
		if text(agent["kind"]) != "antigravity" {
			return true
		}
	}
	return false
}

func campaignNeedsContainerOAuth(campaign Record) bool {
	for _, agent := range records(campaign["agents"]) {
		if text(agent["kind"]) == "antigravity" {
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

// defaultAntigravityOAuthLogin emits the security warning and drives one
// ephemeral `agy acp --login --disable-telemetry` inside the container.
// The pasted authorization code is sent only to the container's stdin and is
// never logged, notified, or persisted in run artifacts.
func defaultAntigravityOAuthLogin(ctx context.Context, runtimeHandle Runtime, container string, command []string, _ string, source *oauthLineSource, notify func(string)) error {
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
	safeNotify(antigravityOAuthWarning)
	if len(command) == 0 {
		command = []string{"agy"}
	}
	argv := append(append([]string(nil), command...), "acp", "--login", "--disable-telemetry")
	process, err := runtimeHandle.Spawn(ctx, container, argv, true)
	if err != nil {
		return fmt.Errorf("start Antigravity OAuth login: %w", err)
	}
	if process == nil {
		return errors.New("Antigravity OAuth login process was not created")
	}
	waitDone := adapterWaitProcess(process)
	if process.Stdin() == nil || process.Stdout() == nil {
		adapterFinishProcess(process, waitDone)
		return errors.New("Antigravity OAuth login process did not provide stdin and stdout")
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
		return fmt.Errorf("Antigravity OAuth login failed: %w", waitErr)
	}
	if exitCode != 0 {
		return fmt.Errorf("Antigravity OAuth login failed (exit code %d)", exitCode)
	}
	return nil
}

// cleanupAntigravityCredentials wipes ephemeral OAuth files inside container
// /home/agent tmpfs before container stop and workspace export.
func cleanupAntigravityCredentials(runtimeHandle Runtime, container string) {
	if runtimeHandle == nil || container == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _ = runtimeHandle.Exec(ctx, container, []string{"rm", "-rf", "/home/agent/.config/antigravity", "/home/agent/.gemini"}, 15*time.Second)
}

// antigravityBypassedMetrics builds an honest gateway-bypassed metrics record
// from optional agent-reported ACP token usage, keeping cost_usd nil.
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
