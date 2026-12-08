package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// LaunchBenchmark is one launchable benchmark: a stable ID and a readable label.
type LaunchBenchmark struct {
	ID, Label string
	// Models are the campaign's own models: suggested first and preselected.
	Models []string
}

// LaunchCatalog is what the launch view offers: benchmarks, suggested models and
// whether a model outside the suggestions may be typed.
type LaunchCatalog struct {
	Benchmarks       []LaunchBenchmark
	Models           []string
	AllowCustomModel bool
	// ModelsAvailable is false when the model list is only the campaigns' own
	// presets (the online catalog could not be read).
	ModelsAvailable bool
}

// LaunchState is a snapshot of the campaigns launched from this TUI.
type LaunchState struct {
	// Log holds the operator messages of launched campaigns, oldest first.
	Log []string
	// Running counts launched campaigns that have not returned yet.
	Running int
	// LoginPending counts container OAuth logins waiting for an authorization code.
	LoginPending int
	// LoginURL is the whole sign-in URL of the login waiting longest, if seen.
	LoginURL string
}

const defaultLaunchInterval = 300 * time.Millisecond

type launchStep int

const (
	stepBenchmark launchStep = iota
	stepModel
	stepConfirm
)

// launchView is the state of the launch flow (key l).
type launchView struct {
	gen     int
	loading bool
	busy    bool
	catalog LaunchCatalog
	step    launchStep
	cursor  int // benchmark row
	bench   int // chosen benchmark index
	input   string
	typed   string // the part of input typed by hand; filters the suggestions
	mcursor int    // highlighted model suggestion, -1 for none
	model   string
	err     string
	note    string
}

// codeDialog collects a container OAuth authorization code. The code lives
// only in input until it is submitted, then it is cleared.
// It opens on the URL step, where c copies the sign-in URL; Enter or a paste
// moves to the code field, where every key is text.
type codeDialog struct {
	input  string
	err    string
	typing bool // on the code field
	copied bool
}

// setClipboard copies text with OSC 52; tests replace it.
var setClipboard = tea.SetClipboard

// quitDialog asks before quitting while launched campaigns are running.
type quitDialog struct {
	running  int
	stopping bool
}

type (
	launchCatalogMsg struct {
		gen     int
		catalog LaunchCatalog
		err     error
	}
	launchResultMsg struct{ err error }
	launchStateMsg  struct{ state LaunchState }
	launchPollMsg   struct{}
	codeResultMsg   struct{ err error }
	launchesStopMsg struct{}
)

func (m *Model) launchEnabled() bool {
	return m.cfg.Launch != nil && m.cfg.LaunchCatalog != nil
}

func (m *Model) launchInterval() time.Duration {
	if m.cfg.LaunchInterval > 0 {
		return m.cfg.LaunchInterval
	}
	return defaultLaunchInterval
}

func (m *Model) openLaunch() tea.Cmd {
	m.launchGen++
	gen, load := m.launchGen, m.cfg.LaunchCatalog
	m.focus, m.help = focusLaunch, false
	m.lv = &launchView{gen: gen, loading: true, mcursor: -1}
	return tea.Batch(func() tea.Msg {
		catalog, err := load()
		return launchCatalogMsg{gen: gen, catalog: catalog, err: err}
	}, m.startLaunchPolling())
}

// startLaunchPolling begins the state poll chain unless one is running.
func (m *Model) startLaunchPolling() tea.Cmd {
	if m.cfg.LaunchState == nil || m.launchPolling {
		return nil
	}
	m.launchPolling = true
	return m.readLaunchState()
}

func (m *Model) readLaunchState() tea.Cmd {
	state := m.cfg.LaunchState
	return func() tea.Msg { return launchStateMsg{state: state()} }
}

func (m *Model) applyLaunchState(msg launchStateMsg) tea.Cmd {
	m.ls = msg.state
	if m.ls.LoginPending < m.promptedLogins {
		m.promptedLogins = m.ls.LoginPending
	}
	if m.ls.LoginPending > m.promptedLogins && m.canOpenDialog() {
		m.code = &codeDialog{}
		m.promptedLogins = m.ls.LoginPending
	}
	if m.ls.Running > 0 || m.ls.LoginPending > 0 || m.focus == focusLaunch {
		return tea.Tick(m.launchInterval(), func(time.Time) tea.Msg { return launchPollMsg{} })
	}
	m.launchPolling = false
	return nil
}

