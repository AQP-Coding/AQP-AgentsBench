package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Questions and stop. Both go through callbacks injected by package bench
// (Config.Answer, Config.Stop), which reuse the CLI paths: CoerceAnswer for
// reply validation, Store.Answer and Store.Stop for the writes.

// answerResultMsg and stopResultMsg carry the outcome of a callback that ran
// in a tea command.
type answerResultMsg struct {
	runID, requestID string
	err              error
}

type stopResultMsg struct {
	runID string
	err   error
}

type answerOption struct{ reply, label string }

// answerModal is the reply dialog of one pending question. Without options it
// is a text input.
type answerModal struct {
	runID, requestID, question string
	meta                       map[string]any
	options                    []answerOption
	cursor                     int
	input                      string
	err                        string
	busy                       bool
}

// stopDialog asks for confirmation before stopping one run.
type stopDialog struct {
	runID, short, task, agent, model string
}

const cancelReply = "null"

func shortRunID(id string) string {
	id = sanitizeLine(id)
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }

func asList(v any) []any { l, _ := v.([]any); return l }

// questionOptions derives the offered replies from the stored request
// metadata, mirroring the cases CoerceAnswer validates. No options means free
// text (plain input, or JSON for structured questions).
func questionOptions(meta map[string]any) []answerOption {
	var options []answerOption
	switch {
	case meta["method"] == "confirm":
		options = []answerOption{{"yes", "yes"}, {"no", "no"}}
	case meta["permission"] != nil:
		options = []answerOption{{"once", "once"}, {"always", "always"}, {"reject", "reject"}}
	case meta["method"] == "session/request_permission":
		for _, o := range asList(meta["options"]) {
			item := asMap(o)
			if id := str(item["optionId"]); id != "" {
				label := id
				if name := sanitizeLine(str(item["name"])); name != "" {
					label += "  " + name
				}
				options = append(options, answerOption{id, label})
			}
		}
	case meta["method"] == "select":
		for _, o := range asList(meta["options"]) {
			if s, ok := o.(string); ok {
				options = append(options, answerOption{s, sanitizeLine(s)})
			}
		}
	}
	if len(options) > 0 {
		options = append(options, answerOption{cancelReply, "null  cancel the request"})
	}
	return options
}

func (m *Model) pendingFor(runID string) []Record {
	var out []Record
	for _, q := range m.questions {
		if str(q["run_id"]) == runID {
			out = append(out, q)
		}
	}
	return out
}

// visibleQuestions are the pending questions of the questions view, narrowed
// to one run while the run filter is on.
func (m *Model) visibleQuestions() []Record {
	if m.qRun == "" {
		return m.questions
	}
	return m.pendingFor(m.qRun)
}

func (m *Model) qCursor() int {
	visible := m.visibleQuestions()
	for i, q := range visible {
		if str(q["id"]) == m.qSel {
			return i
		}
	}
	if len(visible) == 0 {
		return -1
	}
	return min(max(m.qIdx, 0), len(visible)-1)
}

func (m *Model) selectQuestion(index int) {
	visible := m.visibleQuestions()
	if len(visible) == 0 {
		m.qSel, m.qIdx = "", 0
		return
	}
	index = min(max(index, 0), len(visible)-1)
	m.qIdx, m.qSel = index, str(visible[index]["id"])
}

func (m *Model) runLabel(runID string) string {
	if i := indexOf(m.runs, runID); i >= 0 {
		r := m.runs[i]
		return shortRunID(runID) + " · " + sanitizeLine(str(r["task"])) + " · " + sanitizeLine(str(r["agent"]))
	}
	return shortRunID(runID)
}

func canStop(run Record) bool {
	s := str(run["status"])
	return s == "preparing" || s == "running"
}

func (m *Model) setNotice(text string, isErr bool) {
	m.notice, m.noticeErr = text, isErr
}

// openQuestions shows the questions view.
func (m *Model) openQuestions() {
	m.focus = focusQuestions
	m.qRun = ""
	m.selectQuestion(m.qCursor())
}

