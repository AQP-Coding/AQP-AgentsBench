package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

func withLocalTime(t *testing.T, location *time.Location) {
	t.Helper()
	previous := renderLocation
	renderLocation = location
	t.Cleanup(func() { renderLocation = previous })
}

func sampleRunRecord() Record {
	return Record{
		"id": "85e7d0a2256444e68548db6b706b029d", "campaign_id": "049b1883", "task": "csv-report", "agent": "antigravity",
		"model": "gemini-4-hydrogen-low", "harness": "none", "trial": 1.0, "status": "completed", "stop_reason": nil,
		"started_at": 1796663667.516864, "finished_at": 1796663718.3462012, "duration_seconds": 52.195490254,
		"setup_seconds": 3.640235402, "evaluation_seconds": 9.09093736, "human_interventions": 0.0,
		"credential_cleanup": Record{"status": "verified"},
		"evaluation": Record{"earned_score": 5.0, "max_score": 5.0, "passed_percent": 100.0, "score_percent": 100.0, "tests": []any{
			Record{"id": "correct-total", "status": "passed", "earned_score": 4.0, "max_score": 4.0},
			Record{"id": "output-format", "status": "passed", "earned_score": 1.0, "max_score": 1.0},
		}},
		"metrics": Record{"cost_usd": nil, "input_tokens": 14368.0, "output_tokens": 233.0, "cached_read_tokens": 15955.0,
			"thought_tokens": 118.0, "total_tokens": 30556.0, "request_count": 0.0, "gateway_bypassed": true, "usage_source": "agent_reported"},
		"timing":   Record{"agent_seconds": 11.983131193, "human_wait_seconds": 0.0},
		"warnings": []any{"Docker bind mounts could not read the workspace; used Docker API copy transport."},
	}
}

func TestReadableFormats(t *testing.T) {
	withLocalTime(t, time.UTC)
	for _, tt := range []struct {
		name, got, want string
	}{
		{"timestamp", formatTimestamp(1796663718.3462012), "07/12/2026 17:15:18"},
		{"missing timestamp", formatTimestamp(nil), "—"},
		{"seconds", formatDuration(11.983131193), "12.0s"},
		{"minutes", formatDuration(65.2), "1m 05s"},
		{"hours", formatDuration(3725), "1h 02m"},
		{"tokens", formatCount(14368.0), "14,368"},
		{"million tokens", formatCount(1234567.0), "1,234,567"},
		{"unknown tokens", formatCount(nil), "—"},
		{"small cost", formatCost(0.00314997), "$0.0031"},
		{"cost", formatCost(1.5), "$1.50"},
		{"unknown cost", formatCost(nil), "—"},
		{"status", statusLabel("infrastructure_failed"), "Infrastructure failed"},
		{"stop reason", stopReasonLabel("agent_time_limit"), "Agent time limit reached"},
	} {
		if tt.got != tt.want {
			t.Errorf("%s: got %q want %q", tt.name, tt.got, tt.want)
		}
	}
}

