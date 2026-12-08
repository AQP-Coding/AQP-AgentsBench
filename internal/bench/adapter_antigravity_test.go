package bench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// agyWrite sends replies from a goroutine so a multi-line reply cannot block
// the adapter's own stdin write behind the bounded record channel.
func agyWrite(out *io.PipeWriter, records ...Record) {
	go func() {
		for _, record := range records {
			if _, err := out.Write(adapterTestJSONLine(record)); err != nil {
				return
			}
		}
	}()
}

func agyResult(request Record, result any) Record {
	return Record{"jsonrpc": "2.0", "id": request["id"], "result": result}
}

func agyModelOptions(current string) []any {
	return []any{Record{"id": "model", "type": "select", "currentValue": current}}
}

// agyDefault answers the setup calls as observed from agy 1.5.20. It reports
// false for methods the caller must script (session/prompt and replies).
func agyDefault(request Record, out *io.PipeWriter) bool {
	switch request["method"] {
	case "initialize":
		agyWrite(out, agyResult(request, Record{"protocolVersion": 1, "agentInfo": Record{"name": "Antigravity ACP Server", "version": "1.5.20"}}))
	case "session/new":
		agyWrite(out, agyResult(request, Record{"sessionId": "s1", "configOptions": agyModelOptions("gemini-4-neon")}))
	case "session/set_config_option":
		value := text(object(request["params"])["value"])
		agyWrite(out, agyResult(request, Record{"configOptions": agyModelOptions(value)}))
	case "logout":
		agyWrite(out, agyResult(request, Record{}))
	default:
		return false
	}
	return true
}

func agyProcess(t *testing.T, stderr string, exitCode int, handler func(Record, *io.PipeWriter) error) *adapterTestProcess {
	t.Helper()
	return adapterTestPiProcess(t, stderr, exitCode, func(line []byte, out *io.PipeWriter) error {
		var request Record
		if err := json.Unmarshal(bytes.TrimSpace(line), &request); err != nil {
			return err
		}
		if request["method"] != nil && agyDefault(request, out) {
			return nil
		}
		return handler(request, out)
	})
}

func agyWrites(process *adapterTestProcess) []Record {
	var out []Record
	for scanner := bufio.NewScanner(strings.NewReader(process.stdin.String())); scanner.Scan(); {
		var record Record
		if err := json.Unmarshal(scanner.Bytes(), &record); err == nil {
			out = append(out, record)
		}
	}
	return out
}

