package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type fakeEvents struct {
	events []Record // seq is index+1
	err    error
	calls  int
}

func (f *fakeEvents) EventsAfter(id string, after int64, limit int) ([]Record, int64, error) {
	f.calls++
	if f.err != nil {
		return nil, after, f.err
	}
	var out []Record
	last := after
	for i, e := range f.events {
		seq := int64(i + 1)
		if seq > after && len(out) < limit {
			copied := Record{"seq": seq}
			for k, v := range e {
				copied[k] = v
			}
			out = append(out, copied)
			last = seq
		}
	}
	return out, last, nil
}

func ev(kind, agent string, fields ...any) Record {
	r := Record{"type": kind, "agent_id": agent, "parent_id": nil}
	for i := 0; i+1 < len(fields); i += 2 {
		r[fields[i].(string)] = fields[i+1]
	}
	return r
}

func partial(kind, agent, text string) Record { return ev(kind, agent, "text", text, "partial", true) }

func plain(lines []string) string { return ansi.Strip(strings.Join(lines, "\n")) }

func transcript(events []Record, width int, thinking, tools bool) string {
	return plain(buildTranscript(events, transcriptOpts{width: width, thinking: thinking, tools: tools}))
}

func TestTranscriptJoinsPartialFragmentsOfOneAgent(t *testing.T) {
	got := transcript([]Record{partial("message", "main", "Hel"), partial("message", "main", "lo wor"), partial("message", "main", "ld")}, 60, false, false)
	if got != "Hello world" {
		t.Fatalf("transcript = %q", got)
	}
}

func TestTranscriptKeepsInterleavedAgentsApart(t *testing.T) {
	got := transcript([]Record{
		partial("message", "main", "one "),
		partial("message", "sub", "two "),
		partial("message", "main", "three"),
	}, 60, false, false)
	if !strings.Contains(got, "one three") || !strings.Contains(got, "two") {
		t.Fatalf("agents mixed up: %q", got)
	}
}

func TestTranscriptDoesNotDuplicateOpenCodeFinalMessage(t *testing.T) {
	events := []Record{partial("message", "main", "The answer"), partial("message", "main", " is 42."), ev("message", "main", "text", "The answer is 42.")}
	if got := transcript(events, 60, false, false); strings.Count(got, "The answer is 42.") != 1 {
		t.Fatalf("final message duplicated: %q", got)
	}
	// Fragments split by a tool call still match the whole final text.
	events = []Record{partial("message", "main", "Let me look. "), ev("tool_call", "main", "tool_id", "t1", "name", "bash", "input", "ls"),
		ev("tool_result", "main", "tool_id", "t1", "status", "ok", "output", "x"), partial("message", "main", "Done."), ev("message", "main", "text", "Let me look.  Done.")}
	if got := transcript(events, 60, false, false); strings.Count(got, "Done.") != 1 {
		t.Fatalf("split fragments duplicated: %q", got)
	}
	// A different final message is shown.
	events = []Record{partial("message", "main", "draft"), ev("message", "main", "text", "something else")}
	if got := transcript(events, 60, false, false); !strings.Contains(got, "draft") || !strings.Contains(got, "something else") {
		t.Fatalf("distinct final message dropped: %q", got)
	}
	// Another agent's partials never swallow a final message.
	events = []Record{partial("message", "sub", "same"), ev("message", "main", "text", "same")}
	if got := transcript(events, 60, false, false); strings.Count(got, "same") != 2 {
		t.Fatalf("cross-agent dedupe: %q", got)
	}
}

func TestTranscriptPairsToolCallsWithResults(t *testing.T) {
	events := []Record{
		ev("tool_call", "main", "tool_id", "t1", "name", "Bash", "input", `{"command":"ls"}`),
		ev("tool_call", "main", "tool_id", "t2", "name", "Read", "input", "/etc/passwd"),
		ev("tool_result", "main", "tool_id", "t2", "status", "error", "output", "permission denied"),
		ev("tool_result", "main", "tool_id", "t1", "status", "ok", "output", "file.txt"),
		ev("tool_result", "main", "tool_id", "ghost", "status", "ok", "output", "lonely"),
	}
	got := transcript(events, 80, false, false)
	for _, want := range []string{`✓ Bash  {"command":"ls"}`, "⎿ file.txt", "✗ Read  /etc/passwd", "⎿ permission denied", "result (no matching call)", "lonely"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "⎿ file.txt") > strings.Index(got, "Read") {
		t.Fatalf("result must sit under its own call:\n%s", got)
	}
	pending := transcript(events[:1], 80, false, false)
	if !strings.Contains(pending, "… Bash") {
		t.Fatalf("call without a result is pending: %q", pending)
	}
}