// openModal opens the reply dialog for a pending question.
func (m *Model) openModal(q Record) {
	if m.cfg.Answer == nil {
		m.setNotice("Answering is not available here", true)
		return
	}
	meta := asMap(q["metadata"])
	m.modal = &answerModal{
		runID: str(q["run_id"]), requestID: str(q["id"]), question: cleanText(str(q["question"])),
		meta: meta, options: questionOptions(meta),
	}
}

// openStop opens the stop confirmation, or says why stopping is unavailable.
func (m *Model) openStop(run Record) {
	if run == nil {
		return
	}
	id := runID(run)
	switch {
	case m.cfg.Stop == nil:
		m.setNotice("Stop is not available here", true)
	case !canStop(run):
		m.setNotice(fmt.Sprintf("Stop unavailable: run %s is %s; only preparing or running runs can be stopped", shortRunID(id), sanitizeLine(strings.ReplaceAll(str(run["status"]), "_", " "))), true)
	default:
		m.stop = &stopDialog{runID: id, short: shortRunID(id), task: sanitizeLine(str(run["task"])), agent: sanitizeLine(str(run["agent"])), model: sanitizeLine(str(run["model"]))}
	}
}

func (m *Model) refreshCmd() tea.Cmd {
	m.seq++
	return m.readCmd(m.seq)
}

func (m *Model) handleModalKey(msg tea.KeyPressMsg) tea.Cmd {
	mod := m.modal
	key := msg.String()
	if key == "esc" {
		m.modal = nil
		return nil
	}
	if mod.busy {
		return nil
	}
	if len(mod.options) > 0 {
		switch key {
		case "up", "k":
			mod.cursor = max(mod.cursor-1, 0)
		case "down", "j":
			mod.cursor = min(mod.cursor+1, len(mod.options)-1)
		case "enter":
			return m.submitReply(mod.options[mod.cursor].reply)
		}
		return nil
	}
	switch key {
	case "enter":
		if strings.TrimSpace(mod.input) == "" {
			mod.err = "Answer must not be empty"
			return nil
		}
		return m.submitReply(mod.input)
	case "backspace":
		if runes := []rune(mod.input); len(runes) > 0 {
			mod.input, mod.err = string(runes[:len(runes)-1]), ""
		}
	case "ctrl+u":
		mod.input, mod.err = "", ""
	default:
		if msg.Text != "" {
			mod.input, mod.err = mod.input+inlineText(msg.Text), ""
		}
	}
	return nil
}

func (m *Model) submitReply(reply string) tea.Cmd {
	mod := m.modal
	mod.busy, mod.err = true, ""
	answer, runID, requestID := m.cfg.Answer, mod.runID, mod.requestID
	return func() tea.Msg {
		return answerResultMsg{runID: runID, requestID: requestID, err: answer(runID, requestID, reply)}
	}
}

func (m *Model) applyAnswer(msg answerResultMsg) tea.Cmd {
	mine := m.modal != nil && m.modal.runID == msg.runID && m.modal.requestID == msg.requestID
	if msg.err != nil {
		text := sanitizeLine(msg.err.Error())
		if mine {
			m.modal.busy, m.modal.err = false, text
		} else {
			m.setNotice("✗ "+text, true)
		}
		return nil
	}
	if mine {
		m.modal = nil
	}
	m.setNotice("✓ Answer recorded for request "+sanitizeLine(msg.requestID), false)
	return m.refreshCmd()
}

func (m *Model) handleStopKey(key string) tea.Cmd {
	switch key {
	case "y":
		dialog, stop := m.stop, m.cfg.Stop
		m.stop = nil
		return func() tea.Msg { return stopResultMsg{runID: dialog.runID, err: stop(dialog.runID)} }
	case "n", "esc":
		m.stop = nil
	}
	return nil
}