func agyPermission(id any) Record {
	return Record{"jsonrpc": "2.0", "id": id, "method": "session/request_permission", "params": Record{
		"sessionId": "s1",
		"toolCall":  Record{"toolCallId": "call_1", "name": "run_command", "title": "echo hi", "status": "pending", "kind": "execute"},
		"options": []any{
			Record{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
			Record{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
		},
	}}
}

func agyUpdate(update Record) Record {
	return Record{"jsonrpc": "2.0", "method": "session/update", "params": Record{"sessionId": "s1", "update": update}}
}

func agyEndTurn(prompt Record) Record {
	return agyResult(prompt, Record{"stopReason": "end_turn", "usage": Record{"inputTokens": 10, "outputTokens": 2, "totalTokens": 12}})
}

func runAgy(t *testing.T, process *adapterTestProcess, ask AskHandler) (*adapterTestRuntime, []Record, error) {
	t.Helper()
	runtime := &adapterTestRuntime{process: process}
	var mu sync.Mutex
	var events []Record
	err := NewAntigravityAdapter(runtime, "cid", nil).Run(context.Background(), "do it", "gemini-3.8-flash", func(event Record) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	}, ask)
	mu.Lock()
	defer mu.Unlock()
	return runtime, append([]Record(nil), events...), err
}

func TestAntigravityAdapterDrivesACPTurnWithPermissionReply(t *testing.T) {
	process := agyProcess(t, "", 0, func(request Record, out *io.PipeWriter) error {
		switch {
		case request["method"] == "session/prompt":
			agyWrite(out,
				agyUpdate(Record{"sessionUpdate": "config_option_update"}),
				agyUpdate(Record{"sessionUpdate": "agent_message_chunk", "content": Record{"type": "text", "text": "line\u2028text"}}),
				agyUpdate(Record{"sessionUpdate": "usage_update", "used": 1, "size": 2}),
				agyPermission(1))
		case request["method"] == nil && request["id"] == float64(1):
			agyWrite(out, agyEndTurn(Record{"id": 4}))
		}
		return nil
	})
	var question string
	var metadata Record
	runtime, events, err := runAgy(t, process, func(_ context.Context, q string, m Record) (any, error) {
		question, metadata = q, m
		return "deny", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !runtime.stderr || strings.Join(runtime.argv, " ") != "agy acp --disable-telemetry --dangerously-skip-permissions" {
		t.Fatalf("argv=%q stderr=%t", runtime.argv, runtime.stderr)
	}
	var names []string
	foundMessage := false
	var usageEvent Record
	for _, event := range events {
		names = append(names, text(event["type"]))
		if event["type"] == "message" && event["text"] == "line\u2028text" {
			foundMessage = true
		}
		if event["type"] == "agent_usage" {
			usageEvent = event
		}
	}
	joined := strings.Join(names, ",")
	if names[0] != "agent_start" || names[len(names)-1] != "agent_end" || !strings.Contains(joined, "agent_wait") || !strings.Contains(joined, "agent_resume") || !foundMessage {
		t.Fatalf("unexpected lifecycle %v message=%t", names, foundMessage)
	}
	if usageEvent == nil || number(usageEvent["input_tokens"]) != 10 || number(usageEvent["output_tokens"]) != 2 || number(usageEvent["total_tokens"]) != 12 || usageEvent["cost_usd"] != nil || usageEvent["usage_source"] != "agent_reported" || usageEvent["gateway_bypassed"] != true {
		t.Fatalf("unexpected usage event: %#v", usageEvent)
	}
	if question != "echo hi" || text(metadata["id"]) != "1" || len(array(metadata["options"])) != 2 {
		t.Fatalf("question=%q metadata=%#v", question, metadata)
	}
	writes := agyWrites(process)
	methods := []string{}
	for _, record := range writes {
		methods = append(methods, text(record["method"]))
	}
	// The adapter no longer logs out: logout deletes the token file the runner's
	// cleanup must revoke first.
	if strings.Join(methods, ",") != "initialize,session/new,session/set_config_option,session/prompt," {
		t.Fatalf("unexpected call order %v", methods)
	}
	initialize := object(writes[0]["params"])
	capabilities := object(initialize["clientCapabilities"])
	if initialize["protocolVersion"] != float64(1) || object(capabilities["fs"])["readTextFile"] != false || capabilities["terminal"] != false {
		t.Fatalf("initialize=%#v", initialize)
	}
	if params := object(writes[1]["params"]); params["cwd"] != "/workspace" || len(array(params["mcpServers"])) != 0 {
		t.Fatalf("session/new=%#v", params)
	}
	if params := object(writes[2]["params"]); params["sessionId"] != "s1" || params["configId"] != "model" || params["value"] != "gemini-3.8-flash" {
		t.Fatalf("set_config_option=%#v", params)
	}
	prompt := object(writes[3]["params"])
	content := object(array(prompt["prompt"])[0])
	if prompt["sessionId"] != "s1" || content["type"] != "text" || content["text"] != "do it" {
		t.Fatalf("session/prompt=%#v", prompt)
	}
	reply := writes[4]
	outcome := object(object(reply["result"])["outcome"])
	if reply["id"] != float64(1) || outcome["outcome"] != "selected" || outcome["optionId"] != "deny" {
		t.Fatalf("permission reply=%#v", reply)
	}
}

func TestAntigravityAdapterPermissionCancelAndInvalidReply(t *testing.T) {
	script := func(request Record, out *io.PipeWriter) error {
		switch {
		case request["method"] == "session/prompt":
			agyWrite(out, agyPermission(7))
		case request["method"] == nil && request["id"] == float64(7):
			agyWrite(out, agyEndTurn(Record{"id": 4}))
		}
		return nil
	}
	t.Run("nil reply cancels the request", func(t *testing.T) {
		process := agyProcess(t, "", 0, script)
		_, _, err := runAgy(t, process, func(context.Context, string, Record) (any, error) { return nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		writes := agyWrites(process)
		var permReply Record
		for _, w := range writes {
			if w["method"] == nil && w["id"] == float64(7) {
				permReply = w
			}
		}
		if outcome := object(object(permReply["result"])["outcome"]); outcome["outcome"] != "cancelled" {
			t.Fatalf("outcome=%#v", outcome)
		}
	})
	t.Run("reply outside the offered options fails", func(t *testing.T) {
		process := agyProcess(t, "", 0, script)
		_, _, err := runAgy(t, process, func(context.Context, string, Record) (any, error) { return "maybe", nil })
		if err == nil || !strings.Contains(err.Error(), "Human reply could not be delivered") || !strings.Contains(err.Error(), "not one of the offered options") {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestAntigravityAdapterFailures(t *testing.T) {
	prompt := func(response func(Record) Record) func(Record, *io.PipeWriter) error {
		return func(request Record, out *io.PipeWriter) error {
			if request["method"] == "session/prompt" {
				agyWrite(out, response(request))
			}
			return nil
		}
	}
	rpcError := func(request Record, message string) Record {
		return Record{"jsonrpc": "2.0", "id": request["id"], "error": Record{"code": -32000, "message": message}}
	}
	for _, tt := range []struct {
		name    string
		process func(*testing.T) *adapterTestProcess
		want    string
	}{
		{"prompt error", func(t *testing.T) *adapterTestProcess {
			return agyProcess(t, "", 0, prompt(func(r Record) Record { return rpcError(r, "boom") }))
		}, "Antigravity prompt failed: boom"},
		{"non end_turn stop reason", func(t *testing.T) *adapterTestProcess {
			return agyProcess(t, "", 0, prompt(func(r Record) Record { return agyResult(r, Record{"stopReason": "refusal"}) }))
		}, "Antigravity stopped the turn: refusal"},
		{"model selection error", func(t *testing.T) *adapterTestProcess {
			return adapterTestPiProcess(t, "", 0, func(line []byte, out *io.PipeWriter) error {
				var request Record
				_ = json.Unmarshal(bytes.TrimSpace(line), &request)
				if request["method"] == "session/set_config_option" {
					agyWrite(out, rpcError(request, "unknown model"))
				} else {
					agyDefault(request, out)
				}
				return nil
			})
		}, "Antigravity model selection failed: unknown model"},
		{"model not confirmed", func(t *testing.T) *adapterTestProcess {
			return adapterTestPiProcess(t, "", 0, func(line []byte, out *io.PipeWriter) error {
				var request Record
				_ = json.Unmarshal(bytes.TrimSpace(line), &request)
				if request["method"] == "session/set_config_option" {
					agyWrite(out, agyResult(request, Record{"configOptions": agyModelOptions("gemini-4-neon")}))
				} else {
					agyDefault(request, out)
				}
				return nil
			})
		}, `Antigravity did not select model "gemini-3.8-flash"`},
		{"session without id", func(t *testing.T) *adapterTestProcess {
			return adapterTestPiProcess(t, "", 0, func(line []byte, out *io.PipeWriter) error {
				var request Record
				_ = json.Unmarshal(bytes.TrimSpace(line), &request)
				if request["method"] == "session/new" {
					agyWrite(out, agyResult(request, Record{}))
				} else {
					agyDefault(request, out)
				}
				return nil
			})
		}, "Antigravity session/new did not return a sessionId"},
		{"malformed output", func(t *testing.T) *adapterTestProcess {
			return adapterTestPiProcess(t, "", 0, func(line []byte, out *io.PipeWriter) error {
				go func() { _, _ = out.Write([]byte("[]\n")) }()
				return nil
			})
		}, "Invalid Antigravity ACP output"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := runAgy(t, tt.process(t), nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err=%v want %q", err, tt.want)
			}
		})
	}
	t.Run("EOF reports exit code and bounded stderr", func(t *testing.T) {
		process := &adapterTestProcess{stdin: &adapterTestWriter{}, stdout: io.NopCloser(strings.NewReader("")), stderr: io.NopCloser(strings.NewReader(strings.Repeat("x", 70*1024))), waitCode: 17}
		_, _, err := runAgy(t, process, nil)
		if err == nil || !strings.Contains(err.Error(), "exit code 17") || !strings.Contains(err.Error(), "stderr truncated at 65536 bytes") || len(err.Error()) > 66*1024 {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestAntigravityAdapterRejectsUnsupportedAgentRequests(t *testing.T) {
	process := agyProcess(t, "", 0, func(request Record, out *io.PipeWriter) error {
		switch {
		case request["method"] == "session/prompt":
			agyWrite(out, Record{"jsonrpc": "2.0", "id": 9, "method": "fs/read_text_file", "params": Record{"path": "/etc/hostname"}})
		case request["method"] == nil && request["id"] == float64(9):
			agyWrite(out, agyEndTurn(Record{"id": 4}))
		}
		return nil
	})
	if _, _, err := runAgy(t, process, nil); err != nil {
		t.Fatal(err)
	}
	writes := agyWrites(process)
	var rejected Record
	for _, w := range writes {
		if w["method"] == nil && w["id"] == float64(9) {
			rejected = w
		}
	}
	if code := object(rejected["error"])["code"]; rejected["id"] != float64(9) || code != float64(-32601) {
		t.Fatalf("unsupported request reply=%#v", rejected)
	}
}

func TestAntigravityAdapterCancellationDoesNotWaitForHumanCallback(t *testing.T) {
	entered := make(chan struct{})
	process := agyProcess(t, "", 17, func(request Record, out *io.PipeWriter) error {
		if request["method"] == "session/prompt" {
			agyWrite(out, agyPermission(1))
		}
		return nil
	})
	runtime := &adapterTestRuntime{process: process}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- NewAntigravityAdapter(runtime, "cid", nil).Run(ctx, "p", "gemini-3.8-flash", func(Record) {}, func(ctx context.Context, _ string, _ Record) (any, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("human callback was not invoked")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancellation should end cleanly, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run blocked behind the human callback")
	}
	runtime.mu.Lock()
	stops := runtime.stops
	runtime.mu.Unlock()
	if stops != 1 || process.killed || !process.terminated {
		t.Fatalf("stops=%d killed=%t terminated=%t", stops, process.killed, process.terminated)
	}
}

func TestDefaultAdapterFactoryKinds(t *testing.T) {
	runtime := &adapterTestRuntime{}
	if _, ok := defaultAdapterFactory(runtime, "cid", nil, "pi").(*PiAdapter); !ok {
		t.Fatal("pi kind must keep the Pi adapter")
	}
	if _, ok := defaultAdapterFactory(runtime, "cid", nil, "opencode").(*OpenCodeAdapter); !ok {
		t.Fatal("opencode kind must keep the OpenCode adapter")
	}
	if _, ok := defaultAdapterFactory(runtime, "cid", nil, "antigravity").(*AntigravityAdapter); !ok {
		t.Fatal("antigravity kind must select the Antigravity adapter")
	}
	if adapter := defaultAdapterFactory(runtime, "cid", nil, "claude"); adapter != nil {
		t.Fatalf("unknown kind must stay unsupported, got %T", adapter)
	}
}

func TestAntigravityAdapterSelectsSuffixedAgyModelsIDAndListsAvailableOnError(t *testing.T) {
	sessionNewResult := Record{
		"sessionId": "s1",
		"models": Record{
			"availableModels": []any{
				Record{"modelId": "gemini-4-carbon-low", "name": "Gemini 4 Carbon (Low)"},
				Record{"modelId": "gemini-4-carbon-high", "name": "Gemini 4 Carbon (High)"},
				Record{"modelId": "gpt-oss-120b-medium", "name": "GPT-OSS 120B (Medium)"},
			},
		},
		"configOptions": []any{
			Record{
				"id": "model", "type": "select", "currentValue": "gemini-4-carbon",
				"options": []any{
					Record{"value": "gemini-4-carbon", "name": "Gemini 4 Carbon"},
					Record{"value": "gpt-oss-120b-medium", "name": "GPT-OSS 120B (Medium)"},
				},
			},
			Record{
				"id": "thought_level", "type": "select", "currentValue": "high",
				"options": []any{
					Record{"value": "low", "name": "Low"},
					Record{"value": "high", "name": "High"},
				},
			},
		},
	}

	t.Run("suffixed model ID sets both model and thought_level", func(t *testing.T) {
		currentModel, currentThought := "gemini-4-carbon", "high"
		process := adapterTestPiProcess(t, "", 0, func(line []byte, out *io.PipeWriter) error {
			var request Record
			_ = json.Unmarshal(bytes.TrimSpace(line), &request)
			switch request["method"] {
			case "initialize":
				agyWrite(out, agyResult(request, Record{"protocolVersion": 1}))
			case "session/new":
				agyWrite(out, agyResult(request, sessionNewResult))
			case "session/set_config_option":
				params := object(request["params"])
				if params["configId"] == "model" {
					currentModel = text(params["value"])
				}
				if params["configId"] == "thought_level" {
					currentThought = text(params["value"])
				}
				agyWrite(out, agyResult(request, Record{"configOptions": []any{
					Record{"id": "model", "type": "select", "currentValue": currentModel},
					Record{"id": "thought_level", "type": "select", "currentValue": currentThought},
				}}))
			case "session/prompt":
				agyWrite(out, agyEndTurn(request))
			case "logout":
				agyWrite(out, agyResult(request, Record{}))
			}
			return nil
		})
		runtime := &adapterTestRuntime{process: process}
		if err := NewAntigravityAdapter(runtime, "cid", nil).Run(context.Background(), "hi", "gemini-4-carbon-low", func(Record) {}, nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		writes := agyWrites(process)
		var setCalls []string
		for _, w := range writes {
			if w["method"] == "session/set_config_option" {
				p := object(w["params"])
				setCalls = append(setCalls, text(p["configId"])+"="+text(p["value"]))
			}
		}
		if strings.Join(setCalls, ",") != "model=gemini-4-carbon,thought_level=low" {
			t.Fatalf("setCalls=%v want [model=gemini-4-carbon thought_level=low]", setCalls)
		}
	})

	t.Run("model error lists available models from session/new", func(t *testing.T) {
		process := adapterTestPiProcess(t, "", 0, func(line []byte, out *io.PipeWriter) error {
			var request Record
			_ = json.Unmarshal(bytes.TrimSpace(line), &request)
			switch request["method"] {
			case "initialize":
				agyWrite(out, agyResult(request, Record{"protocolVersion": 1}))
			case "session/new":
				agyWrite(out, agyResult(request, sessionNewResult))
			case "session/set_config_option":
				agyWrite(out, Record{"jsonrpc": "2.0", "id": request["id"], "error": Record{"code": -32000, "message": "Unknown model ID: gemini-3.8-flash"}})
			case "logout":
				agyWrite(out, agyResult(request, Record{}))
			}
			return nil
		})
		runtime := &adapterTestRuntime{process: process}
		err := NewAntigravityAdapter(runtime, "cid", nil).Run(context.Background(), "hi", "gemini-3.8-flash", func(Record) {}, nil)
		if err == nil || !strings.Contains(err.Error(), "Unknown model ID: gemini-3.8-flash") || !strings.Contains(err.Error(), "gemini-4-carbon-low") || !strings.Contains(err.Error(), "gpt-oss-120b-medium") {
			t.Fatalf("expected available models in error, got %v", err)
		}
	})
}

func TestAntigravityAdapterRecordsActivityFromSessionUpdates(t *testing.T) {
	process := agyProcess(t, "", 0, func(request Record, out *io.PipeWriter) error {
		if request["method"] == "session/prompt" {
			agyWrite(out,
				agyUpdate(Record{"sessionUpdate": "agent_thought_chunk", "content": Record{"type": "text", "text": "Read the CSV."}}),
				agyUpdate(Record{"sessionUpdate": "tool_call", "toolCallId": "call_1", "name": "view_file", "title": "Read data/numbers.csv",
					"kind": "read", "status": "pending", "rawInput": Record{"path": "data/numbers.csv"}}),
				agyUpdate(Record{"sessionUpdate": "tool_call_update", "toolCallId": "call_1", "status": "in_progress"}),
				agyUpdate(Record{"sessionUpdate": "tool_call_update", "toolCallId": "call_1", "status": "completed", "rawOutput": "1\n2\n3"}),
				agyUpdate(Record{"sessionUpdate": "tool_call", "toolCallId": "call_2", "title": "Run python", "kind": "execute", "status": "pending",
					"rawInput": Record{"command": "python sum.py"}}),
				agyUpdate(Record{"sessionUpdate": "tool_call_update", "toolCallId": "call_2", "status": "failed",
					"content": []any{Record{"type": "content", "content": Record{"type": "text", "text": "No such file"}}}}),
				agyUpdate(Record{"sessionUpdate": "agent_message_chunk", "content": Record{"type": "text", "text": "The sum "}}),
				agyUpdate(Record{"sessionUpdate": "agent_message_chunk", "content": Record{"type": "text", "text": "is 6."}}),
				agyEndTurn(request))
			return nil
		}
		return nil
	})
	_, events, err := runAgy(t, process, nil)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	byKind := map[string][]Record{}
	for _, event := range events {
		kind := text(event["type"])
		if kind == "agent_start" || kind == "agent_end" || kind == "agent_usage" {
			continue
		}
		kinds = append(kinds, kind)
		byKind[kind] = append(byKind[kind], event)
	}
	if got := strings.Join(kinds, ","); got != "thinking,tool_call,tool_result,tool_call,tool_result,message,message" {
		t.Fatalf("events=%s", got)
	}
	if thought := byKind["thinking"][0]; thought["text"] != "Read the CSV." || thought["partial"] != true {
		t.Fatalf("thought chunk: %v", thought)
	}
	if call := byKind["tool_call"][0]; call["tool_id"] != "call_1" || call["name"] != "view_file" || call["input"] != `{"path":"data/numbers.csv"}` {
		t.Fatalf("tool call: %v", call)
	}
	if call := byKind["tool_call"][1]; call["name"] != "Run python" {
		t.Fatalf("a tool call without a name uses its title: %v", call)
	}
	if result := byKind["tool_result"][0]; result["tool_id"] != "call_1" || result["status"] != "ok" || result["output"] != "1\n2\n3" {
		t.Fatalf("tool result: %v", result)
	}
	if result := byKind["tool_result"][1]; result["status"] != "error" || result["output"] != "No such file" {
		t.Fatalf("failed tool result: %v", result)
	}
	if chunk := byKind["message"][0]; chunk["text"] != "The sum " || chunk["partial"] != true || chunk["agent_id"] != "main" {
		t.Fatalf("message chunk: %v", chunk)
	}
}