func TestRenderRunIsReadableNotJSON(t *testing.T) {
	withLocalTime(t, time.UTC)
	var out bytes.Buffer
	renderRun(&out, sampleRunRecord())
	text := out.String()
	for _, want := range []string{
		"Run 85e7d0a2", "csv-report", "antigravity", "gemini-4-hydrogen-low", "trial 1",
		"Completed", "100%", "5/5 points", "2/2 tests passed", "correct-total", "4/4",
		"07/12/2026 17:14:27", "07/12/2026 17:15:18", "12.0s", "14,368", "Sign-out verified",
		"Docker bind mounts could not read the workspace", "85e7d0a2256444e68548db6b706b029d",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("show output lacks %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"{", "1796663718", "infrastructure_failed", "credential_cleanup", "\x1b["} {
		if strings.Contains(text, forbidden) {
			t.Errorf("show output contains %q:\n%s", forbidden, text)
		}
	}
}

func TestRenderScoreColorsOnlyOnColorTerminals(t *testing.T) {
	var plain, colored bytes.Buffer
	renderRun(&colorprofile.Writer{Forward: &plain, Profile: colorprofile.NoTTY}, sampleRunRecord())
	renderRun(&colorprofile.Writer{Forward: &colored, Profile: colorprofile.TrueColor}, sampleRunRecord())
	if strings.Contains(plain.String(), "\x1b[") {
		t.Fatal("non-terminal output must not contain escape sequences")
	}
	if !strings.Contains(colored.String(), "\x1b[") {
		t.Fatal("color terminal output must highlight the score")
	}
	if lines := strings.Count(plain.String(), "\n"); lines != strings.Count(colored.String(), "\n") {
		t.Fatalf("color must not change the layout: %d vs %d lines", lines, strings.Count(colored.String(), "\n"))
	}
	if cliOutput(&bytes.Buffer{}, []string{"TERM=xterm-256color", "COLORTERM=truecolor"}).Profile != colorprofile.NoTTY {
		t.Fatal("a pipe or file is not a terminal and must get plain text")
	}
}

func TestRenderSanitizesUntrustedText(t *testing.T) {
	record := sampleRunRecord()
	record["task"] = "evil\x1b]0;pwned\x07\x1b[31mtask"
	record["warnings"] = []any{"line\x1b[2Jcleared"}
	var out bytes.Buffer
	renderRun(&out, record)
	if strings.ContainsRune(out.String(), '\x1b') || strings.ContainsRune(out.String(), '\x07') {
		t.Fatalf("control sequences from stored text must be removed: %q", out.String())
	}
	if !strings.Contains(out.String(), "eviltask") || !strings.Contains(out.String(), "linecleared") {
		t.Fatalf("visible text must remain: %q", out.String())
	}
}

func TestRenderRunListAndCampaign(t *testing.T) {
	withLocalTime(t, time.UTC)
	failed := sampleRunRecord()
	failed["id"], failed["status"], failed["evaluation"] = "1234567890abcdef", "agent_failed", nil
	var list bytes.Buffer
	renderRunList(&list, []Record{sampleRunRecord(), failed})
	for _, want := range []string{"ID", "Started", "Status", "Score", "85e7d0a2", "12345678", "Completed", "Agent failed", "100%", "07/12/2026 17:14:27"} {
		if !strings.Contains(list.String(), want) {
			t.Errorf("list lacks %q:\n%s", want, list.String())
		}
	}
	var empty bytes.Buffer
	renderRunList(&empty, nil)
	if !strings.Contains(empty.String(), "No runs yet") {
		t.Fatalf("empty list: %q", empty.String())
	}
	var campaign bytes.Buffer
	renderCampaign(&campaign, []Record{sampleRunRecord(), failed}, Aggregate([]Record{sampleRunRecord(), failed}))
	for _, want := range []string{"Mean score", "100%", "aqp-bench show"} {
		if !strings.Contains(campaign.String(), want) {
			t.Errorf("campaign summary lacks %q:\n%s", want, campaign.String())
		}
	}
}

func TestRenderQuestions(t *testing.T) {
	var out bytes.Buffer
	renderQuestions(&out, []Record{{"id": "q1", "run_id": "85e7d0a2256444e68548db6b706b029d", "question": "Run echo hi?",
		"metadata": Record{"options": []any{Record{"optionId": "allow", "name": "Allow"}, Record{"optionId": "deny", "name": "Deny"}}}}})
	for _, want := range []string{"85e7d0a2", "q1", "Run echo hi?", "allow", "Allow", "aqp-bench answer 85e7d0a2256444e68548db6b706b029d q1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("questions lack %q:\n%s", want, out.String())
		}
	}
	var none bytes.Buffer
	renderQuestions(&none, nil)
	if !strings.Contains(none.String(), "No pending questions") {
		t.Fatalf("empty questions: %q", none.String())
	}
}

func TestCLIPrintsTextByDefaultAndJSONOnRequest(t *testing.T) {
	artifacts := t.TempDir()
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := CLI(context.Background(), append([]string{"--artifacts", artifacts}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	code, text, stderr := run("demo")
	if code != 0 || strings.HasPrefix(strings.TrimSpace(text), "{") || !strings.Contains(text, "Score") {
		t.Fatalf("demo text: code=%d stdout=%q stderr=%q", code, text, stderr)
	}
	code, raw, _ := run("list", "--json")
	var runs []Record
	if code != 0 || json.Unmarshal([]byte(raw), &runs) != nil || len(runs) != 1 {
		t.Fatalf("list --json must keep JSON: %q", raw)
	}
	id := text_(runs[0]["id"])
	for _, args := range [][]string{{"list"}, {"show", id}, {"questions"}} {
		code, out, errOut := run(args...)
		if code != 0 || strings.HasPrefix(strings.TrimSpace(out), "{") || strings.HasPrefix(strings.TrimSpace(out), "[") {
			t.Fatalf("%v must print text: code=%d stdout=%q stderr=%q", args, code, out, errOut)
		}
	}
	code, raw, _ = run("show", id, "--json")
	var record Record
	if code != 0 || json.Unmarshal([]byte(raw), &record) != nil || record["id"] != id {
		t.Fatalf("show --json: %q", raw)
	}
	if code, _, errOut := run("dashboard", "--json"); code != 2 || !strings.Contains(errOut, "unrecognized arguments: --json") {
		t.Fatalf("dashboard must reject --json: code=%d %q", code, errOut)
	}
}

// text_ avoids shadowing the package text helper inside closures above.
func text_(v any) string { return text(v) }

// fixedWidth reports a terminal width for rendering tests.
type fixedWidth struct {
	bytes.Buffer
	width int
}

func (f *fixedWidth) Width() int { return f.width }

func TestRenderFitsNarrowTerminals(t *testing.T) {
	withLocalTime(t, time.UTC)
	for _, width := range []int{60, 80, 120} {
		show := &fixedWidth{width: width}
		renderRun(show, sampleRunRecord())
		list := &fixedWidth{width: width}
		renderRunList(list, []Record{sampleRunRecord()})
		for name, out := range map[string]string{"show": show.String(), "list": list.String()} {
			for _, row := range strings.Split(out, "\n") {
				if w := lipgloss.Width(row); w > width {
					t.Errorf("%s at %d columns has a %d-column line: %q", name, width, w, row)
				}
			}
		}
		if !strings.Contains(list.String(), "Status") || !strings.Contains(list.String(), "Score") || !strings.Contains(list.String(), "85e7d0a2") {
			t.Errorf("list at %d columns must keep ID, status, and score:\n%s", width, list.String())
		}
	}
	var pipe bytes.Buffer
	renderRunList(&pipe, []Record{sampleRunRecord()})
	if !strings.Contains(pipe.String(), "Tokens in / out") {
		t.Fatal("output to a pipe keeps every column")
	}
}

func TestCLIAcceptsUniqueRunIDPrefix(t *testing.T) {
	artifacts := t.TempDir()
	cli := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := CLI(context.Background(), append([]string{"--artifacts", artifacts}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, _, errOut := cli("demo"); code != 0 {
		t.Fatalf("demo: %s", errOut)
	}
	_, raw, _ := cli("list", "--json")
	var runs []Record
	if err := json.Unmarshal([]byte(raw), &runs); err != nil || len(runs) != 1 {
		t.Fatalf("list: %q", raw)
	}
	id := text(runs[0]["id"])
	code, out, errOut := cli("show", id[:8])
	if code != 0 || !strings.Contains(out, id) {
		t.Fatalf("show with the short ID from the table must work: code=%d out=%q err=%q", code, out, errOut)
	}
	if code, _, errOut := cli("show", "zzzzzzzz"); code != 2 || !strings.Contains(errOut, "'zzzzzzzz'") {
		t.Fatalf("unknown prefix: code=%d err=%q", code, errOut)
	}
	if code, _, _ := cli("show", ""); code == 0 {
		t.Fatal("an empty ID must not match every run")
	}
}
