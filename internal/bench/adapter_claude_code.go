package bench

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// adapterClaudeRecordLimit bounds one Claude Code stream-json record, not the stream.
const adapterClaudeRecordLimit = 8 * 1024 * 1024

// ClaudeCodeAdapter runs one prompt through the official `claude` CLI in print
// mode with newline-delimited stream-json output. The prompt goes to stdin, so
// text starting with a dash cannot be read as a flag. The turn ends only with
// the final `result` event: a closed stream without it is a failure. Runs pass
// --dangerously-skip-permissions, so no permission dialog reaches the human; the
// container must run as a non-root user, which Claude Code requires for that flag.
type ClaudeCodeAdapter struct {
	runtime   Runtime
	container string
	command   []string
}

// NewClaudeCodeAdapter binds print mode to an existing container and copies
// command. An empty command selects claude; extra argv such as `--effort low`
// in a manifest command precede the adapter's own flags. Run owns the process.
func NewClaudeCodeAdapter(runtime Runtime, container string, command []string) *ClaudeCodeAdapter {
	if len(command) == 0 {
		command = []string{"claude"}
	}
	return &ClaudeCodeAdapter{runtime: runtime, container: container, command: append([]string(nil), command...)}
}

// Run sends prompt on stdin and reads events until the result event. A non-empty
// model is passed verbatim to --model; Claude Code resolves aliases such as haiku.
// The result's is_error decides success, because a failed login still reports
// subtype "success". Usage from the result becomes an agent_usage event with
// cost_usd nil: the CLI's total_cost_usd is a list-price estimate, not a
// subscription charge. Assistant text, thinking, tool calls, and tool results
// become events (see adapter_events.go); records with a parent_tool_use_id are
// attributed to that subagent under main. ask is unused.
// A nil context uses context.Background; cancellation stops the container and returns nil.
func (a *ClaudeCodeAdapter) Run(ctx context.Context, prompt, model string, onEvent EventHandler, _ AskHandler) error {
	ctx = adapterContext(ctx)
	argv := append(append([]string(nil), a.command...), "-p", "--output-format", "stream-json", "--verbose",
		"--dangerously-skip-permissions", "--no-session-persistence")
	if model != "" {
		argv = append(argv, "--model", model)
	}
	process, err := a.runtime.Spawn(ctx, a.container, argv, true)
	if err != nil {
		return fmt.Errorf("start Claude Code process: %w", err)
	}
	if process == nil {
		return errors.New("Claude Code process was not created")
	}
	waitDone := adapterWaitProcess(process)
	if process.Stdin() == nil || process.Stdout() == nil {
		adapterFinishProcess(process, waitDone)
		return errors.New("Claude Code process did not provide stdin and stdout")
	}
	stdin, stdout := process.Stdin(), process.Stdout()
	stderr := process.Stderr()
	if stderr == nil {
		stderr = io.NopCloser(strings.NewReader(""))
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stderrCapture := &adapterStderrCapture{}
	stderrDone := make(chan struct{})
	go func() { adapterDrainStderr(stderr, stderrCapture); close(stderrDone) }()
	readRecords := make(chan adapterPiRead, 4)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(readRecords)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), adapterClaudeRecordLimit)
		for scanner.Scan() {
			var record Record
			if err := decodeJSON(scanner.Bytes(), &record); err != nil || record == nil {
				if err == nil {
					err = errors.New("stream-json records must be objects")
				}
				_ = adapterSendPiRead(runCtx, readRecords, adapterPiRead{err: err})
				return
			}
			if !adapterSendPiRead(runCtx, readRecords, adapterPiRead{record: record}) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			_ = adapterSendPiRead(runCtx, readRecords, adapterPiRead{err: err})
			return
		}
		_ = adapterSendPiRead(runCtx, readRecords, adapterPiRead{eof: true})
	}()

	adapterEmit(onEvent, "agent_start", "main", "", nil)
	defer func() {
		cancel()
		if ctx.Err() != nil {
			adapterStopContainer(a.runtime, a.container)
		}
		adapterFinishProcess(process, waitDone)
		_ = stdout.Close()
		_ = stderr.Close()
		select {
		case <-readerDone:
		case <-time.After(time.Second):
		}
		select {
		case <-stderrDone:
		case <-time.After(time.Second):
		}
		adapterEmit(onEvent, "agent_end", "main", "", nil)
	}()

	if _, err := io.WriteString(stdin, prompt); err != nil {
		return fmt.Errorf("send Claude Code prompt: %w", err)
	}
	if err := stdin.Close(); err != nil {
		return fmt.Errorf("close Claude Code prompt input: %w", err)
	}
	for {
		select {
		case <-runCtx.Done():
			return nil
		case output, ok := <-readRecords:
			if !ok || output.eof {
				if runCtx.Err() != nil {
					return nil
				}
				code, _ := adapterExitBeforeSettled(waitDone)
				select {
				case <-stderrDone:
				case <-time.After(time.Second):
				}
				detail, truncated := stderrCapture.value()
				message := fmt.Sprintf("Claude Code stdout closed before the result event (exit code %s).", code)
				if detail != "" {
					message += " Claude Code stderr: " + detail
				}
				if truncated {
					message += " [stderr truncated at 65536 bytes]"
				}
				return errors.New(message)
			}
			if output.err != nil {
				return fmt.Errorf("Invalid Claude Code stream-json output: %w", output.err)
			}
			if done, err := a.handleRecord(output.record, onEvent); done {
				return err
			}
		}
	}
}

