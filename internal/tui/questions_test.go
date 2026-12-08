package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type qFixture struct {
	answers   [][3]string
	stops     []string
	answerErr error
	stopErr   error
}

var permissionQuestion = Record{
	"id": "req-perm", "run_id": "a", "question": "Allow bash: rm -rf build?",
	"metadata": map[string]any{
		"method":   "session/request_permission",
		"agent_id": "main",
		"options": []any{
			map[string]any{"optionId": "allow_once", "name": "Allow once"},
			map[string]any{"optionId": "reject_once", "name": "Reject"},
		},
	},
}

var textQuestion = Record{"id": "req-text", "run_id": "a", "question": "Which file?", "metadata": map[string]any{"method": "input"}}

func qModel(t *testing.T, width, height int, status string, questions ...Record) (*Model, *qFixture) {
	t.Helper()
	fx := &qFixture{}
	cfg := Config{
		Source:    &fakeSource{},
		Events:    &fakeEvents{},
		Artifacts: "/tmp/artifacts",
		Now:       func() time.Time { return time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC) },
		Answer: func(runID, requestID, reply string) error {
			fx.answers = append(fx.answers, [3]string{runID, requestID, reply})
			return fx.answerErr
		},
		Stop: func(runID string) error {
			fx.stops = append(fx.stops, runID)
			return fx.stopErr
		},
	}
	m := New(cfg)
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	runs := []Record{run("abcdef123456", "csv-report", "claude", status)}
	for _, q := range questions {
		q["run_id"] = "abcdef123456"
	}
	m.Update(readMsg{seq: 1, runs: runs, questions: questions, at: time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC)})
	return m, fx
}

func screen(m *Model) string { return ansi.Strip(m.View().Content) }

func openQuestions(t *testing.T, m *Model) {
	t.Helper()
	send(m, key("u"))
	if m.focus != focusQuestions {
		t.Fatalf("u must open the questions view, focus=%v\n%s", m.focus, screen(m))
	}
}

func submit(t *testing.T, m *Model) {
	t.Helper()
	cmd := send(m, key("enter"))
	if cmd == nil {
		t.Fatalf("enter must submit through a command\n%s", screen(m))
	}
	send(m, cmd())
}

func TestQuestionBadgeCountsPendingQuestions(t *testing.T) {
	m, _ := qModel(t, 100, 30, "running", permissionQuestion, textQuestion)
	if s := screen(m); !strings.Contains(s, "2 questions pending") {
		t.Fatalf("badge missing:\n%s", s)
	}
	m, _ = qModel(t, 100, 30, "running")
	if s := screen(m); strings.Contains(s, "pending") {
		t.Fatalf("badge shown without questions:\n%s", s)
	}
}

func TestQuestionsViewShowsFullMetadataAndFitsSizes(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 40}} {
		m, _ := qModel(t, size[0], size[1], "running", permissionQuestion, textQuestion)
		openQuestions(t, m)
		s := screen(m)
		for _, want := range []string{"Allow bash: rm -rf build?", "req-perm", "abcdef12", "csv-report", "session/request_permission", "allow_once", "Reject"} {
			if !strings.Contains(s, want) {
				t.Fatalf("%v: %q missing:\n%s", size, want, s)
			}
		}
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > size[1] {
			t.Fatalf("%v: %d lines", size, len(lines))
		}
		for _, l := range lines {
			if ansi.StringWidth(l) > size[0] {
				t.Fatalf("%v: line too wide: %q", size, l)
			}
		}
	}
}

func TestAnswerModalFitsSizes(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 40}} {
		m, _ := qModel(t, size[0], size[1], "running", permissionQuestion)
		openQuestions(t, m)
		send(m, key("enter"))
		if m.modal == nil {
			t.Fatal("modal not open")
		}
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > size[1] {
			t.Fatalf("%v: %d lines", size, len(lines))
		}
		for _, l := range lines {
			if ansi.StringWidth(l) > size[0] {
				t.Fatalf("%v: line too wide: %q", size, l)
			}
		}
	}
}

