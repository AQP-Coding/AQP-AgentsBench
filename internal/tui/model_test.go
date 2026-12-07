package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type fakeSource struct {
	runs []Record
	err  error
}

func (f *fakeSource) List() ([]Record, error) { return f.runs, f.err }

func run(id, task, agent, status string) Record {
	return Record{"id": id, "task": task, "agent": agent, "model": "m/" + agent, "status": status}
}

func key(name string) tea.KeyPressMsg {
	switch name {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	r := []rune(name)[0]
	return tea.KeyPressMsg{Code: r, Text: name}
}

func newModel(t *testing.T, width, height int, runs ...Record) *Model {
	t.Helper()
	m := New(Config{Source: &fakeSource{runs: runs}, Artifacts: "/tmp/artifacts", Now: func() time.Time { return time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC) }})
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m.Update(readMsg{seq: 1, runs: runs, at: time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC)})
	return m
}

func send(m *Model, msgs ...tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	for _, msg := range msgs {
		_, cmd = m.Update(msg)
	}
	return cmd
}

func typed(m *Model, text string) {
	for _, r := range text {
		send(m, key(string(r)))
	}
}

func quits(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func TestTUISelectionFollowsRunIDAcrossReorderingRefresh(t *testing.T) {
	m := newModel(t, 120, 30, run("a", "t1", "pi", "completed"), run("b", "t2", "pi", "running"), run("c", "t3", "pi", "completed"))
	send(m, key("down"))
	if m.selectedID != "b" {
		t.Fatalf("selected %q, want b", m.selectedID)
	}
	send(m, readMsg{seq: 2, runs: []Record{run("new", "t0", "pi", "running"), run("c", "t3", "pi", "completed"), run("b", "t2", "pi", "running"), run("a", "t1", "pi", "completed")}})
	if m.selectedID != "b" || m.cursor() != 2 {
		t.Fatalf("selection moved: id=%q cursor=%d", m.selectedID, m.cursor())
	}
}

func TestTUISelectionClampsWhenSelectedRunDisappears(t *testing.T) {
	m := newModel(t, 120, 30, run("a", "t1", "pi", "completed"), run("b", "t2", "pi", "running"))
	send(m, key("down"))
	send(m, readMsg{seq: 2, runs: []Record{run("a", "t1", "pi", "completed")}})
	if m.selectedID != "a" {
		t.Fatalf("selected %q, want a", m.selectedID)
	}
}

func TestTUIFilterMatchesTaskAgentModelStatusAndShortcutsAreText(t *testing.T) {
	m := newModel(t, 120, 30, run("a", "alpha", "pi", "completed"), run("b", "beta", "claude", "running"), run("c", "gamma", "pi", "agent_failed"))
	cmd := send(m, key("/"))
	typed(m, "q")
	if quits(cmd) || m.quit {
		t.Fatal("q typed in the filter must not quit")
	}
	if m.filter != "q" || len(m.visible) != 0 {
		t.Fatalf("filter=%q visible=%d", m.filter, len(m.visible))
	}
	send(m, key("backspace"))
	for query, want := range map[string]string{"alpha": "a", "claude": "b", "agent failed": "c", "m/claude": "b"} {
		m.filter = ""
		m.setFilter(query)
		if got := m.visibleIDs(); len(got) != 1 || got[0] != want {
			t.Fatalf("filter %q -> %v, want [%s]", query, got, want)
		}
	}
	send(m, key("esc"))
	if m.filtering || m.filter != "" || len(m.visible) != 3 {
		t.Fatalf("esc must leave the filter: filtering=%v filter=%q visible=%d", m.filtering, m.filter, len(m.visible))
	}
	if !quits(send(m, key("q"))) {
		t.Fatal("q outside the filter quits")
	}
}

func TestTUICtrlCQuitsEvenInFilter(t *testing.T) {
	m := newModel(t, 120, 30, run("a", "alpha", "pi", "completed"))
	send(m, key("/"))
	if !quits(send(m, key("ctrl+c"))) {
		t.Fatal("ctrl+c must quit in filter mode")
	}
}

func TestTUIEnterOpensDetailAndEscReturns(t *testing.T) {
	m := newModel(t, 80, 24, run("a", "alpha", "pi", "completed"))
	if m.focus != focusList {
		t.Fatal("starts on the list")
	}
	send(m, key("enter"))
	if m.focus != focusDetail {
		t.Fatal("enter opens the detail")
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "alpha") {
		t.Fatalf("detail not rendered:\n%s", ansi.Strip(m.View().Content))
	}
	send(m, key("esc"))
	if m.focus != focusList {
		t.Fatal("esc returns to the list")
	}
}

func TestTUIResizeSwitchesBetweenSideBySideAndSinglePanel(t *testing.T) {
	m := newModel(t, 140, 40, run("a", "alpha", "pi", "completed"))
	if !m.lay().wide {
		t.Fatal("140 columns should be side by side")
	}
	send(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	if m.lay().wide {
		t.Fatal("80 columns should be a single panel")
	}
	view := ansi.Strip(m.View().Content)
	if strings.Contains(view, "Run a") && strings.Contains(view, "Runs") {
		t.Fatalf("single panel shows both panels:\n%s", view)
	}
	send(m, key("tab"))
	if m.focus != focusDetail {
		t.Fatal("tab switches the panel")
	}
}

func TestTUIViewFitsTerminalSizes(t *testing.T) {
	runs := []Record{run("a", "alpha", "pi", "completed"), run("b", "beta", "claude", "running")}
	for _, size := range [][2]int{{80, 24}, {50, 12}, {140, 40}, {100, 30}, {200, 60}} {
		m := newModel(t, size[0], size[1], runs...)
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > size[1] {
			t.Fatalf("%v: %d lines", size, len(lines))
		}
		for _, line := range lines {
			if w := ansi.StringWidth(line); w > size[0] {
				t.Fatalf("%v: line wider than terminal (%d): %q", size, w, ansi.Strip(line))
			}
		}
	}
}

func TestTUISizeMessageBelowMinimumStillQuits(t *testing.T) {
	m := newModel(t, 30, 8, run("a", "alpha", "pi", "completed"))
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "too small") || !strings.Contains(view, "q") {
		t.Fatalf("size message missing: %q", view)
	}
	if !quits(send(m, key("q"))) {
		t.Fatal("q must quit from the size message")
	}
	m = newModel(t, 30, 8)
	if !quits(send(m, key("ctrl+c"))) {
		t.Fatal("ctrl+c must quit from the size message")
	}
}

func TestTUIFailedReadKeepsRowsAndShowsError(t *testing.T) {
	m := newModel(t, 120, 30, run("a", "alpha", "pi", "completed"))
	send(m, readMsg{seq: 2, err: errors.New("database is locked\x1b[31m")})
	if len(m.visible) != 1 {
		t.Fatal("rows must survive a failed read")
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "database is locked") || strings.Contains(m.View().Content, "\x1b[31m\x1b") {
		t.Fatalf("error not shown cleanly:\n%s", view)
	}
	send(m, readMsg{seq: 3, runs: []Record{run("a", "alpha", "pi", "completed")}})
	if m.readErr != "" {
		t.Fatal("successful read clears the error")
	}
}

func TestTUIStaleReadResultsAreIgnored(t *testing.T) {
	m := newModel(t, 120, 30, run("a", "alpha", "pi", "completed"))
	send(m, readMsg{seq: 3, runs: []Record{run("n", "newer", "pi", "running")}})
	send(m, readMsg{seq: 2, runs: []Record{run("o", "older", "pi", "running")}})
	if got := m.visibleIDs(); len(got) != 1 || got[0] != "n" {
		t.Fatalf("stale result applied: %v", got)
	}
}

func TestTUIPollReadsRunOffTheUpdatePath(t *testing.T) {
	src := &fakeSource{runs: []Record{run("a", "alpha", "pi", "completed")}}
	m := New(Config{Source: src, Interval: time.Millisecond})
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init must start a read")
	}
	msg, ok := cmd().(readMsg)
	if !ok || len(msg.runs) != 1 {
		t.Fatalf("read command returned %#v", msg)
	}
	if next := send(m, msg); next == nil {
		t.Fatal("a finished read schedules the next poll")
	}
}

func TestTUIHelpToggles(t *testing.T) {
	m := newModel(t, 100, 30, run("a", "alpha", "pi", "completed"))
	send(m, key("?"))
	if !strings.Contains(ansi.Strip(m.View().Content), "Keys") {
		t.Fatal("help not shown")
	}
	send(m, key("?"))
	if strings.Contains(ansi.Strip(m.View().Content), "Keys") {
		t.Fatal("help not hidden")
	}
}

func TestTUIPlainTextWithoutColor(t *testing.T) {
	m := New(Config{Source: &fakeSource{}, NoColor: true})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m.Update(readMsg{seq: 1, runs: []Record{run("a", "alpha", "pi", "completed")}})
	view := m.View().Content
	if !strings.Contains(ansi.Strip(view), "AQP-AgentsBench") || strings.Contains(view, "▀") {
		t.Fatalf("NO_COLOR must show the text title and no logo:\n%s", ansi.Strip(view))
	}
}
