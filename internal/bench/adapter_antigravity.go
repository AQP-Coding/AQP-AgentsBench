package bench

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// adapterAgyRecordLimit bounds one Antigravity ACP JSON-RPC record, not the stream.
const adapterAgyRecordLimit = 8 * 1024 * 1024

// errAgyStopped marks cancellation of the run context; Run reports it as a clean stop.
var errAgyStopped = errors.New("Antigravity run stopped")

// AntigravityAdapter drives one prompt through `agy acp`, the Agent Client
// Protocol JSON-RPC server of the Antigravity CLI, over process stdio. Prompt
// acceptance is not completion: the turn ends only with the session/prompt
// response. Message chunk streaming follows the public ACP specification and is
// unverified against a live agy; the other payloads were observed on agy 1.5.20.
type AntigravityAdapter struct {
	runtime   Runtime
	container string
	command   []string
}

// NewAntigravityAdapter binds ACP to an existing container and copies command.
// An empty command selects agy; Run owns the resulting process, not the runtime.
func NewAntigravityAdapter(runtime Runtime, container string, command []string) *AntigravityAdapter {
	if len(command) == 0 {
		command = []string{"agy"}
	}
	return &AntigravityAdapter{runtime: runtime, container: container, command: append([]string(nil), command...)}
}