func TestTranscriptCollapsesAndExpandsToolOutput(t *testing.T) {
	var output []string
	for i := 1; i <= 8; i++ {
		output = append(output, fmt.Sprintf("line %d", i))
	}
	events := []Record{ev("tool_call", "main", "tool_id", "t", "name", "Bash", "input", "cat"), ev("tool_result", "main", "tool_id", "t", "status", "ok", "output", strings.Join(output, "\n"))}
	collapsed := transcript(events, 60, false, false)
	if !strings.Contains(collapsed, "line 3") || strings.Contains(collapsed, "line 4") || !strings.Contains(collapsed, "+5 more lines") {
		t.Fatalf("collapsed:\n%s", collapsed)
	}
	if expanded := transcript(events, 60, false, true); !strings.Contains(expanded, "line 8") || strings.Contains(expanded, "more lines") {
		t.Fatalf("expanded:\n%s", expanded)
	}
}

func TestTranscriptThinkingCollapsedAndExpanded(t *testing.T) {
	events := []Record{partial("thinking", "main", "first idea\nsecond idea")}
	collapsed := transcript(events, 60, false, false)
	if strings.Contains(collapsed, "first idea") || !strings.Contains(collapsed, "thinking · 2 lines · t to expand") {
		t.Fatalf("collapsed: %q", collapsed)
	}
	if expanded := transcript(events, 60, true, false); !strings.Contains(expanded, "first idea") || !strings.Contains(expanded, "second idea") {
		t.Fatalf("expanded: %q", expanded)
	}
}

func TestTranscriptIndentsSubagentsUnderTheirParent(t *testing.T) {
	events := []Record{
		ev("agent_start", "main"),
		ev("agent_start", "child", "parent_id", "main"),
		ev("message", "child", "text", "from child"),
		ev("agent_start", "grandchild", "parent_id", "child"),
		ev("message", "grandchild", "text", "from grandchild"),
		ev("message", "main", "text", "from main"),
		ev("agent_end", "child", "parent_id", "main"),
	}
	lines := strings.Split(transcript(events, 60, false, false), "\n")
	find := func(s string) string {
		for _, l := range lines {
			if strings.Contains(l, s) {
				return l
			}
		}
		t.Fatalf("no line with %q in %q", s, lines)
		return ""
	}
	if l := find("from main"); strings.HasPrefix(l, " ") || strings.HasPrefix(l, "│") {
		t.Fatalf("main must not be indented: %q", l)
	}
	if l := find("from child"); !strings.HasPrefix(l, "│ from child") {
		t.Fatalf("child indent: %q", l)
	}
	if l := find("from grandchild"); !strings.HasPrefix(l, "  │ from grandchild") {
		t.Fatalf("grandchild indent: %q", l)
	}
	if !strings.Contains(plain(buildTranscript(events, transcriptOpts{width: 60})), "agent started") || !strings.Contains(strings.Join(lines, "\n"), "sub-agent child ended") {
		t.Fatalf("lifecycle markers missing: %q", lines)
	}
}

