package bench

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
