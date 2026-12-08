// Package tui is the Bubble Tea terminal UI of aqp-bench. It reads runs through
// a Source (the SQLite store, opened directly) and renders them with callbacks
// supplied by package bench, so the TUI shows exactly what `aqp-bench show` and
// `aqp-bench list` print. The package does not import bench (bench starts the
// TUI), which is why rendering is injected through Config.
package tui

import (
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Record is one stored run, the same JSON object shape package bench uses.
type Record = map[string]any

// Source lists retained runs, newest first. It is called from tea commands
// only, never from Update or View.
type Source interface {
	List() ([]Record, error)
}

// Config wires the TUI to its data and renderers. Only Source is required.
type Config struct {
	Source    Source
	Artifacts string
	// RunTable renders runs as table lines: top border, header, separator,
	// one line per run, bottom border, fitted to width. Nil uses a plain list.
	RunTable func(runs []Record, width int, color bool) []string
	// RenderRun renders the readable report of one run fitted to width.
	RenderRun func(run Record, width int, color bool) string
	// Events reads a run's agent events for the agent view; nil disables it.
	Events EventSource
	// AgentHeader renders the agent view header for a run (up to three lines:
	// agent and model, task, trial and status, agent time and tokens) fitted to
	// width at the given time. Nil uses a plain header.
	AgentHeader func(run Record, now time.Time, width int, color bool) []string
	// Questions lists pending human questions of all runs, oldest first; read
	// together with the runs. Nil disables the questions view.
	Questions func() ([]Record, error)
	// Answer validates and records a reply to a pending question; a non-nil
	// error is shown in the dialog. Nil disables answering.
	Answer func(runID, requestID, reply string) error
	// Stop requests a stop of a running run; a non-nil error is shown. Nil
	// disables stopping.
	Stop func(runID string) error
	// LaunchCatalog lists the benchmarks and models the launch view offers and
	// Launch validates and starts one campaign in the background, returning an
	// error (shown in the view) when it cannot start. Nil on either disables
	// launching and hides key l.
	LaunchCatalog func() (LaunchCatalog, error)
	Launch        func(benchmarkID, model string) error
	// LaunchState snapshots the launched campaigns (log, running count, logins
	// waiting for a code); polled while any is running or the launch view is open.
	LaunchState func() LaunchState
	// SubmitCode hands a container OAuth authorization code to the login that
	// waits for it. The TUI never keeps the code after calling it.
	SubmitCode func(code string) error
	// StopLaunches cancels the launched campaigns and blocks until they have
	// returned (bounded by the callee); quitting with campaigns running calls it.
	StopLaunches   func()
	LaunchInterval time.Duration // launch state polling period; default 300ms
	Interval       time.Duration // store polling period and idle event polling; default 1s
	LiveInterval   time.Duration // event polling while the run is active; default 275ms
	NoColor        bool          // NO_COLOR: no colors and no logo
	Now            func() time.Time
}

type focusPane int

const (
	focusList focusPane = iota
	focusDetail
	focusAgent
	focusQuestions
	focusLaunch
)

const (
	minWidth, minHeight = 50, 12
	wideWidth           = 100
	footerHeight        = 2
	defaultInterval     = time.Second
)

// readMsg carries one store read. seq orders reads so a slow older read never
// overwrites a newer one.
type readMsg struct {
	seq  int
	runs []Record
	// questions are the pending questions read with the runs; qerr is a
	// failed question read.
	questions []Record
	qerr      error
	err       error
	at        time.Time
}

// pollMsg fires when it is time to read the store again.
type pollMsg struct{}

// Model is the Bubble Tea model. Extension points for later slices: add a new
// focusPane (agent events, question prompt, launch form) and route its keys in
// handleKey; add data to readMsg-style messages with their own sequence number.
type Model struct {
	cfg           Config
	width, height int

	runs    []Record
	visible []Record
	// selectedID tracks the selection by run ID so refreshes that reorder
	// rows keep it on the same run.
	selectedID string
	listTop    int

	focus     focusPane
	filter    string
	filtering bool
	help      bool
	quit      bool

	agent        agentView
	detail       viewport.Model
	detailID     string
	detailWidth  int
	detailSource string

	seq, applied int
	readErr      string
	updated      time.Time

	questions []Record
	qRun      string // questions view narrowed to this run, or all
	qSel      string
	qIdx      int
	modal     *answerModal
	stop      *stopDialog
	notice    string
	noticeErr bool

	lv             *launchView
	ls             LaunchState
	code           *codeDialog
	quitDlg        *quitDialog
	launchGen      int
	launchPolling  bool
	promptedLogins int
	// launchKnown holds the run IDs seen when a launch succeeded; the first new
	// run that reaches "running" opens its agent view. Nil: not following.
	launchKnown map[string]bool
}

// New creates the model; the first read starts from Init.
func New(cfg Config) *Model {
	if cfg.Interval <= 0 {
		cfg.Interval = defaultInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	vp := viewport.New()
	vp.SoftWrap = false
	return &Model{cfg: cfg, detail: vp, agent: newAgentView()}
}

// Init starts the first store read.
func (m *Model) Init() tea.Cmd {
	m.seq++
	return m.readCmd(m.seq)
}

// readCmd reads the store off the update path, so a slow or failing read never
// blocks input.
func (m *Model) readCmd(seq int) tea.Cmd {
	source, now, questions := m.cfg.Source, m.cfg.Now, m.cfg.Questions
	return func() tea.Msg {
		runs, err := source.List()
		msg := readMsg{seq: seq, runs: runs, err: err, at: now()}
		if questions != nil {
			msg.questions, msg.qerr = questions()
		}
		return msg
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.relayout()
		m.rebuildTranscript()
	case readMsg:
		return m, m.applyRead(msg)
	case pollMsg:
		m.seq++
		return m, m.readCmd(m.seq)
	case eventsMsg:
		return m, m.applyEvents(msg)
	case eventsPollMsg:
		return m, m.applyEventsPoll(msg)
	case answerResultMsg:
		return m, m.applyAnswer(msg)
	case stopResultMsg:
		return m, m.applyStop(msg)
	case launchCatalogMsg:
		m.applyLaunchCatalog(msg)
	case launchResultMsg:
		return m, m.applyLaunchResult(msg)
	case launchStateMsg:
		return m, m.applyLaunchState(msg)
	case launchPollMsg:
		return m, m.readLaunchState()
	case codeResultMsg:
		m.applyCodeResult(msg)
	case launchesStopMsg:
		m.quit = true
		return m, tea.Quit
	case tea.PasteMsg:
		if m.code != nil {
			m.code.input, m.code.err, m.code.typing = m.code.input+inlineText(msg.Content), "", true
		} else if m.lv != nil && m.focus == focusLaunch && m.lv.step == stepModel && !m.lv.busy {
			m.lv.input, m.lv.mcursor, m.lv.err = m.lv.input+inlineText(msg.Content), -1, ""
			m.lv.typed = m.lv.input
		} else if m.modal != nil {
			if !m.modal.busy && len(m.modal.options) == 0 {
				m.modal.input, m.modal.err = m.modal.input+inlineText(msg.Content), ""
			}
		} else if m.filtering {
			m.setFilter(m.filter + inlineText(msg.Content))
		}
	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	}
	return m, nil
}

// applyRead merges a read result unless a newer read already arrived, then
// schedules the next poll only after the latest read finished, so reads never
// pile up.
func (m *Model) applyRead(msg readMsg) tea.Cmd {
	if msg.seq <= m.applied {
		return nil
	}
	m.applied = msg.seq
	if msg.seq > m.seq {
		m.seq = msg.seq
	}
	switch {
	case msg.err != nil:
		m.readErr = sanitizeLine(msg.err.Error())
	default:
		m.readErr = ""
		m.runs = msg.runs
		m.updated = msg.at
		m.rebuild()
		if cmd := m.followLaunchedRun(); cmd != nil {
			return tea.Batch(cmd, m.pollAfterRead(msg))
		}
	}
	if msg.qerr != nil {
		if msg.err == nil {
			m.readErr = sanitizeLine(msg.qerr.Error())
		}
	} else if msg.err == nil || msg.questions != nil {
		m.questions = msg.questions
		m.selectQuestion(m.qCursor())
	}
	return m.pollAfterRead(msg)
}

// pollAfterRead schedules the next store read unless a newer one is pending.
func (m *Model) pollAfterRead(msg readMsg) tea.Cmd {
	if msg.seq < m.seq {
		return nil
	}
	return tea.Tick(m.cfg.Interval, func(time.Time) tea.Msg { return pollMsg{} })
}

// rebuild recomputes the filtered rows and restores the selection by ID. A
// selection that vanished moves to the nearest row.
func (m *Model) rebuild() {
	previous := m.cursor()
	m.visible = m.visible[:0:0]
	terms := strings.Fields(strings.ToLower(m.filter))
	for _, run := range m.runs {
		if matches(run, terms) {
			m.visible = append(m.visible, run)
		}
	}
	index := indexOf(m.visible, m.selectedID)
	if index < 0 {
		index = min(max(previous, 0), len(m.visible)-1)
	}
	m.selectRow(index)
	m.refreshDetail()
}

func matches(run Record, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	var haystack strings.Builder
	for _, field := range []string{"task", "agent", "model", "status", "id"} {
		s, _ := run[field].(string)
		haystack.WriteString(strings.ToLower(cleanText(s)))
		haystack.WriteByte(' ')
		if field == "status" {
			haystack.WriteString(strings.ToLower(strings.ReplaceAll(cleanText(s), "_", " ")))
			haystack.WriteByte(' ')
		}
	}
	for _, term := range terms {
		if !strings.Contains(haystack.String(), term) {
			return false
		}
	}
	return true
}

func indexOf(runs []Record, id string) int {
	for i, run := range runs {
		if runID(run) == id {
			return i
		}
	}
	return -1
}

func runID(run Record) string {
	id, _ := run["id"].(string)
	return id
}

func (m *Model) visibleIDs() []string {
	ids := make([]string, len(m.visible))
	for i, run := range m.visible {
		ids[i] = runID(run)
	}
	return ids
}

// cursor is the index of the selected run in the visible rows, or -1.
func (m *Model) cursor() int { return indexOf(m.visible, m.selectedID) }

func (m *Model) selectRow(index int) {
	if len(m.visible) == 0 {
		m.selectedID = ""
		return
	}
	index = min(max(index, 0), len(m.visible)-1)
	m.selectedID = runID(m.visible[index])
}

func (m *Model) setFilter(value string) {
	m.filter = value
	m.rebuild()
}

func (m *Model) selectedRun() Record {
	if i := m.cursor(); i >= 0 {
		return m.visible[i]
	}
	return nil
}

func (m *Model) move(delta int) {
	if len(m.visible) == 0 {
		return
	}
	m.selectRow(max(m.cursor(), 0) + delta)
	m.refreshDetail()
}

func (m *Model) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if m.quitDlg != nil {
		return m.handleQuitKey(key)
	}
	if key == "ctrl+c" {
		return m.quitCmd()
	}
	if m.lay().tooSmall {
		if key == "q" {
			return m.quitCmd()
		}
		return nil
	}
	m.notice = ""
	// A dialog owns the keyboard: no global shortcut fires while it is open.
	if m.code != nil {
		return m.handleCodeKey(msg)
	}
	if m.modal != nil {
		return m.handleModalKey(msg)
	}
	if m.stop != nil {
		return m.handleStopKey(key)
	}
	if m.filtering {
		m.handleFilterKey(msg)
		return nil
	}
	if m.focus == focusLaunch && !m.help {
		return m.handleLaunchKey(msg)
	}
	switch key {
	case "q":
		return m.quitCmd()
	case "?":
		m.help = !m.help
		return nil
	}
	if m.help {
		if key == "esc" {
			m.help = false
		}
		return nil
	}
	switch m.focus {
	case focusAgent:
		switch key {
		case "u":
			if pending := m.pendingFor(m.agent.runID); len(pending) > 0 {
				m.openModal(pending[0])
			}
		case "x":
			m.openStop(m.agentRun())
		default:
			m.handleAgentKey(msg)
		}
		return nil
	case focusQuestions:
		return m.handleQuestionsKey(key)
	}
	switch key {
	case "u":
		m.openQuestions()
	case "x":
		m.openStop(m.selectedRun())
	case "a":
		return m.openAgent()
	case "l":
		if m.launchEnabled() {
			return m.openLaunch()
		}
	case "o":
		m.reopenCode()
	case "/":
		m.focus, m.filtering = focusList, true
	case "tab":
		m.toggleFocus()
	case "enter":
		if m.selectedRun() != nil {
			m.focus = focusDetail
		}
	case "esc":
		switch {
		case m.focus == focusDetail:
			m.focus = focusList
		case m.filter != "":
			m.setFilter("")
		}
	default:
		if m.focus == focusDetail {
			m.detail, _ = m.detail.Update(msg)
			return nil
		}
		m.handleListKey(key)
	}
	return nil
}

func (m *Model) quitCmd() tea.Cmd {
	if m.ls.Running > 0 && m.cfg.StopLaunches != nil {
		m.quitDlg = &quitDialog{running: m.ls.Running}
		return nil
	}
	m.quit = true
	return tea.Quit
}

func (m *Model) toggleFocus() {
	if m.focus == focusList && m.selectedRun() != nil {
		m.focus = focusDetail
	} else {
		m.focus = focusList
	}
}

func (m *Model) handleListKey(key string) {
	page := max(m.lay().mainH-6, 1)
	switch key {
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-page)
	case "pgdown":
		m.move(page)
	case "home", "g":
		m.move(-len(m.visible))
	case "end", "G":
		m.move(len(m.visible))
	}
}