func (m *Model) applyStop(msg stopResultMsg) tea.Cmd {
	if msg.err != nil {
		m.setNotice("✗ Stop failed: "+sanitizeLine(msg.err.Error()), true)
	} else {
		m.setNotice("✓ Stop requested for run "+shortRunID(msg.runID)+". Its workspace will still be evaluated.", false)
	}
	return m.refreshCmd()
}

func (m *Model) handleQuestionsKey(key string) tea.Cmd {
	switch key {
	case "up", "k":
		m.selectQuestion(m.qCursor() - 1)
	case "down", "j":
		m.selectQuestion(m.qCursor() + 1)
	case "home", "g":
		m.selectQuestion(0)
	case "end", "G":
		m.selectQuestion(len(m.visibleQuestions()))
	case "r":
		if m.qRun != "" {
			m.qRun = ""
		} else {
			m.qRun = m.selectedID
		}
		m.selectQuestion(0)
	case "enter":
		if i := m.qCursor(); i >= 0 {
			m.openModal(m.visibleQuestions()[i])
		}
	case "esc", "tab":
		m.focus = focusList
	}
	return nil
}

// questionBadge is the pending count shown in the footer, empty when none.
func (m *Model) questionBadge() string {
	switch n := len(m.questions); n {
	case 0:
		return ""
	case 1:
		return "1 question pending"
	default:
		return fmt.Sprintf("%d questions pending", n)
	}
}

// metadataLines renders the stored request metadata, one field per line.
func metadataLines(meta map[string]any) []string {
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var lines []string
	for _, k := range keys {
		switch k {
		case "options":
			lines = append(lines, "  options:")
			for _, o := range asList(meta[k]) {
				if item := asMap(o); item != nil {
					lines = append(lines, "    "+styleAccent.Render("›")+" "+sanitizeLine(str(item["optionId"]))+" "+styleMuted.Render(sanitizeLine(str(item["name"])+str(item["label"]))))
				} else {
					lines = append(lines, "    "+styleAccent.Render("›")+" "+sanitizeLine(fmt.Sprint(o)))
				}
			}
		case "questions":
			for i, q := range asList(meta[k]) {
				item := asMap(q)
				lines = append(lines, fmt.Sprintf("  question %d: %s", i+1, sanitizeLine(str(item["question"]))))
				for _, o := range asList(item["options"]) {
					lines = append(lines, "    "+styleAccent.Render("›")+" "+sanitizeLine(str(asMap(o)["label"])))
				}
			}
		default:
			value, ok := meta[k].(string)
			if !ok {
				encoded, _ := json.Marshal(meta[k])
				value = string(encoded)
			}
			lines = append(lines, "  "+styleMuted.Render(sanitizeLine(k)+":")+" "+sanitizeLine(value))
		}
	}
	return lines
}

func (m *Model) questionLines(l layout) []string {
	visible := m.visibleQuestions()
	label := fmt.Sprintf("Questions (%d)", len(visible))
	if m.qRun != "" {
		label += " · run " + shortRunID(m.qRun) + " only"
	}
	lines := []string{m.heading(label, true, m.width)}
	if len(visible) == 0 {
		return append(lines, styleMuted.Render("No pending questions."))
	}
	cursor := m.qCursor()
	listH := min(len(visible), max(3, l.mainH/3))
	top := min(max(cursor-listH+1, 0), max(len(visible)-listH, 0))
	for i := top; i < min(top+listH, len(visible)); i++ {
		q := visible[i]
		row := m.runLabel(str(q["run_id"])) + styleMuted.Render(" · ") + sanitizeLine(str(q["question"]))
		if i == cursor {
			lines = append(lines, styleAccent.Render("› ")+styleSelected.Render(ansi.Strip(truncate(row, m.width-2))))
		} else {
			lines = append(lines, "  "+row)
		}
	}
	q := visible[cursor]
	lines = append(lines, styleMuted.Render(strings.Repeat("─", max(m.width, 1))))
	lines = append(lines, styleTitle.Render("Run ")+m.runLabel(str(q["run_id"])))
	lines = append(lines, styleTitle.Render("Request ")+sanitizeLine(str(q["id"])))
	for _, w := range strings.Split(ansi.Wrap(cleanText(str(q["question"])), max(m.width-2, 10), ""), "\n") {
		lines = append(lines, "  "+w)
	}
	return append(lines, metadataLines(asMap(q["metadata"]))...)
}

