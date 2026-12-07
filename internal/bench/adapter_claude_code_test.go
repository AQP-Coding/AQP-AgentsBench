package bench

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// claudeInit, claudeAssistant, and claudeResult mirror the stream-json event
// shapes observed from claude 2.1.332 in print mode (`-p --output-format
// stream-json --verbose`), trimmed to the fields the adapter reads.
func claudeInit() Record {
	return Record{"type": "system", "subtype": "init", "session_id": "s1", "model": "claude-haiku-5-5",
		"permissionMode": "bypassPermissions", "apiKeySource": "none", "claude_code_version": "2.1.332"}
}

func claudeAssistant(parent any, content ...Record) Record {
	items := make([]any, len(content))
	for i, item := range content {
		items[i] = item
	}
	return Record{"type": "assistant", "parent_tool_use_id": parent, "session_id": "s1",
		"message": Record{"role": "assistant", "model": "claude-haiku-5-5", "content": items}}
}

func claudeResult(isError bool, text string) Record {
	return Record{"type": "result", "subtype": "success", "is_error": isError, "result": text, "num_turns": 2,
		"terminal_reason": "completed", "stop_reason": "end_turn", "total_cost_usd": 0.00314997,
		"usage": Record{"input_tokens": 4, "output_tokens": 149, "cache_read_input_tokens": 37867,
			"cache_creation_input_tokens": 13482, "output_tokens_details": Record{"thinking_tokens": 0}}}
}

// claudeProcess streams records on stdout, then closes it. Records are written
// only after the adapter closes stdin, as print mode reads its whole prompt first.
func claudeProcess(t *testing.T, stderr string, records ...Record) *adapterTestProcess {
	t.Helper()
	process := adapterTestPiProcess(t, stderr, 0, func([]byte, *io.PipeWriter) error { return nil })
	reader, writer := io.Pipe()
	process.stdout = reader
	process.closeOutput = func() { _ = writer.Close() }
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			process.stdin.mu.Lock()
			closed := process.stdin.closed
			process.stdin.mu.Unlock()
			if closed {
				break
			}
			time.Sleep(time.Millisecond)
		}
		for _, record := range records {
			if _, err := writer.Write(adapterTestJSONLine(record)); err != nil {
				return
			}
		}
		_ = writer.Close()
	}()
	return process
}

func runClaude(t *testing.T, ctx context.Context, process *adapterTestProcess, command []string, model string) (*adapterTestRuntime, []Record, error) {
	t.Helper()
	runtime := &adapterTestRuntime{process: process}
	var mu sync.Mutex
	var events []Record
	err := NewClaudeCodeAdapter(runtime, "cid", command).Run(ctx, "Create hello.txt, then reply DONE.", model, func(event Record) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	}, nil)
	mu.Lock()
	defer mu.Unlock()
	return runtime, append([]Record(nil), events...), err
}

