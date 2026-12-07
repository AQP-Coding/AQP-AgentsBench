package bench

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

const tuiNeedsTerminal = "Error: aqp-bench tui needs an interactive terminal; use aqp-bench list or aqp-bench show instead\n"

func TestCLITUIWithoutTerminalExitsWithoutOpeningStore(t *testing.T) {
	artifacts := filepath.Join(t.TempDir(), "artifacts")
	code, stdout, stderr := invokeCLI(t, context.Background(), "--artifacts", artifacts, "tui")
	if code != 2 || stdout != "" || stderr != tuiNeedsTerminal {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, err := os.Stat(artifacts); !os.IsNotExist(err) {
		t.Fatalf("tui without a terminal opened the store: %v", err)
	}
}

func TestCLITUIHelpAndOptions(t *testing.T) {
	code, stdout, _ := invokeCLI(t, context.Background(), "tui", "--help")
	if code != 0 || !strings.Contains(stdout, "usage: aqp-bench tui [-h]") || strings.Contains(stdout, "--json") {
		t.Fatalf("tui help: code=%d %q", code, stdout)
	}
	code, stdout, _ = invokeCLI(t, context.Background(), "--help")
	if code != 0 || !strings.Contains(stdout, "tui") || !strings.Contains(stdout, "{validate,run,demo,list,show,stop,questions,answer,rerun,dashboard,tui}") {
		t.Fatalf("root help misses tui: %q", stdout)
	}
	code, _, stderr := invokeCLI(t, context.Background(), "tui", "--json")
	if code != 2 || !strings.Contains(stderr, "unrecognized arguments: --json") {
		t.Fatalf("tui must reject --json: code=%d %q", code, stderr)
	}
}

func TestTUIRenderAdapters(t *testing.T) {
	withLocalTime(t, nil)
	runs := []Record{sampleRunRecord(), sampleRunRecord()}
	runs[1]["id"] = "11111111222222223333333344444444"
	lines := TUIRunTable(runs, 60, false)
	if len(lines) != len(runs)+4 {
		t.Fatalf("table lines = %d, want %d:\n%s", len(lines), len(runs)+4, strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		if w := ansi.StringWidth(line); w > 60 || strings.Contains(line, "\x1b") {
			t.Fatalf("plain table line too wide or colored (%d): %q", w, line)
		}
	}
	report := TUIRenderRun(runs[0], 70, false)
	if !strings.Contains(report, "csv-report") || strings.Contains(report, "\x1b") {
		t.Fatalf("plain report:\n%s", report)
	}
	colored := TUIRenderRun(runs[0], 70, true)
	if !strings.Contains(colored, "\x1b[") {
		t.Fatal("color report should carry styles for the terminal to downsample")
	}
	hostile := sampleRunRecord()
	hostile["task"] = "evil\x1b]0;pwned\x07task"
	if out := TUIRenderRun(hostile, 70, true); strings.Contains(out, "pwned\x07") || strings.Contains(out, "\x1b]0;") {
		t.Fatalf("untrusted text not cleaned: %q", out)
	}
}

func TestTUIConfigWiresStoreEventsAndAgentHeader(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Save(Record{"id": "run1", "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Event("run1", Record{"type": "message", "agent_id": "main", "text": "hi"}); err != nil {
		t.Fatal(err)
	}
	cfg := tuiConfig(store, "/tmp/artifacts")
	if cfg.Source == nil || cfg.Events == nil || cfg.AgentHeader == nil || cfg.RunTable == nil || cfg.RenderRun == nil {
		t.Fatalf("config not fully wired: %#v", cfg)
	}
	events, last, err := cfg.Events.EventsAfter("run1", 0, 10)
	if err != nil || len(events) != 1 || events[0]["text"] != "hi" || last == 0 {
		t.Fatalf("events source is not the store: %#v last=%d err=%v", events, last, err)
	}
}

func TestTUIAgentHeader(t *testing.T) {
	run := sampleRunRecord()
	lines := TUIAgentHeader(run, time.Unix(1796663700, 0), 120, false)
	if len(lines) != 3 {
		t.Fatalf("header lines = %d", len(lines))
	}
	for i, want := range []string{"antigravity · gemini-4-hydrogen-low", "csv-report · trial 1 · ✓ Completed", "agent time 12.0s · tokens in 14,368 / out 233"} {
		if lines[i] != want {
			t.Fatalf("line %d = %q, want %q", i, lines[i], want)
		}
	}
	running := sampleRunRecord()
	running["status"] = "running"
	running["started_at"] = 1796663600.0
	running["timing"] = Record{}
	running["metrics"] = nil
	lines = TUIAgentHeader(running, time.Unix(1796663665, 0), 120, false)
	if !strings.Contains(lines[2], "elapsed 1m 05s") || !strings.Contains(lines[2], "tokens in — / out —") {
		t.Fatalf("running header: %q", lines[2])
	}
	if narrow := TUIAgentHeader(run, time.Now(), 20, false); ansi.StringWidth(narrow[0]) > 20 || ansi.StringWidth(narrow[2]) > 20 {
		t.Fatalf("narrow header too wide: %q", narrow)
	}
	if colored := TUIAgentHeader(run, time.Now(), 120, true); !strings.Contains(strings.Join(colored, ""), "\x1b[") {
		t.Fatal("color header should carry styles")
	}
}

// TestCLIAnswerOutputIsUnchangedBySharedAnswerPath pins stdout, stderr and the
// exit code of `aqp-bench answer` in text and --json modes, so sharing its core
// with the TUI cannot change what the command prints.
func TestCLIAnswerOutputIsUnchangedBySharedAnswerPath(t *testing.T) {
	store, artifacts := cliStore(t)
	for _, run := range []Record{{"id": "running", "status": "running"}, {"id": "completed", "status": "completed"}} {
		if err := store.Save(run); err != nil {
			t.Fatal(err)
		}
	}
	confirm := Record{"method": "confirm"}
	first, _ := store.Question("running", "Proceed?", confirm)
	second, _ := store.Question("running", "Proceed again?", confirm)
	late, _ := store.Question("completed", "Late?", confirm)
	cases := []struct {
		name        string
		args        []string
		code        int
		stdout, err string
	}{
		{"invalid", []string{"running", first, "perhaps"}, 2, "", "Error: Confirmation requires yes/no or true/false\n"},
		{"unknown", []string{"running", "nope", "yes"}, 2, "", "Error: Unknown or already answered request\n"},
		{"not running", []string{"completed", late, "yes"}, 2, "", "Error: Run is no longer waiting for agent replies\n"},
		{"missing run", []string{"ghost", first, "yes"}, 2, "", "Error: 'ghost'\n"},
		{"json ok", []string{"running", first, "yes", "--json"}, 0, "{\"answered\":\"" + first + "\"}\n", ""},
		{"twice", []string{"running", first, "yes"}, 2, "", "Error: Unknown or already answered request\n"},
		{"text ok", []string{"running", second, "null"}, 0, "✓ Answer recorded for request " + second + ".\n", ""},
	}
	for _, c := range cases {
		code, stdout, stderr := invokeCLI(t, context.Background(), append([]string{"--artifacts", artifacts, "answer"}, c.args...)...)
		if code != c.code || stdout != c.stdout || stderr != c.err {
			t.Fatalf("%s: code=%d stdout=%q stderr=%q, want %d %q %q", c.name, code, stdout, stderr, c.code, c.stdout, c.err)
		}
	}
}

func TestTUIConfigAnswerAndStopReuseTheCLIPaths(t *testing.T) {
	store, _ := cliStore(t)
	for _, run := range []Record{{"id": "running", "status": "running"}, {"id": "completed", "status": "completed"}} {
		if err := store.Save(run); err != nil {
			t.Fatal(err)
		}
	}
	id, _ := store.Question("running", "Proceed?", Record{"method": "confirm"})
	cfg := tuiConfig(store, "/tmp/artifacts")
	if cfg.Answer == nil || cfg.Stop == nil || cfg.Questions == nil {
		t.Fatalf("answer, stop and questions are not wired: %#v", cfg)
	}
	pending, err := cfg.Questions()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending questions = %v err=%v", pending, err)
	}
	if err := cfg.Answer("running", id, "perhaps"); err == nil || err.Error() != "Confirmation requires yes/no or true/false" {
		t.Fatalf("invalid reply error = %v", err)
	}
	if err := cfg.Answer("running", id, "no"); err != nil {
		t.Fatal(err)
	}
	if reply, _, _ := store.Response("running", id); reply != "no" {
		t.Fatalf("reply = %#v", reply)
	}
	if err := cfg.Answer("running", id, "no"); err == nil || err.Error() != "Unknown or already answered request" {
		t.Fatalf("second answer error = %v", err)
	}
	if err := cfg.Stop("completed"); err == nil || err.Error() != "Run is not currently executing an agent" {
		t.Fatalf("stop completed error = %v", err)
	}
	if requested, _ := store.StopRequested("completed"); requested {
		t.Fatal("completed run got a stop marker")
	}
	if err := cfg.Stop("running"); err != nil {
		t.Fatal(err)
	}
	if requested, _ := store.StopRequested("running"); !requested {
		t.Fatal("stop marker missing")
	}
}