func TestOptionSelectionSubmitsTheChosenOption(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running", permissionQuestion)
	openQuestions(t, m)
	send(m, key("enter"))
	send(m, key("down"))
	submit(t, m)
	if len(fx.answers) != 1 || fx.answers[0] != [3]string{"abcdef123456", "req-perm", "reject_once"} {
		t.Fatalf("answers = %v", fx.answers)
	}
}

func TestAnswerModalCanCancelTheRequestWithNull(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running", permissionQuestion)
	openQuestions(t, m)
	send(m, key("enter"))
	send(m, key("down"), key("down"))
	submit(t, m)
	if len(fx.answers) != 1 || fx.answers[0][2] != "null" {
		t.Fatalf("answers = %v", fx.answers)
	}
}

func TestTextModalIsolatesInputFromGlobalShortcuts(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running", textQuestion)
	openQuestions(t, m)
	send(m, key("enter"))
	send(m, key("q"), key("j"), key("/"), key("?"), key("x"), key("u"))
	if m.quit || m.filtering || m.help || m.stop != nil || m.focus != focusQuestions || m.modal == nil {
		t.Fatalf("shortcut leaked: quit=%v filtering=%v help=%v stop=%v focus=%v", m.quit, m.filtering, m.help, m.stop, m.focus)
	}
	if s := screen(m); !strings.Contains(s, "qj/?xu") {
		t.Fatalf("typed text not shown:\n%s", s)
	}
	submit(t, m)
	if len(fx.answers) != 1 || fx.answers[0][2] != "qj/?xu" {
		t.Fatalf("answers = %v", fx.answers)
	}
}

func TestPastedNewlinesNeverSubmit(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running", textQuestion)
	openQuestions(t, m)
	send(m, key("enter"))
	send(m, tea.PasteMsg{Content: "one\ntwo\r\nthree"})
	if len(fx.answers) != 0 || m.modal == nil {
		t.Fatalf("paste submitted: %v", fx.answers)
	}
	if s := screen(m); !strings.Contains(s, "one two three") {
		t.Fatalf("paste not flattened:\n%s", s)
	}
}

func TestInvalidReplyKeepsModalOpenWithError(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running", textQuestion)
	fx.answerErr = errors.New("Reply must match a presented option")
	openQuestions(t, m)
	send(m, key("enter"))
	send(m, key("x"))
	submit(t, m)
	if m.modal == nil {
		t.Fatal("modal closed on invalid reply")
	}
	if s := screen(m); !strings.Contains(s, "Reply must match a presented option") {
		t.Fatalf("error not shown:\n%s", s)
	}
	// Editing clears the error; a corrected reply is accepted.
	fx.answerErr = nil
	send(m, key("backspace"), key("y"))
	submit(t, m)
	if m.modal != nil || len(fx.answers) != 2 {
		t.Fatalf("modal=%v answers=%v", m.modal, fx.answers)
	}
}

func TestSuccessfulAnswerClosesModalConfirmsAndRefreshes(t *testing.T) {
	m, _ := qModel(t, 100, 30, "running", textQuestion)
	openQuestions(t, m)
	send(m, key("enter"))
	send(m, key("a"))
	cmd := send(m, key("enter"))
	cmd2 := send(m, cmd())
	if m.modal != nil {
		t.Fatal("modal still open")
	}
	if cmd2 == nil {
		t.Fatal("success must refresh the store")
	}
	if s := screen(m); !strings.Contains(s, "Answer recorded") {
		t.Fatalf("confirmation missing:\n%s", s)
	}
}

func TestEscCancelsWithoutAnswering(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running", textQuestion)
	openQuestions(t, m)
	send(m, key("enter"))
	send(m, key("a"), key("esc"))
	if m.modal != nil || len(fx.answers) != 0 || m.focus != focusQuestions {
		t.Fatalf("modal=%v answers=%v focus=%v", m.modal, fx.answers, m.focus)
	}
}

