package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
)

// EventSource reads a run's stored agent events incrementally: events with a
// sequence number greater than after, oldest first, at most limit, plus the
// last sequence number read (after when nothing is new). It is called from tea
// commands only.
type EventSource interface {
	EventsAfter(runID string, after int64, limit int) ([]Record, int64, error)
}

const (
	agentHeaderLines  = 3
	agentEventCap     = 3000 // events kept in memory; older ones are dropped
	agentPageSize     = 500
	defaultLiveEvery  = 275 * time.Millisecond
	agentStatusHeight = 1
)

// eventsMsg carries one event read. gen ties it to one opening of the view and
// seq orders reads, so a late result never overwrites a newer one.
type eventsMsg struct {
	gen, seq int
	runID    string
	after    int64
	events   []Record
	last     int64
	err      error
}

// eventsPollMsg fires when it is time to read events again.
type eventsPollMsg struct{ gen int }

// agentView is the live transcript of one run.
type agentView struct {
	runID        string
	events       []Record
	dropped      int // events discarded by the memory cap
	last         int64
	gen          int
	seq, applied int
	loaded       bool
	err          string
	follow       bool
	thinking     bool
	tools        bool
	vp           viewport.Model
}

func newAgentView() agentView {
	vp := viewport.New()
	vp.SoftWrap = false
	return agentView{follow: true, vp: vp}
}

// runActive reports whether the run can still produce events.
func runActive(run Record) bool {
	switch str(run["status"]) {
	case "preparing", "running", "evaluating":
		return true
	}
	return false
}

func (m *Model) agentRun() Record {
	if i := indexOf(m.runs, m.agent.runID); i >= 0 {
		return m.runs[i]
	}
	return nil
}

// agentInterval is the event polling period: fast while the run is active.
func (m *Model) agentInterval() time.Duration {
	if runActive(m.agentRun()) {
		if m.cfg.LiveInterval > 0 {
			return m.cfg.LiveInterval
		}
		return defaultLiveEvery
	}
	return m.cfg.Interval
}

// openAgent shows the agent view for the selected run and starts reading.
func (m *Model) openAgent() tea.Cmd {
	run := m.selectedRun()
	if run == nil || m.cfg.Events == nil {
		return nil
	}
	if id := runID(run); id != m.agent.runID {
		thinking, tools := m.agent.thinking, m.agent.tools
		m.agent = newAgentView()
		m.agent.thinking, m.agent.tools = thinking, tools
		m.agent.runID = id
	}
	m.agent.follow = true
	m.focus = focusAgent
	m.agent.gen++
	m.layoutAgent()
	m.rebuildTranscript()
	return m.readEventsCmd()
}

// closeAgent leaves the view; reads still in flight are discarded.
func (m *Model) closeAgent() {
	m.agent.gen++
	m.focus = focusList
}

func (m *Model) readEventsCmd() tea.Cmd {
	m.agent.seq++
	source := m.cfg.Events
	gen, seq, id, after := m.agent.gen, m.agent.seq, m.agent.runID, m.agent.last
	return func() tea.Msg {
		events, last, err := source.EventsAfter(id, after, agentPageSize)
		return eventsMsg{gen: gen, seq: seq, runID: id, after: after, events: events, last: last, err: err}
	}
}

// applyEvents merges one read unless it is stale, then schedules the next
// read: at once when a full page came back, otherwise after the poll interval.
func (m *Model) applyEvents(msg eventsMsg) tea.Cmd {
	if msg.gen != m.agent.gen || m.focus != focusAgent || msg.runID != m.agent.runID || msg.seq <= m.agent.applied {
		return nil
	}
	m.agent.applied = msg.seq
	if msg.err != nil {
		m.agent.err = sanitizeLine(msg.err.Error())
	} else if msg.after == m.agent.last {
		m.agent.err = ""
		m.agent.loaded = true
		if len(msg.events) > 0 {
			m.agent.events = append(m.agent.events, msg.events...)
			if extra := len(m.agent.events) - agentEventCap; extra > 0 {
				m.agent.events = append([]Record(nil), m.agent.events[extra:]...)
				m.agent.dropped += extra
			}
			m.agent.last = msg.last
		}
		m.rebuildTranscript()
	}
	if msg.seq < m.agent.seq {
		return nil
	}
	if msg.err == nil && len(msg.events) >= agentPageSize {
		return m.readEventsCmd()
	}
	gen := m.agent.gen
	return tea.Tick(m.agentInterval(), func(time.Time) tea.Msg { return eventsPollMsg{gen: gen} })
}