// canOpenDialog reports whether no other dialog owns the keyboard.
func (m *Model) canOpenDialog() bool {
	return m.code == nil && m.modal == nil && m.stop == nil && m.quitDlg == nil
}

func (m *Model) applyLaunchCatalog(msg launchCatalogMsg) {
	lv := m.lv
	if lv == nil || lv.gen != msg.gen {
		return
	}
	lv.loading = false
	if msg.err != nil {
		lv.err = sanitizeLine(msg.err.Error())
		return
	}
	lv.catalog = msg.catalog
	if len(msg.catalog.Benchmarks) == 0 {
		lv.err = "No benchmarks found."
	}
}

func (m *Model) applyLaunchResult(msg launchResultMsg) tea.Cmd {
	lv := m.lv
	if lv != nil {
		lv.busy = false
		if msg.err != nil {
			lv.err = sanitizeLine(msg.err.Error())
		} else {
			lv.note = "✓ Launched " + lv.chosenLabel() + " with " + sanitizeLine(lv.model) + ". Its agent view opens when the run starts."
			lv.step, lv.err, lv.input, lv.typed, lv.model, lv.mcursor = stepBenchmark, "", "", "", "", -1
		}
	}
	if msg.err != nil {
		return nil
	}
	m.launchKnown = map[string]bool{}
	for _, run := range m.runs {
		m.launchKnown[runID(run)] = true
	}
	m.launchPolling = false
	return m.startLaunchPolling()
}

func (lv *launchView) chosenLabel() string {
	if lv.bench < 0 || lv.bench >= len(lv.catalog.Benchmarks) {
		return ""
	}
	b := lv.catalog.Benchmarks[lv.bench]
	if b.Label != "" {
		return sanitizeLine(b.Label)
	}
	return sanitizeLine(b.ID)
}

// suggestions are the models matching what was typed: the chosen campaign's
// own models first, then the rest of the catalog, each once.
func (lv *launchView) suggestions() []string {
	needle := strings.ToLower(strings.TrimSpace(lv.typed))
	var out []string
	seen := map[string]bool{}
	for _, model := range append(append([]string(nil), lv.ownModels()...), lv.catalog.Models...) {
		if seen[model] {
			continue
		}
		seen[model] = true
		if needle == "" || strings.Contains(strings.ToLower(model), needle) {
			out = append(out, model)
		}
	}
	return out
}

// wrapWords wraps text to width cells at spaces only, so flags such as
// --allow-container-oauth stay whole; a word wider than width is cut.
func wrapWords(text string, width int) []string {
	width = max(width, minWrapWidth)
	var out []string
	line := ""
	for _, word := range strings.Fields(text) {
		switch {
		case line == "":
			line = word
		case ansi.StringWidth(line)+1+ansi.StringWidth(word) <= width:
			line += " " + word
		default:
			out = append(out, line)
			line = word
		}
		for ansi.StringWidth(line) > width {
			out = append(out, ansi.Truncate(line, width, ""))
			line = ansi.TruncateLeft(line, width, "")
		}
	}
	if line != "" || len(out) == 0 {
		out = append(out, line)
	}
	return out
}

// ownModels are the chosen campaign's own models.
func (lv *launchView) ownModels() []string {
	if lv.bench < 0 || lv.bench >= len(lv.catalog.Benchmarks) {
		return nil
	}
	return lv.catalog.Benchmarks[lv.bench].Models
}

