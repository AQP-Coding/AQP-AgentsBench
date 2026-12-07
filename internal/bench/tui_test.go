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