func TestTranscriptStripsControlSequences(t *testing.T) {
	events := []Record{
		ev("message", "main", "text", "safe \x1b[31mred\x1b[0m \x1b]0;title\x07text\x00"),
		ev("tool_call", "main", "tool_id", "t", "name", "ba\x1b[2Jsh", "input", "ls \x1b[1mbold"),
		ev("tool_result", "main", "tool_id", "t", "status", "ok", "output", "out\x1b[31mput\x1b[0m"),
	}
	raw := strings.Join(buildTranscript(events, transcriptOpts{width: 60, tools: true}), "\n")
	got := ansi.Strip(raw)
	for _, bad := range []string{"\x00", "[31m", "[2J", "]0;", "\x07", "[1m"} {
		if strings.Contains(got, bad) {
			t.Fatalf("control sequence %q survived: %q", bad, got)
		}
	}
	if !strings.Contains(got, "safe red text") || !strings.Contains(got, "bash") || !strings.Contains(got, "output") {
		t.Fatalf("text lost: %q", got)
	}
}

func TestTranscriptLinesFitWidthWithWideAndStyledText(t *testing.T) {
	long := strings.Repeat("palabra ancha ", 20) + strings.Repeat("漢字", 40) + strings.Repeat("x", 200)
	events := []Record{
		ev("message", "main", "text", long),
		ev("agent_start", "child", "parent_id", "main"),
		partial("thinking", "child", long),
		ev("tool_call", "child", "tool_id", "t", "name", strings.Repeat("n", 100), "input", long),
		ev("tool_result", "child", "tool_id", "t", "status", "error", "output", long),
	}
	for _, width := range []int{40, 80, 120} {
		for _, tools := range []bool{false, true} {
			for _, line := range buildTranscript(events, transcriptOpts{width: width, thinking: true, tools: tools}) {
				if w := ansi.StringWidth(line); w > width {
					t.Fatalf("width %d: line is %d cells: %q", width, w, ansi.Strip(line))
				}
			}
		}
	}
}

// agentModel opens the agent view of run "a" and returns the model plus the
// first read command's message, already applied.
func agentModel(t *testing.T, width, height int, status string, events ...Record) (*Model, *fakeEvents) {
	t.Helper()
	source := &fakeEvents{events: events}
	m := New(Config{Source: &fakeSource{}, Events: source, Artifacts: "/tmp/artifacts", Now: func() time.Time { return time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC) }})
	runs := []Record{run("a", "csv-report", "claude", status)}
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m.Update(readMsg{seq: 1, runs: runs, at: time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC)})
	return m, source
}

func open(t *testing.T, m *Model) {
	t.Helper()
	cmd := send(m, key("a"))
	if m.focus != focusAgent || cmd == nil {
		t.Fatalf("a must open the agent view: focus=%v cmd=%v", m.focus, cmd)
	}
	send(m, cmd())
}

func manyMessages(n int) []Record {
	var events []Record
	for i := 0; i < n; i++ {
		events = append(events, ev("message", "main", "text", fmt.Sprintf("message %d", i)))
	}
	return events
}

func TestAgentViewShowsHeaderTranscriptAndKeys(t *testing.T) {
	m, _ := agentModel(t, 100, 30, "running", ev("agent_start", "main"), ev("message", "main", "text", "Hello from the agent"))
	open(t, m)
	view := ansi.Strip(m.View().Content)
	for _, want := range []string{"Agent · claude", "csv-report", "Hello from the agent", "agent started", "following", "End follow", "t thinking"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view misses %q:\n%s", want, view)
		}
	}
	send(m, key("esc"))
	if m.focus != focusList {
		t.Fatal("esc returns to the list")
	}
	send(m, key("enter"))
	if m.focus != focusDetail {
		t.Fatal("enter still opens the report")
	}
	send(m, key("a"))
	if m.focus != focusAgent {
		t.Fatal("a also opens the agent view from the report")
	}
}