func (m *Model) handleLaunchKey(msg tea.KeyPressMsg) tea.Cmd {
	lv, key := m.lv, msg.String()
	if lv == nil {
		m.focus = focusList
		return nil
	}
	if key == "esc" {
		lv.err, lv.note = "", ""
		switch {
		case lv.busy:
		case lv.step == stepConfirm:
			lv.step = stepModel
		case lv.step == stepModel:
			lv.step = stepBenchmark
		default:
			m.focus, m.lv = focusList, nil
		}
		return nil
	}
	if lv.loading || lv.busy || len(lv.catalog.Benchmarks) == 0 {
		return nil
	}
	switch lv.step {
	case stepBenchmark:
		switch key {
		case "up", "k":
			lv.cursor = max(lv.cursor-1, 0)
		case "down", "j":
			lv.cursor = min(lv.cursor+1, len(lv.catalog.Benchmarks)-1)
		case "home", "g":
			lv.cursor = 0
		case "end", "G":
			lv.cursor = len(lv.catalog.Benchmarks) - 1
		case "enter":
			lv.bench, lv.step, lv.err, lv.note = lv.cursor, stepModel, "", ""
			lv.typed, lv.input, lv.mcursor = "", "", -1
			if own := lv.ownModels(); len(own) > 0 {
				lv.input, lv.mcursor = own[0], 0
			}
		case "o":
			m.reopenCode()
		case "q":
			return m.quitCmd()
		}
	case stepModel:
		m.handleModelKey(msg)
	case stepConfirm:
		switch key {
		case "enter":
			return m.startLaunch()
		case "o":
			m.reopenCode()
		case "q":
			return m.quitCmd()
		}
	}
	return nil
}

