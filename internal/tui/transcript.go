package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// The transcript turns stored agent events into display lines. Event shapes
// are documented in internal/bench/adapter_events.go:
//
//	message     {text, partial?}
//	thinking    {text, partial?}
//	tool_call   {tool_id, name, input}
//	tool_result {tool_id, status: ok|error, output}
//	agent_start / agent_end, agent_usage (ignored here)
//
// Events carry agent_id and parent_id; a sub-agent is drawn indented under its
// parent. Everything is rebuilt from the retained events on each change, so
// pairing and de-duplication never depend on incremental state.

const (
	toolOutputLines = 3 // collapsed tool output height
	minWrapWidth    = 10
)

type transcriptOpts struct {
	width    int
	thinking bool // thinking expanded
	tools    bool // tool input and output expanded
}

type blockKind int

const (
	blockMessage blockKind = iota
	blockThinking
	blockTool
	blockOrphanResult
	blockMarker
	blockOther
)

type toolResult struct {
	status, output string
	truncated      bool
}

type block struct {
	kind      blockKind
	agent     string
	text      string // message, thinking, marker, other
	id        string
	name      string
	input     string
	truncated bool
	result    *toolResult
}

// buildBlocks groups events into blocks: consecutive partial fragments of one
// agent and kind are joined, a final message equal to its streamed fragments
// is dropped, and a tool_result joins its tool_call by tool_id.
func buildBlocks(events []Record) ([]*block, map[string]string) {
	var blocks []*block
	parents := map[string]string{}
	open := map[string]*block{}       // agent -> block still receiving partials
	streamed := map[string][]*block{} // agent+kind -> partial blocks since the last final
	calls := map[string]*block{}
	for _, event := range events {
		kind := str(event["type"])
		agent := str(event["agent_id"])
		if agent == "" {
			agent = "main"
		}
		if parent := str(event["parent_id"]); parent != "" && parent != agent {
			parents[agent] = parent
		}
		switch kind {
		case "message", "thinking":
			bk := blockMessage
			if kind == "thinking" {
				bk = blockThinking
			}
			text := cleanText(str(event["text"]))
			streamKey := agent + "\x00" + kind
			if partial, _ := event["partial"].(bool); partial {
				if cur := open[agent]; cur != nil && cur.kind == bk {
					cur.text += text
					continue
				}
				cur := &block{kind: bk, agent: agent, text: text}
				open[agent] = cur
				streamed[streamKey] = append(streamed[streamKey], cur)
				blocks = append(blocks, cur)
				continue
			}
			delete(open, agent)
			fragments := streamed[streamKey]
			delete(streamed, streamKey)
			if strings.TrimSpace(text) == "" || repeatsFragments(text, fragments) {
				continue
			}
			blocks = append(blocks, &block{kind: bk, agent: agent, text: text})
			continue
		}
		delete(open, agent)
		switch kind {
		case "tool_call":
			id := str(event["tool_id"])
			if _, seen := calls[id]; seen && id != "" {
				continue
			}
			b := &block{kind: blockTool, agent: agent, id: id, name: sanitizeLine(str(event["name"])),
				input: cleanText(str(event["input"])), truncated: event["truncated"] == true}
			if id != "" {
				calls[id] = b
			}
			blocks = append(blocks, b)
		case "tool_result":
			result := &toolResult{status: str(event["status"]), output: cleanText(str(event["output"])), truncated: event["truncated"] == true}
			if call := calls[str(event["tool_id"])]; call != nil && call.result == nil && str(event["tool_id"]) != "" {
				call.result = result
				continue
			}
			blocks = append(blocks, &block{kind: blockOrphanResult, agent: agent, result: result})
		case "agent_start":
			blocks = append(blocks, &block{kind: blockMarker, agent: agent, text: "started"})
		case "agent_end":
			blocks = append(blocks, &block{kind: blockMarker, agent: agent, text: "ended"})
		case "agent_usage", "":
		default:
			text := cleanText(firstText(event, "text", "question", "message", "error"))
			blocks = append(blocks, &block{kind: blockOther, agent: agent, name: sanitizeLine(kind), text: text})
		}
	}
	return blocks, parents
}

func firstText(event Record, keys ...string) string {
	for _, key := range keys {
		if s := str(event[key]); s != "" {
			return s
		}
	}
	return ""
}