// box draws content in a border no wider than width.
func box(title string, content []string, width int) []string {
	inner := max(width-4, 10)
	top := "┌─ " + title + " "
	if pad := inner + 2 - ansi.StringWidth(top) + 1; pad > 0 {
		top += strings.Repeat("─", pad)
	}
	out := []string{styleAccent.Render(truncate(top, inner+3) + "┐")}
	for _, line := range content {
		for _, w := range strings.Split(ansi.Wrap(line, inner, ""), "\n") {
			w = truncate(w, inner)
			out = append(out, styleAccent.Render("│ ")+w+strings.Repeat(" ", max(inner-ansi.StringWidth(w), 0))+styleAccent.Render(" │"))
		}
	}
	return append(out, styleAccent.Render("└"+strings.Repeat("─", inner+2)+"┘"))
}

func (m *Model) modalLines(l layout) []string {
	mod := m.modal
	question := strings.Split(ansi.Wrap(mod.question, max(min(m.width, 80)-4, 10), ""), "\n")
	if len(question) > 5 {
		question = append(question[:4], "…")
	}
	content := append([]string{}, question...)
	content = append(content, "")
	if len(mod.options) > 0 {
		avail := max(l.mainH-2-len(content)-3, 2)
		top := min(max(mod.cursor-avail+1, 0), max(len(mod.options)-avail, 0))
		for i := top; i < min(top+avail, len(mod.options)); i++ {
			if i == mod.cursor {
				content = append(content, styleAccent.Render("› ")+styleSelected.Render(mod.options[i].label))
			} else {
				content = append(content, "  "+mod.options[i].label)
			}
		}
	} else {
		if _, ok := mod.meta["questions"]; ok {
			content = append(content, styleMuted.Render("Reply as JSON: one string array per question."))
		}
		input := mod.input
		if limit := min(m.width, 80) - 10; ansi.StringWidth(input) > limit {
			input = ansi.TruncateLeft(input, ansi.StringWidth(input)-limit, "…")
		}
		content = append(content, styleAccent.Render("› ")+input+styleAccent.Render("▏"), styleMuted.Render(`"null" cancels the request.`))
	}
	switch {
	case mod.err != "":
		content = append(content, styleDanger.Render("✗ "+mod.err))
	case mod.busy:
		content = append(content, styleMuted.Render("Sending…"))
	}
	title := "Answer · run " + shortRunID(mod.runID) + " · request " + shortRunID(mod.requestID)
	return box(title, content, min(m.width, 80))
}

func (m *Model) stopLines() []string {
	d := m.stop
	content := []string{
		styleTitle.Render("Stop run " + d.short + "?"),
		"Task  " + d.task,
		"Agent " + d.agent + styleMuted.Render(" · ") + d.model,
		"",
		"Consequence: the agent stops; its workspace is still evaluated.",
	}
	return box("Stop run", content, min(m.width, 80))
}

// questionHints are the footer hints of the questions-related states.
func (m *Model) questionHints() []hint {
	switch {
	case m.modal != nil && len(m.modal.options) > 0:
		return []hint{{"↑↓", "choose"}, {"Enter", "submit"}, {"Esc", "cancel"}}
	case m.modal != nil:
		return []hint{{"type", "reply"}, {"Enter", "submit"}, {"Esc", "cancel"}}
	case m.stop != nil:
		return []hint{{"y", "stop run"}, {"n Esc", "cancel"}}
	}
	return []hint{{"↑↓ j k", "move"}, {"Enter", "answer"}, {"r", "this run / all"}, {"Esc", "back"}, {"?", "help"}, {"q", "quit"}}
}