func TestAgentViewFollowPausesOnScrollUpAndEndResumes(t *testing.T) {
	m, _ := agentModel(t, 80, 24, "running", manyMessages(60)...)
	open(t, m)
	if !m.agent.follow || !m.agent.vp.AtBottom() {
		t.Fatalf("follow starts at the bottom: follow=%v bottom=%v", m.agent.follow, m.agent.vp.AtBottom())
	}
	send(m, key("up"))
	if m.agent.follow || !strings.Contains(ansi.Strip(m.View().Content), "follow paused — End to resume") {
		t.Fatalf("scroll up must pause follow:\n%s", ansi.Strip(m.View().Content))
	}
	offset := m.agent.vp.YOffset()
	m.Update(eventsMsg{gen: m.agent.gen, seq: m.agent.seq + 1, runID: "a", after: m.agent.last, events: manyMessages(5), last: m.agent.last + 5})
	if m.agent.vp.YOffset() != offset {
		t.Fatal("paused view must hold its position when events arrive")
	}
	send(m, key("end"))
	if !m.agent.follow || !m.agent.vp.AtBottom() {
		t.Fatal("End resumes follow at the bottom")
	}
	m.Update(eventsMsg{gen: m.agent.gen, seq: m.agent.seq + 1, runID: "a", after: m.agent.last, events: []Record{ev("message", "main", "text", "newest")}, last: m.agent.last + 1})
	if !m.agent.vp.AtBottom() || !strings.Contains(ansi.Strip(m.View().Content), "newest") {
		t.Fatal("follow shows new events")
	}
}

func TestAgentViewDiscardsStaleEventReads(t *testing.T) {
	m, _ := agentModel(t, 100, 30, "running", ev("message", "main", "text", "first"))
	open(t, m)
	good := eventsMsg{gen: m.agent.gen, seq: m.agent.seq + 2, runID: "a", after: m.agent.last, events: []Record{ev("message", "main", "text", "second")}, last: m.agent.last + 1}
	m.Update(good)
	stale := eventsMsg{gen: m.agent.gen, seq: m.agent.seq, runID: "a", after: m.agent.last - 1, events: []Record{ev("message", "main", "text", "STALE")}, last: 99}
	m.Update(stale)
	oldGen := eventsMsg{gen: m.agent.gen - 1, seq: m.agent.seq + 10, runID: "a", after: m.agent.last, events: []Record{ev("message", "main", "text", "OLDGEN")}, last: 99}
	m.Update(oldGen)
	other := eventsMsg{gen: m.agent.gen, seq: m.agent.seq + 10, runID: "zzz", after: m.agent.last, events: []Record{ev("message", "main", "text", "OTHER")}, last: 99}
	m.Update(other)
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "second") || strings.Contains(view, "STALE") || strings.Contains(view, "OLDGEN") || strings.Contains(view, "OTHER") {
		t.Fatalf("stale reads applied:\n%s", view)
	}
	// A result arriving after the view closed is ignored too.
	send(m, key("esc"))
	late := eventsMsg{gen: m.agent.gen - 1, seq: m.agent.seq + 11, runID: "a", after: m.agent.last, events: []Record{ev("message", "main", "text", "LATE")}, last: 100}
	m.Update(late)
	for _, e := range m.agent.events {
		if e["text"] == "LATE" {
			t.Fatal("read applied after closing")
		}
	}
}

func TestAgentViewFailedReadKeepsTranscriptAndRecovers(t *testing.T) {
	m, source := agentModel(t, 100, 30, "running", ev("message", "main", "text", "kept text"))
	open(t, m)
	source.err = errors.New("database is locked")
	cmd := m.applyEventsPoll(eventsPollMsg{gen: m.agent.gen})
	send(m, cmd())
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "kept text") || !strings.Contains(view, "Event read failed: database is locked") {
		t.Fatalf("failed read must keep the transcript and show the error:\n%s", view)
	}
	source.err = nil
	source.events = append(source.events, ev("message", "main", "text", "after recovery"))
	cmd = m.applyEventsPoll(eventsPollMsg{gen: m.agent.gen})
	send(m, cmd())
	view = ansi.Strip(m.View().Content)
	if strings.Contains(view, "Event read failed") || !strings.Contains(view, "after recovery") || !strings.Contains(view, "kept text") {
		t.Fatalf("recovery:\n%s", view)
	}
}