func TestClaudeCodeAdapterRunsPrintModeAndReportsUsage(t *testing.T) {
	process := claudeProcess(t, "",
		claudeInit(),
		claudeAssistant(nil, Record{"type": "tool_use", "name": "Write", "input": Record{"file_path": "hello.txt"}}),
		Record{"type": "rate_limit_event", "rate_limit_info": Record{"status": "allowed", "rateLimitType": "five_hour"}},
		Record{"type": "user", "message": Record{"content": []any{Record{"type": "tool_result", "content": "File created"}}}},
		claudeAssistant("toolu_child", Record{"type": "text", "text": "child text"}),
		claudeAssistant(nil, Record{"type": "text", "text": "DONE"}),
		claudeResult(false, "DONE"),
	)
	runtime, events, err := runClaude(t, context.Background(), process, nil, "haiku")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions", "--no-session-persistence", "--model", "haiku"}
	if strings.Join(runtime.argv, " ") != strings.Join(want, " ") || !runtime.stderr {
		t.Fatalf("argv=%q stderr=%v", runtime.argv, runtime.stderr)
	}
	if got := process.stdin.bytes.String(); got != "Create hello.txt, then reply DONE." || !process.stdin.closed {
		t.Fatalf("stdin=%q closed=%v", got, process.stdin.closed)
	}
	var kinds []string
	var usage Record
	for _, event := range events {
		kinds = append(kinds, text(event["type"]))
		if event["type"] == "message" && event["text"] == "child text" && (event["agent_id"] != "toolu_child" || event["parent_id"] != "main") {
			t.Fatalf("subagent text must be attributed to its subagent: %v", event)
		}
		if event["type"] == "agent_usage" {
			usage = event
		}
	}
	if strings.Join(kinds, ",") != "agent_start,tool_call,tool_result,message,message,agent_usage,agent_end" {
		t.Fatalf("events=%v", kinds)
	}
	for key, value := range map[string]float64{"input_tokens": 4, "output_tokens": 149, "cached_read_tokens": 37867, "cached_write_tokens": 13482, "thought_tokens": 0} {
		if !numeric(usage[key]) || number(usage[key]) != value {
			t.Fatalf("%s=%v in %v", key, usage[key], usage)
		}
	}
	if v, ok := usage["cost_usd"]; !ok || v != nil {
		t.Fatalf("subscription usage must keep cost_usd nil, not the list-price estimate: %v", usage)
	}
	if usage["usage_source"] != "agent_reported" || usage["gateway_bypassed"] != true {
		t.Fatal(usage)
	}
	if _, ok := usage["total_tokens"]; ok {
		t.Fatalf("total_tokens is not reported by Claude Code and must not be invented: %v", usage)
	}
}

func TestClaudeCodeAdapterKeepsCommandOverrideAndOmitsEmptyModel(t *testing.T) {
	process := claudeProcess(t, "", claudeResult(false, "ok"))
	runtime, _, err := runClaude(t, context.Background(), process, []string{"/opt/claude/bin/claude", "--effort", "low"}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "/opt/claude/bin/claude --effort low -p --output-format stream-json --verbose --dangerously-skip-permissions --no-session-persistence"
	if got := strings.Join(runtime.argv, " "); got != want {
		t.Fatalf("argv=%q", got)
	}
}

func TestClaudeCodeAdapterFailures(t *testing.T) {
	for _, tt := range []struct {
		name    string
		stderr  string
		records []Record
		want    []string
	}{
		{"not logged in is an error despite subtype success", "", []Record{
			claudeInit(),
			Record{"type": "assistant", "error": "authentication_failed", "message": Record{"content": []any{Record{"type": "text", "text": "Not logged in · Please run /login"}}}},
			{"type": "result", "subtype": "success", "is_error": true, "result": "Not logged in · Please run /login", "terminal_reason": "api_error", "total_cost_usd": 0},
		}, []string{"Claude Code run failed", "Not logged in · Please run /login", "api_error"}},
		{"stdout closes before a result", "fatal: boom", []Record{claudeInit()}, []string{"stdout closed before the result event", "fatal: boom"}},
		{"error result subtype", "", []Record{
			{"type": "result", "subtype": "error_max_turns", "is_error": true, "terminal_reason": "max_turns"},
		}, []string{"Claude Code run failed", "error_max_turns"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, events, err := runClaude(t, context.Background(), claudeProcess(t, tt.stderr, tt.records...), nil, "haiku")
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, fragment := range tt.want {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("error %q lacks %q", err, fragment)
				}
			}
			if len(events) == 0 || events[len(events)-1]["type"] != "agent_end" {
				t.Fatalf("agent_end must always close the run: %v", events)
			}
		})
	}
}