func (m *Model) handleModelKey(msg tea.KeyPressMsg) {
	lv, key := m.lv, msg.String()
	suggestions := lv.suggestions()
	switch key {
	case "up":
		if lv.mcursor > 0 {
			lv.mcursor--
			lv.input = suggestions[lv.mcursor]
		}
	case "down":
		if lv.mcursor < len(suggestions)-1 {
			lv.mcursor++
			lv.input = suggestions[lv.mcursor]
		}
	case "enter":
		model := strings.TrimSpace(lv.input)
		if model == "" && lv.mcursor >= 0 && lv.mcursor < len(suggestions) {
			model = suggestions[lv.mcursor]
		}
		switch {
		case model == "":
			lv.err = "Type a model or choose one with ↑ ↓."
		case !lv.catalog.AllowCustomModel && !containsString(lv.catalog.Models, model):
			lv.err = "Custom models are not allowed; choose a model from the catalog"
		default:
			lv.model, lv.step, lv.err = model, stepConfirm, ""
		}
	case "backspace":
		if runes := []rune(lv.input); len(runes) > 0 {
			lv.input, lv.mcursor, lv.err = string(runes[:len(runes)-1]), -1, ""
			lv.typed = lv.input
		}
	case "ctrl+u":
		lv.input, lv.typed, lv.mcursor, lv.err = "", "", -1, ""
	default:
		if msg.Text != "" {
			lv.input, lv.mcursor, lv.err = lv.input+inlineText(msg.Text), -1, ""
			lv.typed = lv.input
		}
	}
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func (m *Model) startLaunch() tea.Cmd {
	lv := m.lv
	lv.busy, lv.err = true, ""
	launch, id, model := m.cfg.Launch, lv.catalog.Benchmarks[lv.bench].ID, lv.model
	return func() tea.Msg { return launchResultMsg{err: launch(id, model)} }
}

func (m *Model) reopenCode() {
	if m.ls.LoginPending > 0 && m.canOpenDialog() {
		m.code = &codeDialog{}
		m.promptedLogins = m.ls.LoginPending
	}
}

// handleCodeKey edits the authorization code. The text is never echoed: the
// dialog shows one dot per character.
func (m *Model) handleCodeKey(msg tea.KeyPressMsg) tea.Cmd {
	d, key := m.code, msg.String()
	if !d.typing {
		switch key {
		case "esc":
			m.code = nil
		case "enter":
			d.typing, d.err = true, ""
		case "c":
			if m.ls.LoginURL == "" {
				d.err = "No sign-in URL seen yet; check the launch log."
				return nil
			}
			d.copied, d.typing, d.err = true, true, ""
			return setClipboard(m.ls.LoginURL)
		}
		return nil
	}
	switch key {
	case "esc":
		m.code = nil
	case "enter":
		code := strings.TrimSpace(d.input)
		if code == "" {
			d.err = "Paste the authorization code first."
			return nil
		}
		d.input, m.code = "", nil
		submit := m.cfg.SubmitCode
		return func() tea.Msg { return codeResultMsg{err: submit(code)} }
	case "backspace":
		if runes := []rune(d.input); len(runes) > 0 {
			d.input, d.err = string(runes[:len(runes)-1]), ""
		}
	case "ctrl+u":
		d.input, d.err = "", ""
	default:
		if msg.Text != "" {
			d.input, d.err = d.input+inlineText(msg.Text), ""
		}
	}
	return nil
}

func (m *Model) applyCodeResult(msg codeResultMsg) {
	if msg.err != nil {
		m.setNotice("✗ Login code not sent: "+sanitizeLine(msg.err.Error()), true)
	} else {
		m.setNotice("✓ Login code sent.", false)
	}
}

// handleQuitKey answers the quit confirmation. While stopping, keys are
// ignored: the wait is bounded by the launcher.
func (m *Model) handleQuitKey(key string) tea.Cmd {
	d := m.quitDlg
	if d.stopping {
		return nil
	}
	switch key {
	case "y":
		d.stopping = true
		stop := m.cfg.StopLaunches
		return func() tea.Msg {
			stop()
			return launchesStopMsg{}
		}
	case "n", "esc":
		m.quitDlg = nil
	}
	return nil
}

func (m *Model) quitLines() []string {
	d := m.quitDlg
	if d.stopping {
		return box("Quit", []string{styleTitle.Render("Stopping…"), "Waiting for the launched campaigns to clean up their containers."}, min(m.width, 80))
	}
	noun := "campaigns are"
	if d.running == 1 {
		noun = "campaign is"
	}
	return box("Quit", []string{
		styleTitle.Render(fmt.Sprintf("%d launched %s still running.", d.running, noun)),
		"Quitting stops them; their workspaces are cleaned up before the TUI exits.",
	}, min(m.width, 80))
}

func (m *Model) codeLines() []string {
	d := m.code
	content := []string{styleTitle.Render("Sign in to the agent container")}
	tail := m.ls.Log
	if len(tail) > 4 {
		tail = tail[len(tail)-4:]
	}
	for _, line := range tail {
		content = append(content, styleMuted.Render(sanitizeLine(line)))
	}
	if !d.typing {
		hint := "c copy URL · Enter type the code · Esc later"
		if m.ls.LoginURL == "" {
			hint = "Enter type the code · Esc later"
		}
		content = append(content, "", "Copy the sign-in URL, open it in a browser and sign in.", styleAccent.Render(hint))
	} else {
		if d.copied {
			content = append(content, "", styleOK.Render("✓ URL copied. Open it in a browser and sign in."),
				styleMuted.Render("Nothing pasted? Your terminal lacks OSC 52."))
		}
		content = append(content, "", "Then paste the code from the browser here and press Enter.",
			"Code "+styleAccent.Render(strings.Repeat("•", len([]rune(d.input)))+"▏"))
	}
	if d.err != "" {
		content = append(content, styleDanger.Render(d.err))
	}
	return box("Login code", content, min(m.width, 80))
}

func (m *Model) launchHeading(label string) string { return m.heading(label, true, m.width) }

func (m *Model) launchLines(l layout) []string {
	lv := m.lv
	lines := []string{m.launchHeading("Launch a campaign")}
	switch {
	case lv == nil:
		return lines
	case lv.loading:
		lines = append(lines, styleMuted.Render("Loading the catalog…"))
	default:
		lines = append(lines, m.launchStepLines(l)...)
	}
	if lv != nil && lv.err != "" {
		for _, line := range wrapWords("✗ "+lv.err, m.width) {
			lines = append(lines, styleDanger.Render(line))
		}
	}
	if lv != nil && lv.note != "" {
		for _, line := range wrapWords(lv.note, m.width) {
			lines = append(lines, styleOK.Render(line))
		}
	}
	lines = append(lines, styleMuted.Render(strings.Repeat("─", max(m.width, 1))))
	status := "Launch log"
	if m.ls.Running > 0 {
		status += fmt.Sprintf(" · %d running", m.ls.Running)
	}
	lines = append(lines, styleTitle.Render(status))
	room := max(l.mainH-len(lines), 0)
	log := m.ls.Log
	if len(log) == 0 {
		if room > 0 {
			lines = append(lines, styleMuted.Render("Nothing launched yet."))
		}
		return lines
	}
	if len(log) > room {
		log = log[len(log)-room:]
	}
	for _, line := range log {
		lines = append(lines, truncate(sanitizeLine(line), m.width))
	}
	return lines
}

// window returns the first row to show so the cursor stays visible.
func window(cursor, total, rows int) int {
	rows = max(rows, 1)
	return min(max(cursor-rows+1, 0), max(total-rows, 0))
}

func (m *Model) launchStepLines(l layout) []string {
	lv := m.lv
	rows := max(min(l.mainH/2-4, 8), 3)
	var lines []string
	switch lv.step {
	case stepBenchmark:
		lines = append(lines, styleMuted.Render("1/3 Choose a benchmark"))
		top := window(lv.cursor, len(lv.catalog.Benchmarks), rows)
		for i := top; i < min(top+rows, len(lv.catalog.Benchmarks)); i++ {
			b := lv.catalog.Benchmarks[i]
			label := sanitizeLine(b.Label)
			if label == "" {
				label = sanitizeLine(b.ID)
			} else if sanitizeLine(b.ID) != label {
				label += styleMuted.Render("  " + sanitizeLine(b.ID))
			}
			if i == lv.cursor {
				lines = append(lines, styleAccent.Render("▸ ")+label)
			} else {
				lines = append(lines, "  "+label)
			}
		}
	case stepModel:
		hint := "2/3 Choose a model (↑ ↓) or type one"
		if !lv.catalog.AllowCustomModel {
			hint = "2/3 Choose a model (↑ ↓)"
		}
		lines = append(lines, styleMuted.Render(hint), "Model "+styleAccent.Render(sanitizeLine(lv.input)+"▏"))
		suggestions := lv.suggestions()
		top := window(lv.mcursor, len(suggestions), rows-1)
		for i := top; i < min(top+rows-1, len(suggestions)); i++ {
			if i == lv.mcursor {
				lines = append(lines, styleAccent.Render("▸ ")+sanitizeLine(suggestions[i]))
			} else {
				lines = append(lines, "  "+sanitizeLine(suggestions[i]))
			}
		}
		if len(suggestions) == 0 {
			lines = append(lines, styleMuted.Render("No catalog model matches."))
		}
		if !lv.catalog.ModelsAvailable {
			lines = append(lines, styleWarn.Render("Online model list unavailable; showing the campaign's own models."))
		}
	case stepConfirm:
		lines = append(lines, styleMuted.Render("3/3 Confirm"),
			"Benchmark "+styleTitle.Render(lv.chosenLabel()),
			"Model     "+styleTitle.Render(sanitizeLine(lv.model)),
		)
		if lv.busy {
			lines = append(lines, styleMuted.Render("Starting…"))
		} else {
			for _, line := range wrapWords("Enter starts the campaign here; it uses your configured credentials and may incur cost.", m.width) {
				lines = append(lines, styleMuted.Render(line))
			}
		}
	}
	return lines
}

func (m *Model) launchHints() []hint {
	lv := m.lv
	var hints []hint
	switch {
	case lv == nil || lv.loading || lv.busy:
		return []hint{{"Esc", "back"}}
	case lv.step == stepBenchmark:
		hints = []hint{{"↑↓", "choose"}, {"Enter", "next"}}
	case lv.step == stepModel:
		return []hint{{"↑↓", "suggestions"}, {"type", "model"}, {"Enter", "next"}, {"Esc", "back"}}
	default:
		hints = []hint{{"Enter", "launch"}}
	}
	if m.ls.LoginPending > 0 {
		hints = append(hints, hint{"o", "login code"})
	}
	return append(hints, hint{"Esc", "back"}, hint{"q", "quit"})
}

// followLaunchedRun opens the agent view of the first run that appeared after
// a launch once it is running, so the agent's work shows as it happens. It
// waits while a dialog is open and only takes over the launch view or the list.
func (m *Model) followLaunchedRun() tea.Cmd {
	if m.launchKnown == nil || !m.canOpenDialog() || (m.focus != focusLaunch && m.focus != focusList) {
		return nil
	}
	for _, run := range m.runs {
		id := runID(run)
		if m.launchKnown[id] || str(run["status"]) != "running" {
			continue
		}
		m.launchKnown = nil
		m.filter, m.selectedID = "", id
		m.rebuild()
		return m.openAgent()
	}
	return nil
}