// repeatsFragments reports whether a final message only repeats text already
// assembled from the agent's partial fragments (OpenCode streams chunks and
// then returns the whole message). It compares ignoring whitespace runs, for
// the last fragment and for every suffix of the fragments since the last final.
func repeatsFragments(final string, fragments []*block) bool {
	want := squash(final)
	joined := ""
	for i := len(fragments) - 1; i >= 0; i-- {
		joined = fragments[i].text + joined
		if squash(joined) == want {
			return true
		}
	}
	return false
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// depth is how many parent hops lead from the agent to the root, bounded so a
// malformed parent cycle cannot loop.
func depth(agent string, parents map[string]string) int {
	d := 0
	for d < 8 {
		parent, ok := parents[agent]
		if !ok {
			break
		}
		agent = parent
		d++
	}
	return d
}

// buildTranscript renders the events as lines no wider than opts.width.
func buildTranscript(events []Record, opts transcriptOpts) []string {
	blocks, parents := buildBlocks(events)
	var lines []string
	previous := blockMarker
	for _, b := range blocks {
		d := depth(b.agent, parents)
		prefix := ""
		if d > 0 {
			prefix = strings.Repeat("  ", d-1) + styleMuted.Render("│ ")
		}
		inner := max(opts.width-ansi.StringWidth(prefix), minWrapWidth)
		out := renderBlock(b, opts, inner)
		if len(out) == 0 {
			continue
		}
		spaced := b.kind == blockMessage || b.kind == blockThinking
		if len(lines) > 0 && (spaced || previous == blockMessage || previous == blockThinking) {
			lines = append(lines, "")
		}
		previous = b.kind
		for _, line := range out {
			lines = append(lines, truncate(prefix+line, opts.width))
		}
	}
	return lines
}

func renderBlock(b *block, opts transcriptOpts, width int) []string {
	switch b.kind {
	case blockMessage:
		return wrapText(b.text, width)
	case blockThinking:
		body := wrapText(strings.TrimSpace(b.text), max(width-2, minWrapWidth))
		if !opts.thinking {
			return []string{truncate(styleThinking.Render(fmt.Sprintf("✻ thinking · %d lines · t to expand", len(body))), width)}
		}
		out := []string{styleThinking.Render("✻ thinking")}
		for _, line := range body {
			out = append(out, styleThinking.Render("  "+line))
		}
		return out
	case blockTool:
		return renderTool(b, opts, width)
	case blockOrphanResult:
		out := []string{statusMark(b.result.status) + styleMuted.Render(" result (no matching call)")}
		return append(out, resultLines(b.result, opts, width)...)
	case blockMarker:
		label := "agent " + b.text
		if b.agent != "main" {
			label = "sub-agent " + sanitizeLine(b.agent) + " " + b.text
		}
		return []string{truncate(styleMuted.Render("── "+label+" ──"), width)}
	default:
		line := styleMuted.Render(b.name)
		if b.text != "" {
			line += styleMuted.Render(" · ") + sanitizeLine(b.text)
		}
		return []string{truncate(line, width)}
	}
}

func statusMark(status string) string {
	switch status {
	case "ok":
		return styleOK.Render("✓")
	case "error":
		return styleDanger.Render("✗")
	default:
		return styleMuted.Render("…")
	}
}

func renderTool(b *block, opts transcriptOpts, width int) []string {
	mark := styleMuted.Render("…")
	if b.result != nil {
		mark = statusMark(b.result.status)
	}
	name := b.name
	if name == "" {
		name = "tool"
	}
	head := mark + " " + styleAccent.Render(name)
	input := sanitizeLine(b.input)
	if input != "" && !opts.tools {
		head += "  " + styleMuted.Render(input)
	}
	out := []string{truncate(head, width)}
	if opts.tools && strings.TrimSpace(b.input) != "" {
		for _, line := range wrapText(b.input, max(width-2, minWrapWidth)) {
			out = append(out, styleMuted.Render("  "+line))
		}
		if b.truncated {
			out = append(out, styleMuted.Render("  (input truncated)"))
		}
	}
	if b.result != nil {
		out = append(out, resultLines(b.result, opts, width)...)
	}
	return out
}

// resultLines draws a tool output under its call: a few lines when collapsed
// with a count of what is hidden, everything when expanded.
func resultLines(r *toolResult, opts transcriptOpts, width int) []string {
	const lead, cont = "  ⎿ ", "    "
	body := wrapText(strings.TrimRight(r.output, "\n"), max(width-ansi.StringWidth(lead), minWrapWidth))
	if len(body) == 1 && body[0] == "" {
		body = nil
	}
	if r.status == "error" && len(body) == 0 {
		body = []string{"error"}
	}
	hidden := 0
	if !opts.tools && len(body) > toolOutputLines {
		hidden = len(body) - toolOutputLines
		body = body[:toolOutputLines]
	}
	style := styleMuted
	if r.status == "error" {
		style = styleDanger
	}
	var out []string
	for i, line := range body {
		prefix := cont
		if i == 0 {
			prefix = lead
		}
		out = append(out, style.Render(prefix+line))
	}
	if hidden > 0 {
		out = append(out, styleMuted.Render(fmt.Sprintf("%s… +%d more lines · e to expand", cont, hidden)))
	}
	if r.truncated {
		out = append(out, styleMuted.Render(cont+"(output truncated)"))
	}
	return out
}

// wrapText wraps text to width cells, keeping its line breaks. Tabs become
// spaces so width accounting stays exact.
func wrapText(text string, width int) []string {
	width = max(width, minWrapWidth)
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\t", "    "), "\n") {
		if line == "" {
			out = append(out, "")
			continue
		}
		out = append(out, strings.Split(ansi.Wrap(line, width, ""), "\n")...)
	}
	return out
}
