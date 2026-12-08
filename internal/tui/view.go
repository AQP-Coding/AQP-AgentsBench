package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	logoCols      = 16
	logoColsLarge = 28
)

type layout struct {
	tooSmall       bool
	wide           bool
	logo           bool
	headerH, mainH int
	listW, detailW int
	logoCells      []string
}

// logoCache holds rendered logos by cell width; they are static for the process.
var logoCache = map[int][]string{}

// headerLogo renders the logo at cols cells (cached).
func headerLogo(cols int) []string {
	if cells, ok := logoCache[cols]; ok {
		return cells
	}
	cells, _ := logoLines(cols)
	logoCache[cols] = cells
	return cells
}

// logoWidth picks a larger logo when the terminal has room for it.
func logoWidth(width, height int) int {
	if width >= 120 && height >= 44 {
		return logoColsLarge
	}
	return logoCols
}

// lay derives the layout from the terminal size. Wide terminals show the list
// and the detail side by side; narrower ones show one panel at a time.
func (m *Model) lay() layout {
	l := layout{}
	if m.width < minWidth || m.height < minHeight {
		l.tooSmall = true
		return l
	}
	l.wide = m.width >= wideWidth
	l.headerH = 1
	if cells := headerLogo(logoWidth(m.width, m.height)); !m.cfg.NoColor && m.width >= 80 && m.height >= 32 && len(cells) > 0 {
		l.logo, l.logoCells, l.headerH = true, cells, len(cells)
	}
	l.mainH = m.height - l.headerH - footerHeight
	if l.wide {
		l.listW = max(48, m.width*45/100)
		l.detailW = m.width - l.listW - 1
	} else {
		l.listW, l.detailW = m.width, m.width
	}
	return l
}

// relayout resizes the detail viewport after a size change.
func (m *Model) relayout() {
	l := m.lay()
	if l.tooSmall {
		return
	}
	m.detail.SetWidth(l.detailW)
	m.detail.SetHeight(max(l.mainH-1, 1))
	m.refreshDetail()
}

// refreshDetail re-renders the selected run into the viewport when its
// content or the panel width changed, keeping the scroll position for the same
// run and resetting it when the selection moves.
func (m *Model) refreshDetail() {
	l := m.lay()
	if l.tooSmall {
		return
	}
	run := m.selectedRun()
	content := ""
	id := ""
	if run == nil {
		content = styleMuted.Render("Select a run to see its report.")
	} else {
		id = runID(run)
		if m.cfg.RenderRun != nil {
			// One-column gutter after the divider; the report has its own heading.
			content = indentLines(m.cfg.RenderRun(run, max(l.detailW-2, 10), !m.cfg.NoColor), " ")
		} else {
			content = fmt.Sprintf("Run %s\n%s · %s", cleanText(id), cleanText(str(run["task"])), cleanText(str(run["status"])))
		}
	}
	content = strings.TrimRight(content, "\n")
	if id == m.detailID && l.detailW == m.detailWidth && content == m.detailSource {
		return
	}
	m.detail.SetWidth(l.detailW)
	m.detail.SetHeight(max(l.mainH-1, 1))
	m.detail.SetContent(content)
	if id != m.detailID {
		m.detail.GotoTop()
	}
	m.detailID, m.detailWidth, m.detailSource = id, l.detailW, content
}

func str(v any) string { s, _ := v.(string); return s }