func TestAgentViewPollsFastWhileRunningAndSlowAfter(t *testing.T) {
	m, _ := agentModel(t, 100, 30, "running", ev("message", "main", "text", "x"))
	m.cfg.Interval = time.Second
	open(t, m)
	if got := m.agentInterval(); got != 275*time.Millisecond {
		t.Fatalf("running interval = %v", got)
	}
	for _, status := range []string{"preparing", "evaluating"} {
		m.runs[0]["status"] = status
		if m.agentInterval() >= time.Second {
			t.Fatalf("%s must poll fast", status)
		}
	}
	for _, status := range []string{"completed", "agent_failed", "stopped"} {
		m.runs[0]["status"] = status
		if got := m.agentInterval(); got != time.Second {
			t.Fatalf("%s interval = %v", status, got)
		}
	}
	m.runs[0]["status"] = "running"
	if cmd := m.applyEventsPoll(eventsPollMsg{gen: m.agent.gen + 1}); cmd != nil {
		t.Fatal("a tick of an older opening must not read")
	}
}

func TestAgentViewCapsMemoryAndDrainsFullPagesAtOnce(t *testing.T) {
	m, _ := agentModel(t, 100, 30, "running")
	open(t, m)
	events := manyMessages(agentPageSize)
	cmd := m.applyEvents(eventsMsg{gen: m.agent.gen, seq: m.agent.seq + 1, runID: "a", after: 0, events: events, last: int64(len(events))})
	if cmd == nil {
		t.Fatal("a full page must trigger an immediate next read")
	}
	if _, isTick := cmd().(eventsPollMsg); isTick {
		t.Fatal("a full page must not wait for the poll interval")
	}
	for i := 0; i < agentEventCap/agentPageSize+2; i++ {
		m.applyEvents(eventsMsg{gen: m.agent.gen, seq: m.agent.seq + 1, runID: "a", after: m.agent.last, events: events, last: m.agent.last + int64(len(events))})
	}
	if len(m.agent.events) != agentEventCap || m.agent.dropped == 0 {
		t.Fatalf("events=%d dropped=%d, want cap %d", len(m.agent.events), m.agent.dropped, agentEventCap)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "earlier events not shown") && !m.agent.follow {
		t.Fatal("dropped events are announced at the top")
	}
}

func TestAgentViewFitsWidthAt80And120Columns(t *testing.T) {
	long := strings.Repeat("ancho ", 60) + strings.Repeat("漢", 80)
	events := []Record{
		ev("agent_start", "main"), ev("message", "main", "text", long),
		partial("thinking", "main", long),
		ev("tool_call", "main", "tool_id", "t", "name", "Bash", "input", long),
		ev("tool_result", "main", "tool_id", "t", "status", "error", "output", long),
		ev("agent_start", "child", "parent_id", "main"), ev("message", "child", "text", long),
	}
	for _, size := range [][2]int{{80, 24}, {120, 40}, {100, 30}} {
		m, _ := agentModel(t, size[0], size[1], "running", events...)
		open(t, m)
		send(m, key("t"), key("e"))
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > size[1] {
			t.Fatalf("%dx%d: %d lines", size[0], size[1], len(lines))
		}
		for _, line := range lines {
			if w := ansi.StringWidth(line); w > size[0] {
				t.Fatalf("%dx%d: line is %d cells: %q", size[0], size[1], w, ansi.Strip(line))
			}
		}
	}
}

func TestAgentViewTogglesAndQuitStillWork(t *testing.T) {
	m, _ := agentModel(t, 100, 30, "running", partial("thinking", "main", "secret plan"), ev("tool_call", "main", "tool_id", "t", "name", "Bash", "input", "ls"),
		ev("tool_result", "main", "tool_id", "t", "status", "ok", "output", "a\nb\nc\nd\ne"))
	open(t, m)
	view := ansi.Strip(m.View().Content)
	if strings.Contains(view, "secret plan") || !strings.Contains(view, "more lines") {
		t.Fatalf("defaults collapsed:\n%s", view)
	}
	send(m, key("t"), key("e"))
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "secret plan") || strings.Contains(view, "more lines") {
		t.Fatalf("expanded:\n%s", view)
	}
	if !quits(send(m, key("q"))) {
		t.Fatal("q quits from the agent view")
	}
}

func TestAgentViewWithoutEventSourceDoesNotOpen(t *testing.T) {
	m := newModel(t, 100, 30, run("a", "t", "pi", "running"))
	if cmd := send(m, key("a")); cmd != nil || m.focus == focusAgent {
		t.Fatal("no event source, no agent view")
	}
}