func TestClaudeCodeAdapterRejectsInvalidStreamJSON(t *testing.T) {
	process := adapterTestPiProcess(t, "", 0, func([]byte, *io.PipeWriter) error { return nil })
	reader, writer := io.Pipe()
	process.stdout, process.closeOutput = reader, func() { _ = writer.Close() }
	go func() { _, _ = writer.Write([]byte("not json\n")); _ = writer.Close() }()
	_, _, err := runClaude(t, context.Background(), process, nil, "haiku")
	if err == nil || !strings.Contains(err.Error(), "Invalid Claude Code stream-json output") {
		t.Fatalf("err=%v", err)
	}
}

func TestClaudeCodeAdapterCancellationStopsContainerAndReturnsNil(t *testing.T) {
	process := adapterTestPiProcess(t, "", 0, func([]byte, *io.PipeWriter) error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	runtime, events, err := runClaude(t, ctx, process, nil, "haiku")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.stops == 0 {
		t.Fatal("cancellation must stop the container")
	}
	if events[len(events)-1]["type"] != "agent_end" {
		t.Fatal(events)
	}
}

func TestDefaultAdapterFactorySelectsClaudeCode(t *testing.T) {
	if _, ok := defaultAdapterFactory(&adapterTestRuntime{}, "cid", nil, "claude-code").(*ClaudeCodeAdapter); !ok {
		t.Fatal("claude-code kind must select the Claude Code adapter")
	}
}

func TestClaudeCodeAdapterRecordsThinkingToolCallsAndResults(t *testing.T) {
	long := strings.Repeat("x", adapterEventTextLimit+500)
	process := claudeProcess(t, "",
		claudeInit(),
		claudeAssistant(nil,
			Record{"type": "thinking", "thinking": "Need to write the file first."},
			Record{"type": "tool_use", "id": "toolu_1", "name": "Write", "input": Record{"file_path": "hello.txt", "content": "hi"}}),
		Record{"type": "user", "parent_tool_use_id": nil, "message": Record{"content": []any{
			Record{"type": "tool_result", "tool_use_id": "toolu_1", "content": "File created"}}}},
		claudeAssistant(nil, Record{"type": "tool_use", "id": "toolu_2", "name": "Bash", "input": Record{"command": "cat missing"}}),
		Record{"type": "user", "message": Record{"content": []any{
			Record{"type": "tool_result", "tool_use_id": "toolu_2", "is_error": true, "content": []any{Record{"type": "text", "text": long}}}}}},
		claudeAssistant(nil, Record{"type": "text", "text": "DONE"}),
		claudeResult(false, "DONE"),
	)
	_, events, err := runClaude(t, context.Background(), process, nil, "haiku")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	byKind := map[string][]Record{}
	for _, event := range events {
		kind := text(event["type"])
		kinds = append(kinds, kind)
		byKind[kind] = append(byKind[kind], event)
	}
	if got := strings.Join(kinds, ","); got != "agent_start,thinking,tool_call,tool_result,tool_call,tool_result,message,agent_usage,agent_end" {
		t.Fatalf("events=%s", got)
	}
	if byKind["thinking"][0]["text"] != "Need to write the file first." {
		t.Fatal(byKind["thinking"][0])
	}
	call := byKind["tool_call"][0]
	if call["tool_id"] != "toolu_1" || call["name"] != "Write" || !strings.Contains(text(call["input"]), `"file_path":"hello.txt"`) {
		t.Fatalf("tool call: %v", call)
	}
	ok, failed := byKind["tool_result"][0], byKind["tool_result"][1]
	if ok["tool_id"] != "toolu_1" || ok["status"] != "ok" || ok["output"] != "File created" {
		t.Fatalf("tool result: %v", ok)
	}
	if failed["status"] != "error" || failed["truncated"] != true || len(text(failed["output"])) != adapterEventTextLimit {
		t.Fatalf("failed result must be marked and truncated: status=%v truncated=%v len=%d", failed["status"], failed["truncated"], len(text(failed["output"])))
	}
	for _, event := range events {
		if event["agent_id"] != "main" {
			t.Fatalf("top-level events belong to main: %v", event)
		}
	}
}