// Run initializes ACP, selects model through session/set_config_option, and
// sends prompt until the turn ends, a dialog fails, or an error occurs. Model
// is passed verbatim and must be confirmed as the session's current model.
// A nil context uses context.Background; cancellation cleans up and returns nil.
// Events are delivered synchronously; ask must honor its context so pending
// permission dialogs can finish before Run returns. A nil ask fails only when a
// permission request is received. Agent requests other than permissions (file
// system, terminal) are rejected because Run declares no such capability.
func (a *AntigravityAdapter) Run(ctx context.Context, prompt, model string, onEvent EventHandler, ask AskHandler) (runErr error) {
	ctx = adapterContext(ctx)
	argv := append(append([]string(nil), a.command...), "acp")
	process, err := a.runtime.Spawn(ctx, a.container, argv, true)
	if err != nil {
		return fmt.Errorf("start Antigravity ACP process: %w", err)
	}
	if process == nil {
		return errors.New("Antigravity ACP process was not created")
	}
	waitDone := adapterWaitProcess(process)
	if process.Stdin() == nil || process.Stdout() == nil {
		adapterFinishProcess(process, waitDone)
		return errors.New("Antigravity ACP process did not provide stdin and stdout")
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
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), adapterAgyRecordLimit)
		for scanner.Scan() {
			var record Record
			if err := decodeJSON(scanner.Bytes(), &record); err != nil || record == nil {
				if err == nil {
					err = errors.New("ACP records must be objects")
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

	writeMu := &sync.Mutex{}
	send := func(record Record) error { return adapterWriteJSONL(writeMu, stdin, record) }
	dialogs := newAdapterDialogs(runCtx, ask, onEvent)
	nextID := 0
	call := func(method string, params Record) (Record, error) {
		nextID++
		id := nextID
		if err := send(Record{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
			return nil, fmt.Errorf("send Antigravity %s: %w", method, err)
		}
		for {
			if err := dialogs.check(); err != nil {
				return nil, err
			}
			select {
			case <-runCtx.Done():
				return nil, errAgyStopped
			case err := <-dialogs.errors:
				return nil, err
			case output := <-readRecords:
				if output.eof {
					code, _ := adapterExitBeforeSettled(waitDone)
					select {
					case <-stderrDone:
					case <-time.After(time.Second):
					}
					detail, truncated := stderrCapture.value()
					message := fmt.Sprintf("Antigravity ACP stdout closed before the prompt turn finished (exit code %s).", code)
					if detail != "" {
						message += " Antigravity stderr: " + detail
					}
					if truncated {
						message += " [stderr truncated at 65536 bytes]"
					}
					return nil, errors.New(message)
				}
				if output.err != nil {
					return nil, fmt.Errorf("Invalid Antigravity ACP output: %w", output.err)
				}
				record := output.record
				if record["method"] == nil {
					if fmt.Sprint(record["id"]) == fmt.Sprint(id) {
						return record, nil
					}
					continue
				}
				a.handleRequestOrNotification(record, onEvent, dialogs, send)
			}
		}
	}
	rpcFailure := func(what string, response Record) error {
		if failure := object(response["error"]); failure != nil {
			return fmt.Errorf("Antigravity %s: %s", what, defaultText(failure, "message", "unknown error"))
		}
		return nil
	}
	run := func() error {
		response, err := call("initialize", Record{"protocolVersion": 1, "clientCapabilities": Record{
			"fs": Record{"readTextFile": false, "writeTextFile": false}, "terminal": false}})
		if err != nil {
			return err
		}
		if err := rpcFailure("initialize failed", response); err != nil {
			return err
		}
		if response, err = call("session/new", Record{"cwd": "/workspace", "mcpServers": []any{}}); err != nil {
			return err
		}
		if err := rpcFailure("session/new failed", response); err != nil {
			return err
		}
		sessionID := text(object(response["result"])["sessionId"])
		if sessionID == "" {
			return errors.New("Antigravity session/new did not return a sessionId")
		}
		if response, err = call("session/set_config_option", Record{"sessionId": sessionID, "configId": "model", "value": model}); err != nil {
			return err
		}
		if err := rpcFailure("model selection failed", response); err != nil {
			return err
		}
		selected := false
		for _, option := range array(object(response["result"])["configOptions"]) {
			if item := object(option); item["id"] == "model" && item["currentValue"] == model {
				selected = true
			}
		}
		if !selected {
			return fmt.Errorf("Antigravity did not select model %q", model)
		}
		if response, err = call("session/prompt", Record{"sessionId": sessionID, "prompt": []any{Record{"type": "text", "text": prompt}}}); err != nil {
			return err
		}
		if err := rpcFailure("prompt failed", response); err != nil {
			return err
		}
		if reason := text(object(response["result"])["stopReason"]); reason != "end_turn" {
			return fmt.Errorf("Antigravity stopped the turn: %s", defaultText(Record{"reason": reason}, "reason", "unknown"))
		}
		return dialogs.wait()
	}
	if err := run(); err != nil && !errors.Is(err, errAgyStopped) {
		return err
	}
	return nil
}

// handleRequestOrNotification maps one agent-initiated ACP record. Only
// session/update message chunks and permission requests carry benchmark meaning.
func (a *AntigravityAdapter) handleRequestOrNotification(record Record, onEvent EventHandler, dialogs *adapterDialogs, send func(Record) error) {
	method := text(record["method"])
	params := object(record["params"])
	rawID, hasID := record["id"]
	isRequest := hasID && rawID != nil
	switch {
	case !isRequest && method == "session/update":
		update := object(params["update"])
		if text(update["sessionUpdate"]) == "agent_message_chunk" {
			if content := object(update["content"]); content["type"] == "text" {
				adapterEmit(onEvent, "message", "main", "", Record{"text": content["text"]})
			}
		}
	case isRequest && method == "session/request_permission":
		request := cloneRecord(params)
		if request == nil {
			request = Record{}
		}
		request["id"], request["method"] = fmt.Sprint(rawID), method
		question := defaultText(object(params["toolCall"]), "title", "Agent requests permission")
		offered := map[string]bool{}
		for _, option := range array(params["options"]) {
			if id := text(object(option)["optionId"]); id != "" {
				offered[id] = true
			}
		}
		dialogs.submit(request, question, "main", "", func(reply any) error {
			outcome := Record{"outcome": "cancelled"}
			if reply != nil {
				optionID, ok := reply.(string)
				if !ok || !offered[optionID] {
					return fmt.Errorf("Antigravity permission reply %v is not one of the offered options", reply)
				}
				outcome = Record{"outcome": "selected", "optionId": optionID}
			}
			return send(Record{"jsonrpc": "2.0", "id": rawID, "result": Record{"outcome": outcome}})
		})
	case isRequest:
		_ = send(Record{"jsonrpc": "2.0", "id": rawID, "error": Record{"code": -32601, "message": "Method not found: " + method}})
	}
}