// View renders the current state; it never reads the store.
func (m *Model) View() tea.View {
	var content string
	if m.width == 0 || m.height == 0 {
		content = ""
	} else {
		content = m.frame()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.WindowTitle = "aqp-bench"
	return v
}

func (m *Model) frame() string {
	l := m.lay()
	if l.tooSmall {
		msg := fmt.Sprintf("Terminal too small (%dx%d). Need at least %dx%d.\nResize, or press q to quit.", m.width, m.height, minWidth, minHeight)
		if m.quitDlg != nil {
			msg = ansi.Strip(strings.Join(m.quitLines(), "\n"))
		}
		return clampBlock(strings.Split(msg, "\n"), m.width, m.height)
	}
	lines := m.headerLines(l)
	main := m.mainLines(l)
	lines = append(lines, fit(main, m.width, l.mainH)...)
	lines = append(lines, m.footerLines()...)
	return clampBlock(lines, m.width, m.height)
}

func (m *Model) headerLines(l layout) []string {
	title := styleAccent.Render("AQP-AgentsBench")
	dir := styleMuted.Render(sanitizeLine(m.cfg.Artifacts))
	updated := "waiting for first read"
	if !m.updated.IsZero() {
		updated = "updated " + m.updated.Format("15:04:05")
	}
	updated = styleMuted.Render(updated)
	if !l.logo {
		return []string{truncate(title+styleMuted.Render("  ·  ")+dir+styleMuted.Render("  ·  ")+updated, m.width)}
	}
	info := []string{"", title, dir, updated}
	lines := make([]string, len(l.logoCells))
	for i, cells := range l.logoCells {
		extra := ""
		if i < len(info) {
			extra = info[i]
		}
		lines[i] = truncate(cells+"  "+extra, m.width)
	}
	return lines
}

func (m *Model) footerLines() []string {
	var status string
	switch {
	case m.filtering:
		status = styleAccent.Render("/ ") + m.filter + styleAccent.Render("▏")
	case m.notice != "":
		style := styleOK
		if m.noticeErr {
			style = styleDanger
		}
		status = style.Render(m.notice)
	case m.readErr != "":
		status = styleDanger.Render("✗ Store read failed: "+m.readErr) + styleMuted.Render(" (showing last data)")
	default:
		status = styleMuted.Render(fmt.Sprintf("%d of %d runs", len(m.visible), len(m.runs)))
		if m.filter != "" {
			status += styleMuted.Render(" · filter: ") + m.filter
		}
		if badge := m.questionBadge(); badge != "" {
			status += styleMuted.Render(" · ") + styleWarn.Render("? "+badge)
		}
		if m.ls.Running > 0 {
			status += styleMuted.Render(" · ") + styleAccent.Render(fmt.Sprintf("▶ %d launched running", m.ls.Running))
		}
		if m.ls.LoginPending > 0 {
			status += styleMuted.Render(" · ") + styleWarn.Render("login code needed")
		}
	}
	return []string{truncate(status, m.width), truncate(m.keyHints(), m.width)}
}

type hint struct{ key, label string }

func (m *Model) keyHints() string {
	var hints []hint
	switch {
	case m.quitDlg != nil:
		if m.quitDlg.stopping {
			hints = []hint{{"…", "stopping"}}
		} else {
			hints = []hint{{"y", "stop and quit"}, {"n Esc", "back"}}
		}
	case m.code != nil && !m.code.typing:
		hints = []hint{{"c", "copy URL"}, {"Enter", "type code"}, {"Esc", "later"}}
	case m.code != nil:
		hints = []hint{{"type", "code"}, {"Enter", "send"}, {"Esc", "later"}}
	case m.modal != nil || m.stop != nil:
		hints = m.questionHints()
	case m.filtering:
		hints = []hint{{"type", "filter"}, {"Enter", "keep"}, {"Esc", "clear"}, {"Ctrl+C", "quit"}}
	case m.help:
		hints = []hint{{"?", "close help"}, {"q", "quit"}}
	case m.focus == focusQuestions:
		hints = m.questionHints()
	case m.focus == focusLaunch:
		hints = m.launchHints()
	case m.focus == focusAgent:
		hints = []hint{{"↑↓", "scroll"}, {"End", "follow"}, {"t", "thinking"}, {"e", "tools"}}
		if len(m.pendingFor(m.agent.runID)) > 0 {
			hints = append(hints, hint{"u", "answer"})
		}
		if run := m.agentRun(); run != nil && canStop(run) {
			hints = append(hints, hint{"x", "stop"})
		}
		hints = append(hints, hint{"Esc", "back"}, hint{"?", "help"}, hint{"q", "quit"})
	case m.focus == focusDetail:
		hints = []hint{{"↑↓ j k", "scroll"}, {"PgUp PgDn", "page"}, {"a", "agent"}}
		hints = append(hints, m.listActionHints()...)
		hints = append(hints, hint{"Esc", "back"}, hint{"?", "help"}, hint{"q", "quit"})
	default:
		hints = []hint{{"↑↓ j k", "move"}, {"Enter", "report"}, {"a", "agent"}}
		hints = append(hints, m.listActionHints()...)
		hints = append(hints, hint{"/", "filter"}, hint{"Tab", "panel"}, hint{"?", "help"}, hint{"q", "quit"})
	}
	parts := make([]string, len(hints))
	for i, h := range hints {
		parts[i] = styleKey.Render(h.key) + " " + styleMuted.Render(h.label)
	}
	return strings.Join(parts, styleMuted.Render(" · "))
}

// listActionHints lists u (questions) and x (stop) only where they apply.
func (m *Model) listActionHints() []hint {
	var hints []hint
	if m.launchEnabled() {
		hints = append(hints, hint{"l", "launch"})
	}
	if m.ls.LoginPending > 0 {
		hints = append(hints, hint{"o", "login code"})
	}
	if len(m.questions) > 0 {
		hints = append(hints, hint{"u", "questions"})
	}
	if run := m.selectedRun(); run != nil && canStop(run) {
		hints = append(hints, hint{"x", "stop"})
	}
	return hints
}

func (m *Model) mainLines(l layout) []string {
	switch {
	case m.quitDlg != nil:
		return m.quitLines()
	case m.code != nil:
		return m.codeLines()
	case m.modal != nil:
		return m.modalLines(l)
	case m.stop != nil:
		return m.stopLines()
	}
	if m.help {
		return helpLines()
	}
	if m.focus == focusQuestions {
		return m.questionLines(l)
	}
	if m.focus == focusLaunch {
		return m.launchLines(l)
	}
	if m.focus == focusAgent {
		return m.agentLines(l)
	}
	if !l.wide {
		if m.focus == focusDetail {
			return m.detailLines(l)
		}
		return m.listLines(l)
	}
	left, right := fit(m.listLines(l), l.listW, l.mainH), fit(m.detailLines(l), l.detailW, l.mainH)
	divider := styleMuted.Render("│")
	out := make([]string, l.mainH)
	for i := range out {
		out[i] = left[i] + divider + right[i]
	}
	return out
}

func helpLines() []string {
	rows := [][2]string{
		{"↑ ↓ / j k", "move in the list, or scroll the report"},
		{"PgUp PgDn", "page through the list or report"},
		{"g G / Home End", "first or last run"},
		{"Enter", "open the selected run's report"},
		{"a", "open the live agent view of the selected run"},
		{"u", "questions view; in the agent view, answer the run's question"},
		{"x", "stop the selected run (preparing or running only)"},
		{"l", "launch a campaign: benchmark, model, confirm (when enabled)"},
		{"o", "enter the container login code when one is awaited"},
		{"r", "questions view: this run only / all runs"},
		{"t  e", "agent view: show or hide thinking, tool details"},
		{"End  G", "agent view: follow new events (any scroll up pauses)"},
		{"Esc", "back to the list; clear the filter"},
		{"Tab", "switch between list and report"},
		{"/", "filter by task, agent, model or status"},
		{"?", "show or hide this help"},
		{"q  Ctrl+C", "quit (asks first while launched campaigns run)"},
	}
	lines := []string{styleTitle.Render("Keys")}
	for _, r := range rows {
		lines = append(lines, "  "+styleKey.Render(fmt.Sprintf("%-16s", r[0]))+" "+r[1])
	}
	return lines
}

func (m *Model) heading(label string, focused bool, width int) string {
	style := styleMuted
	if focused {
		style = styleAccent
	}
	return truncate(style.Render(label), width)
}

func (m *Model) listLines(l layout) []string {
	focused := m.focus == focusList
	label := fmt.Sprintf("Runs (%d)", len(m.visible))
	if m.filter != "" {
		label += " · filter: " + m.filter
	}
	lines := []string{m.heading(label, focused || !l.wide, l.listW)}
	if len(m.visible) == 0 {
		switch {
		case m.filter != "":
			lines = append(lines, styleMuted.Render("No run matches the filter. Esc clears it."))
		case m.updated.IsZero() && m.readErr == "":
			lines = append(lines, styleMuted.Render("Reading runs…"))
		default:
			lines = append(lines, styleMuted.Render("No runs yet. Start one with aqp-bench run <manifest> or aqp-bench demo."))
		}
		return lines
	}
	tableW := max(l.listW-2, 10)
	var table []string
	if m.cfg.RunTable != nil {
		table = m.cfg.RunTable(m.visible, tableW, !m.cfg.NoColor)
	}
	chrome := 4 // top border, header, separator, bottom border
	if len(table) != len(m.visible)+chrome {
		// Wrapped or missing table: plain rows keep one line per run.
		table = plainTable(m.visible)
		chrome = 0
	}
	rows := table
	var head, tail []string
	if chrome > 0 {
		head, rows, tail = table[:3], table[3:3+len(m.visible)], table[len(table)-1:]
	}
	avail := max(l.mainH-1-len(head)-len(tail), 1)
	cursor := max(m.cursor(), 0)
	if cursor < m.listTop {
		m.listTop = cursor
	}
	if cursor >= m.listTop+avail {
		m.listTop = cursor - avail + 1
	}
	m.listTop = min(max(m.listTop, 0), max(len(rows)-avail, 0))
	for _, line := range head {
		lines = append(lines, "  "+line)
	}
	for i := m.listTop; i < min(m.listTop+avail, len(rows)); i++ {
		if i == cursor {
			lines = append(lines, styleAccent.Render("› ")+styleSelected.Render(ansi.Strip(rows[i])))
		} else {
			lines = append(lines, "  "+rows[i])
		}
	}
	for _, line := range tail {
		lines = append(lines, "  "+line)
	}
	return lines
}

func plainTable(runs []Record) []string {
	lines := make([]string, len(runs))
	for i, run := range runs {
		id := cleanText(str(run["id"]))
		if len(id) > 8 {
			id = id[:8]
		}
		lines[i] = fmt.Sprintf("%s  %s  %s  %s", id, cleanText(str(run["status"])), cleanText(str(run["task"])), cleanText(str(run["agent"])))
	}
	return lines
}

func (m *Model) detailLines(l layout) []string {
	label := "Report"
	if m.detailID != "" {
		if m.detail.TotalLineCount() > m.detail.VisibleLineCount() {
			label += fmt.Sprintf(" · %d%%", int(m.detail.ScrollPercent()*100))
		}
	}
	lines := []string{m.heading(label, m.focus == focusDetail || !l.wide, l.detailW)}
	return append(lines, strings.Split(m.detail.View(), "\n")...)
}

// truncate shortens a styled line to width cells.
func truncate(line string, width int) string { return ansi.Truncate(line, width, "…") }

// fit truncates each line to width, pads it to exactly width cells and pads the
// block to height rows.
func fit(lines []string, width, height int) []string {
	out := make([]string, height)
	for i := range out {
		line := ""
		if i < len(lines) {
			line = truncate(lines[i], width)
		}
		if gap := width - lipgloss.Width(line); gap > 0 {
			line += strings.Repeat(" ", gap)
		}
		out[i] = line
	}
	return out
}

// clampBlock joins lines, dropping any beyond height and truncating to width.
func clampBlock(lines []string, width, height int) string {
	if len(lines) > height {
		lines = lines[:height]
	}
	for i, line := range lines {
		lines[i] = truncate(line, width)
	}
	return strings.Join(lines, "\n")
}

// indentLines prefixes every line of text.
func indentLines(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	return strings.Join(lines, "\n")
}