// handleFilterKey routes every printable key to the filter text, so shortcuts
// like q, j, k and ? never fire while typing.
func (m *Model) handleFilterKey(msg tea.KeyPressMsg) {
	switch key := msg.String(); key {
	case "esc":
		m.filtering = false
		m.setFilter("")
	case "enter":
		m.filtering = false
	case "backspace":
		if runes := []rune(m.filter); len(runes) > 0 {
			m.setFilter(string(runes[:len(runes)-1]))
		}
	case "ctrl+u":
		m.setFilter("")
	case "up":
		m.move(-1)
	case "down":
		m.move(1)
	default:
		if msg.Text != "" {
			m.setFilter(m.filter + inlineText(msg.Text))
		}
	}
}

// cleanText removes terminal control sequences and control characters from
// untrusted stored text before display.
func cleanText(value string) string {
	value = ansi.Strip(value)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, value)
}

// sanitizeLine is cleanText on a single line.
func sanitizeLine(value string) string {
	return strings.Join(strings.Fields(cleanText(value)), " ")
}

// inlineText is cleanText with line breaks flattened, for text typed or pasted
// into the one-line filter (spaces stay).
func inlineText(value string) string {
	return strings.NewReplacer("\r", "", "\n", " ", "\t", " ").Replace(cleanText(value))
}