func TestStopDialogOnlyForRunningRuns(t *testing.T) {
	for _, status := range []string{"running", "preparing"} {
		m, _ := qModel(t, 100, 30, status)
		send(m, key("x"))
		s := screen(m)
		if m.stop == nil {
			t.Fatalf("%s: no dialog", status)
		}
		for _, want := range []string{"abcdef12", "csv-report", "claude", "m/claude", "the agent stops; its workspace is still evaluated"} {
			if !strings.Contains(s, want) {
				t.Fatalf("%s: %q missing:\n%s", status, want, s)
			}
		}
	}
	for _, status := range []string{"completed", "evaluating", "failed"} {
		m, fx := qModel(t, 100, 30, status)
		send(m, key("x"))
		if m.stop != nil || len(fx.stops) != 0 {
			t.Fatalf("%s: dialog opened", status)
		}
		if s := screen(m); !strings.Contains(s, "Stop unavailable") || !strings.Contains(s, status) {
			t.Fatalf("%s: reason missing:\n%s", status, s)
		}
	}
}

func TestStopConfirmCallsStopOnce(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running")
	send(m, key("x"))
	send(m, key("j"), key("q"), key("enter"))
	if len(fx.stops) != 0 || m.stop == nil || m.quit {
		t.Fatalf("only y may confirm: stops=%v quit=%v", fx.stops, m.quit)
	}
	cmd := send(m, key("y"))
	if cmd == nil {
		t.Fatal("y must run the stop command")
	}
	cmd2 := send(m, cmd())
	if s := screen(m); !strings.Contains(s, "Stop requested") {
		t.Fatalf("confirmation missing:\n%s", s)
	}
	send(m, key("y"))
	if len(fx.stops) != 1 || fx.stops[0] != "abcdef123456" {
		t.Fatalf("stops = %v", fx.stops)
	}
	if m.stop != nil || cmd2 == nil {
		t.Fatal("dialog must close and refresh")
	}
}

func TestStopErrorIsShown(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running")
	fx.stopErr = errors.New("Run is not currently executing an agent")
	send(m, key("x"))
	send(m, send(m, key("y"))())
	if s := screen(m); !strings.Contains(s, "Run is not currently executing an agent") {
		t.Fatalf("error missing:\n%s", s)
	}
}

func TestStopCancelDoesNotCallStop(t *testing.T) {
	for _, k := range []string{"n", "esc"} {
		m, fx := qModel(t, 100, 30, "running")
		send(m, key("x"))
		send(m, key(k))
		if m.stop != nil || len(fx.stops) != 0 {
			t.Fatalf("%s: stop=%v stops=%v", k, m.stop, fx.stops)
		}
	}
}

func TestFooterListsNewKeysOnlyWhereTheyApply(t *testing.T) {
	foot := func(m *Model) string { return ansi.Strip(strings.Join(m.footerLines(), "\n")) }
	m, _ := qModel(t, 120, 30, "running", textQuestion)
	if f := foot(m); !strings.Contains(f, "x stop") || !strings.Contains(f, "u questions") {
		t.Fatalf("running with question:\n%s", f)
	}
	m, _ = qModel(t, 120, 30, "completed")
	if f := foot(m); strings.Contains(f, "x stop") || strings.Contains(f, "u questions") {
		t.Fatalf("completed without questions:\n%s", f)
	}
}

func TestAgentViewShowsPendingQuestionOfTheOpenRun(t *testing.T) {
	m, _ := qModel(t, 100, 30, "running", permissionQuestion)
	send(m, send(m, key("a"))())
	if s := screen(m); !strings.Contains(s, "Allow bash: rm -rf build?") {
		t.Fatalf("inline question missing:\n%s", s)
	}
	send(m, key("u"))
	if m.modal == nil {
		t.Fatal("u in the agent view must open the answer modal")
	}
}

func TestStopFromAgentViewTargetsTheOpenRun(t *testing.T) {
	m, fx := qModel(t, 100, 30, "running")
	send(m, send(m, key("a"))())
	send(m, key("x"))
	if m.stop == nil {
		t.Fatal("x must open the stop dialog in the agent view")
	}
	send(m, send(m, key("y"))())
	if len(fx.stops) != 1 {
		t.Fatalf("stops=%v", fx.stops)
	}
}