// handleRecord maps one stream-json event and reports whether it ended the run.
func (a *ClaudeCodeAdapter) handleRecord(record Record, onEvent EventHandler) (bool, error) {
	switch text(record["type"]) {
	case "assistant", "user":
		// Subagent records carry the parent Task tool's ID; they are attributed
		// to that subagent, nested under main.
		agentID, parentID := "main", ""
		if parent := text(record["parent_tool_use_id"]); parent != "" {
			agentID, parentID = parent, "main"
		}
		for _, item := range array(object(record["message"])["content"]) {
			content := object(item)
			switch text(content["type"]) {
			case "text":
				if text(record["type"]) == "assistant" {
					adapterEmit(onEvent, "message", agentID, parentID, adapterLimitedFields(Record{}, "text", text(content["text"])))
				}
			case "thinking":
				adapterEmit(onEvent, "thinking", agentID, parentID, adapterLimitedFields(Record{}, "text", text(content["thinking"])))
			case "tool_use":
				adapterEmit(onEvent, "tool_call", agentID, parentID, adapterLimitedFields(
					Record{"tool_id": text(content["id"]), "name": text(content["name"])}, "input", adapterCompactJSON(content["input"])))
			case "tool_result":
				status := "ok"
				if content["is_error"] == true {
					status = "error"
				}
				adapterEmit(onEvent, "tool_result", agentID, parentID, adapterLimitedFields(
					Record{"tool_id": text(content["tool_use_id"]), "status": status}, "output", adapterContentText(content["content"])))
			}
		}
	case "result":
		if usage := object(record["usage"]); len(usage) > 0 {
			adapterEmit(onEvent, "agent_usage", "main", "", adapterClaudeCodeUsage(usage))
		}
		if record["is_error"] == true || strings.HasPrefix(text(record["subtype"]), "error") {
			detail := defaultText(record, "result", defaultText(record, "subtype", "unknown error"))
			return true, fmt.Errorf("Claude Code run failed: %s (subtype %s, terminal reason %s)", detail,
				defaultText(record, "subtype", "unknown"), defaultText(record, "terminal_reason", "unknown"))
		}
		return true, nil
	}
	return false, nil
}

// adapterClaudeCodeUsage translates the result event's usage into normalized
// agent-reported token metrics. cost_usd stays nil and no total is invented,
// because Claude Code reports neither a subscription charge nor a token total.
func adapterClaudeCodeUsage(usage Record) Record {
	out := Record{
		"cost_usd":         nil,
		"usage_source":     "agent_reported",
		"gateway_bypassed": true,
	}
	for dst, src := range map[string]any{
		"input_tokens":        usage["input_tokens"],
		"output_tokens":       usage["output_tokens"],
		"cached_read_tokens":  usage["cache_read_input_tokens"],
		"cached_write_tokens": usage["cache_creation_input_tokens"],
		"thought_tokens":      object(usage["output_tokens_details"])["thinking_tokens"],
	} {
		if numeric(src) && number(src) >= 0 {
			out[dst] = number(src)
		}
	}
	return out
}