func (m *Model) applyEventsPoll(msg eventsPollMsg) tea.Cmd {
	if msg.gen != m.agent.gen || m.focus != focusAgent {
		return nil
	}
	return m.readEventsCmd()
}

// layoutAgent sizes the transcript viewport: the panel is the full width, with
// a heading, the run header, and a status line around it.
func (m *Model) layoutAgent() {
	l := m.lay()
	if l.tooSmall {
		return
	}
	m.agent.vp.SetWidth(m.width)
	m.agent.vp.SetHeight(max(l.mainH-1-agentHeaderLines-agentStatusHeight, 1))
}

// rebuildTranscript renders the retained events into the viewport. In follow
// mode the view stays on the newest line; otherwise the scroll position holds.
func (m *Model) rebuildTranscript() {
	if m.lay().tooSmall {
		return
	}
	m.layoutAgent()
	lines := buildTranscript(m.agent.events, transcriptOpts{width: max(m.width-1, minWrapWidth), thinking: m.agent.thinking, tools: m.agent.tools})
	if m.agent.dropped > 0 {
		lines = append([]string{styleMuted.Render(fmt.Sprintf("… %d earlier events not shown", m.agent.dropped)), ""}, lines...)
	}
	for i, line := range lines {
		lines[i] = " " + line
	}
	m.agent.vp.SetContent(strings.Join(lines, "\n"))
	if m.agent.follow {
		m.agent.vp.GotoBottom()
	}
}

// handleAgentKey routes keys of the agent view. Any scroll that moves the view
// up pauses follow; End resumes it, and so does scrolling down to the end.
func (m *Model) handleAgentKey(msg tea.KeyPressMsg) {
	switch msg.String() {
	case "esc", "tab":
		m.closeAgent()
	case "t":
		m.agent.thinking = !m.agent.thinking
		m.rebuildTranscript()
	case "e":
		m.agent.tools = !m.agent.tools
		m.rebuildTranscript()
	case "end", "G":
		m.agent.follow = true
		m.agent.vp.GotoBottom()
	case "home", "g":
		m.agent.vp.GotoTop()
		m.agent.follow = m.agent.vp.AtBottom()
	default:
		before := m.agent.vp.YOffset()
		m.agent.vp, _ = m.agent.vp.Update(msg)
		switch after := m.agent.vp.YOffset(); {
		case after < before:
			m.agent.follow = false
		case after > before && m.agent.vp.AtBottom():
			m.agent.follow = true
		}
	}
}

// agentHeaderLines are exactly agentHeaderLines lines about the run.
func (m *Model) agentHeader() []string {
	run := m.agentRun()
	var lines []string
	now := m.updated
	if now.IsZero() {
		now = m.cfg.Now()
	}
	if run != nil && m.cfg.AgentHeader != nil {
		lines = m.cfg.AgentHeader(run, now, m.width, !m.cfg.NoColor)
	} else if run != nil {
		lines = []string{
			styleTitle.Render(sanitizeLine(str(run["agent"]))) + styleMuted.Render(" · "+sanitizeLine(str(run["model"]))),
			sanitizeLine(str(run["task"])) + styleMuted.Render(" · "+sanitizeLine(str(run["status"]))),
		}
	}
	out := make([]string, agentHeaderLines)
	for i := range out {
		if i < len(lines) {
			out[i] = truncate(lines[i], m.width)
		}
	}
	return out
}

func (m *Model) agentStatus() string {
	switch {
	case len(m.pendingFor(m.agent.runID)) > 0:
		q := m.pendingFor(m.agent.runID)[0]
		return styleWarn.Render("? Question pending: ") + sanitizeLine(str(q["question"])) + styleMuted.Render(" — u to answer")
	case m.agent.err != "":
		return styleDanger.Render("✗ Event read failed: "+m.agent.err) + styleMuted.Render(" (showing last events)")
	case !m.agent.loaded:
		return styleMuted.Render("Reading events…")
	case len(m.agent.events) == 0:
		return styleMuted.Render("No events yet.")
	case m.agent.follow:
		return styleMuted.Render("following · newest events stay in view")
	default:
		return styleWarn.Render("follow paused — End to resume")
	}
}

func (m *Model) agentLines(l layout) []string {
	label := "Agent"
	if run := m.agentRun(); run != nil {
		label += " · " + sanitizeLine(str(run["agent"]))
	}
	lines := []string{m.heading(label, true, m.width)}
	lines = append(lines, m.agentHeader()...)
	lines = append(lines, strings.Split(m.agent.vp.View(), "\n")...)
	return append(lines, truncate(m.agentStatus(), m.width))
}
