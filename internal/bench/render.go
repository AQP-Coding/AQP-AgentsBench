package bench

import (
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

// Human-readable rendering of stored records for the CLI and the TUI. Stored
// records stay the single source of truth: text is rendered on demand and never
// persisted. Colors follow the logo palette and always come with a word or
// symbol, so output keeps its meaning without color.

const missingValue = "—"

var (
	colorAccent  = lipgloss.Color("#4AA8FF")
	colorIce     = lipgloss.Color("#DFF3FF")
	colorMuted   = lipgloss.Color("#7C8BA6")
	colorSuccess = lipgloss.Color("#3DDC97")
	colorWarning = lipgloss.Color("#F5C451")
	colorDanger  = lipgloss.Color("#FF6B6B")

	styleTitle   = lipgloss.NewStyle().Bold(true).Foreground(colorIce)
	styleLabel   = lipgloss.NewStyle().Foreground(colorMuted)
	styleMuted   = lipgloss.NewStyle().Foreground(colorMuted)
	styleAccent  = lipgloss.NewStyle().Foreground(colorAccent)
	styleSuccess = lipgloss.NewStyle().Foreground(colorSuccess)
	styleWarning = lipgloss.NewStyle().Foreground(colorWarning)
	styleDanger  = lipgloss.NewStyle().Foreground(colorDanger)
)

// cliOutput wraps stdout so colors reach only color-capable terminals: pipes,
// files, NO_COLOR, and dumb terminals get plain text.
func cliOutput(stdout io.Writer, environ []string) *colorprofile.Writer {
	if environ == nil {
		environ = os.Environ()
	}
	return colorprofile.NewWriter(stdout, environ)
}

// profileWriter keeps an existing color profile writer and treats any other
// writer as a plain-text destination.
func profileWriter(w io.Writer) *colorprofile.Writer {
	if writer, ok := w.(*colorprofile.Writer); ok {
		return writer
	}
	return &colorprofile.Writer{Forward: w, Profile: colorprofile.NoTTY}
}

// sizedWriter is a writer that reports a fixed terminal width (tests, TUI panes).
type sizedWriter interface {
	io.Writer
	Width() int
}

// outputWidth returns the terminal width behind w, or 0 for pipes and files,
// which keep long lines unwrapped.
func outputWidth(w io.Writer) int {
	if sized, ok := w.(sizedWriter); ok {
		return sized.Width()
	}
	if writer, ok := w.(*colorprofile.Writer); ok {
		w = writer.Forward
		if sized, ok := w.(sizedWriter); ok {
			return sized.Width()
		}
	}
	if file, ok := w.(*os.File); ok && term.IsTerminal(file.Fd()) {
		if width, _, err := term.GetSize(file.Fd()); err == nil && width > 0 {
			return width
		}
	}
	return 0
}

// wrapIndented wraps text to width and indents continuation lines; width 0
// leaves the text on one line.
func wrapIndented(value string, width, indent int) string {
	if width <= indent+10 {
		return value
	}
	wrapped := ansi.Wrap(value, width-indent, " ")
	return strings.ReplaceAll(wrapped, "\n", "\n"+strings.Repeat(" ", indent))
}

// cleanText removes terminal control sequences and control characters from
// stored, untrusted text (agent output, task names, questions) before display.
func cleanText(value string) string {
	value = ansi.Strip(value)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
}

func cleanField(value any) string { return cleanText(text(value)) }

// renderLocation overrides the display time zone (tests); nil uses time.Local.
var renderLocation *time.Location

// formatTimestamp renders Unix seconds in local time as DD/MM/YYYY hh:mm:ss.
func formatTimestamp(value any) string {
	if !numeric(value) || number(value) <= 0 {
		return missingValue
	}
	seconds := number(value)
	whole, fraction := math.Modf(seconds)
	location := time.Local
	if renderLocation != nil {
		location = renderLocation
	}
	return time.Unix(int64(whole), int64(fraction*1e9)).In(location).Format("02/01/2006 15:04:05")
}

// formatDuration renders seconds as 12.0s, 1m 05s, or 1h 02m.
func formatDuration(seconds float64) string {
	switch {
	case seconds < 0 || math.IsNaN(seconds):
		return missingValue
	case seconds < 60:
		return fmt.Sprintf("%.1fs", seconds)
	case seconds < 3600:
		total := int(math.Round(seconds))
		return fmt.Sprintf("%dm %02ds", total/60, total%60)
	default:
		total := int(math.Round(seconds / 60))
		return fmt.Sprintf("%dh %02dm", total/60, total%60)
	}
}

func formatDurationField(value any) string {
	if !numeric(value) {
		return missingValue
	}
	return formatDuration(number(value))
}

// formatCount renders a whole number with thousands separators; unknown values
// stay unknown instead of becoming zero.
func formatCount(value any) string {
	if !numeric(value) {
		return missingValue
	}
	digits := strconv.FormatInt(int64(math.Round(number(value))), 10)
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return sign + digits
}

// formatCost renders USD, or a dash when the cost is unknown (null).
func formatCost(value any) string {
	if !numeric(value) {
		return missingValue
	}
	cost := number(value)
	if cost != 0 && math.Abs(cost) < 0.01 {
		return fmt.Sprintf("$%.4f", cost)
	}
	return fmt.Sprintf("$%.2f", cost)
}

func statusLabel(status string) string {
	labels := map[string]string{
		"preparing": "Preparing", "running": "Running", "evaluating": "Evaluating", "completed": "Completed",
		"incomplete": "Incomplete", "agent_failed": "Agent failed", "integration_failed": "Integration failed",
		"infrastructure_failed": "Infrastructure failed", "evaluation_failed": "Evaluation failed",
	}
	if label, ok := labels[status]; ok {
		return label
	}
	if status == "" {
		return "Unknown"
	}
	return cleanText(strings.ReplaceAll(status, "_", " "))
}

func stopReasonLabel(reason string) string {
	labels := map[string]string{
		"manual_stop": "Stopped manually", "agent_time_limit": "Agent time limit reached", "cost_limit": "Cost limit reached",
	}
	if label, ok := labels[reason]; ok {
		return label
	}
	return cleanText(strings.ReplaceAll(reason, "_", " "))
}

// statusBadge pairs a symbol and a word with a semantic color.
func statusBadge(status string) string {
	label := statusLabel(status)
	switch status {
	case "completed":
		return styleSuccess.Render("✓ " + label)
	case "incomplete":
		return styleWarning.Render("● " + label)
	case "preparing", "running", "evaluating":
		return styleAccent.Render("◐ " + label)
	default:
		return styleDanger.Render("✗ " + label)
	}
}

// scoreText renders a score percentage colored by band: 100% green, 0% red,
// anything in between yellow. A missing score is a dash.
func scoreText(evaluation Record) string {
	if !numeric(evaluation["score_percent"]) {
		return styleMuted.Render(missingValue)
	}
	percent := number(evaluation["score_percent"])
	value := strconv.FormatFloat(math.Round(percent*10)/10, 'f', -1, 64) + "%"
	switch {
	case percent >= 100:
		return styleSuccess.Bold(true).Render(value)
	case percent <= 0:
		return styleDanger.Bold(true).Render(value)
	default:
		return styleWarning.Bold(true).Render(value)
	}
}

// plural renders a count with a singular or plural noun.
func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return formatCount(float64(count)) + " " + noun + "s"
}

func shortID(id string) string {
	id = cleanText(id)
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func formatNumber(value any) string {
	if !numeric(value) {
		return missingValue
	}
	return strconv.FormatFloat(number(value), 'f', -1, 64)
}

// joinItems joins "label value" items with " · ", keeping each item on one
// line when the row wraps.
func joinItems(items []string) string {
	kept := make([]string, len(items))
	for i, item := range items {
		kept[i] = strings.ReplaceAll(item, " ", "\u00a0")
	}
	return strings.Join(kept, " · ")
}

// line writes one labelled row with a fixed label column; long values wrap
// under the value column.
func line(w io.Writer, width int, label, value string) {
	fmt.Fprintf(w, "%s %s\n", styleLabel.Render(fmt.Sprintf("%-11s", label)), wrapIndented(value, width, 12))
}

func runHeading(run Record) string {
	parts := []string{cleanField(run["task"]), cleanField(run["agent"]), cleanField(run["model"])}
	if numeric(run["trial"]) {
		parts = append(parts, "trial "+formatNumber(run["trial"]))
	}
	return styleTitle.Render("Run "+shortID(text(run["id"]))) + "  " + strings.Join(parts, " · ")
}

// renderRun writes one run as a readable report with the outcome first.
func renderRun(w io.Writer, run Record) {
	out := profileWriter(w)
	width := outputWidth(w)
	evaluation := object(run["evaluation"])
	fmt.Fprintln(out, wrapIndented(runHeading(run), width, 2))
	fmt.Fprintln(out)
	status := statusBadge(text(run["status"]))
	if reason := text(run["stop_reason"]); reason != "" {
		status += styleMuted.Render(" · " + stopReasonLabel(reason))
	}
	line(out, width, "Status", status)
	tests := records(evaluation["tests"])
	passed := 0
	for _, test := range tests {
		if text(test["status"]) == "passed" {
			passed++
		}
	}
	score := scoreText(evaluation)
	if len(evaluation) > 0 {
		score += fmt.Sprintf("  %s/%s points · %d/%s passed", formatNumber(evaluation["earned_score"]), formatNumber(evaluation["max_score"]), passed, plural(len(tests), "test"))
	} else if failure := text(run["evaluation_error"]); failure != "" {
		score += styleDanger.Render("  evaluation failed: " + cleanText(failure))
	}
	line(out, width, "Score", score)
	line(out, width, "Started", formatTimestamp(run["started_at"]))
	line(out, width, "Finished", formatTimestamp(run["finished_at"]))
	timing := object(run["timing"])
	line(out, width, "Timing", joinItems([]string{
		"agent " + formatDurationField(timing["agent_seconds"]),
		"human wait " + formatDurationField(timing["human_wait_seconds"]),
		"setup " + formatDurationField(run["setup_seconds"]),
		"evaluation " + formatDurationField(run["evaluation_seconds"]),
		"total " + formatDurationField(run["duration_seconds"]),
	}))
	if len(tests) > 0 {
		fmt.Fprintln(out)
		fmt.Fprintln(out, styleTitle.Render("Tests"))
		width := 0
		for _, test := range tests {
			width = max(width, lipgloss.Width(cleanField(test["id"])))
		}
		for _, test := range tests {
			mark := styleDanger.Render("✗")
			if text(test["status"]) == "passed" {
				mark = styleSuccess.Render("✓")
			}
			name := cleanField(test["id"])
			detail := ""
			if status := text(test["status"]); status != "passed" {
				detail = styleMuted.Render("  " + statusLabel(status))
			}
			fmt.Fprintf(out, "  %s %s%s  %s/%s%s\n", mark, name, strings.Repeat(" ", width-lipgloss.Width(name)),
				formatNumber(test["earned_score"]), formatNumber(test["max_score"]), detail)
		}
	}
	fmt.Fprintln(out)
	metrics := object(run["metrics"])
	usage := []string{"input " + formatCount(metrics["input_tokens"]), "output " + formatCount(metrics["output_tokens"])}
	for _, field := range []struct{ key, label string }{{"cached_read_tokens", "cache read"}, {"cached_write_tokens", "cache write"},
		{"thought_tokens", "thinking"}, {"total_tokens", "total"}} {
		if numeric(metrics[field.key]) {
			usage = append(usage, field.label+" "+formatCount(metrics[field.key]))
		}
	}
	line(out, width, "Tokens", joinItems(usage))
	cost := formatCost(metrics["cost_usd"])
	if metrics["gateway_bypassed"] == true && !numeric(metrics["cost_usd"]) {
		cost += styleMuted.Render(" (subscription; not billed per request)")
	}
	line(out, width, "Cost", cost)
	line(out, width, "Requests", formatCount(metrics["request_count"])+styleMuted.Render(" · human replies ")+formatCount(run["human_interventions"]))
	if cleanup := object(run["credential_cleanup"]); len(cleanup) > 0 {
		if text(cleanup["status"]) == "verified" {
			line(out, width, "Sign-out", styleSuccess.Render("✓ Sign-out verified"))
		} else {
			line(out, width, "Sign-out", styleDanger.Render("✗ Sign-out failed: "+cleanField(cleanup["error"])))
		}
	}
	if failure := text(run["error"]); failure != "" {
		line(out, width, "Error", styleDanger.Render(cleanText(failure)))
	}
	if failure := text(run["cleanup_error"]); failure != "" {
		line(out, width, "Cleanup", styleDanger.Render(cleanText(failure)))
	}
	if warnings := array(run["warnings"]); len(warnings) > 0 {
		fmt.Fprintln(out)
		fmt.Fprintln(out, styleTitle.Render("Warnings"))
		for _, warning := range warnings {
			fmt.Fprintf(out, "  %s %s\n", styleWarning.Render("!"), wrapIndented(cleanField(warning), width, 4))
		}
	}
	fmt.Fprintln(out)
	line(out, width, "Run ID", styleMuted.Render(cleanField(run["id"])))
}

func runRow(run Record) []string {
	metrics := object(run["metrics"])
	return []string{
		shortID(text(run["id"])), formatTimestamp(run["started_at"]), cleanField(run["task"]), cleanField(run["agent"]),
		cleanField(run["model"]), formatNumber(run["trial"]), statusBadge(text(run["status"])), scoreText(object(run["evaluation"])),
		formatDurationField(object(run["timing"])["agent_seconds"]),
		formatCount(metrics["input_tokens"]) + " / " + formatCount(metrics["output_tokens"]), formatCost(metrics["cost_usd"]),
	}
}

var runTableHeaders = []string{"ID", "Started", "Task", "Agent", "Model", "Trial", "Status", "Score", "Agent time", "Tokens in / out", "Cost"}

// runTableDropOrder lists optional columns, least important first, removed
// until the table fits the terminal width.
var runTableDropOrder = []string{"Tokens in / out", "Cost", "Agent time", "Trial", "Task", "Started", "Agent", "Model"}

// runTable renders runs as a table that fits width (0 keeps every column).
func runTable(runs []Record, width int) string {
	keep := map[string]bool{}
	for _, header := range runTableHeaders {
		keep[header] = true
	}
	render := func(limit int) string {
		headers := []string{}
		indexes := []int{}
		for i, header := range runTableHeaders {
			if keep[header] {
				headers, indexes = append(headers, header), append(indexes, i)
			}
		}
		rows := make([][]string, 0, len(runs))
		for _, run := range runs {
			full := runRow(run)
			row := make([]string, 0, len(indexes))
			for _, i := range indexes {
				row = append(row, full[i])
			}
			rows = append(rows, row)
		}
		t := table.New().Border(lipgloss.RoundedBorder()).BorderStyle(styleMuted).Headers(headers...)
		if limit > 0 {
			t = t.Width(limit).Wrap(true)
		}
		return t.
			StyleFunc(func(row, _ int) lipgloss.Style {
				if row == table.HeaderRow {
					return styleTitle.Padding(0, 1)
				}
				return lipgloss.NewStyle().Padding(0, 1)
			}).Rows(rows...).String()
	}
	rendered := render(0)
	for _, column := range runTableDropOrder {
		if width <= 0 || lipgloss.Width(rendered) <= width {
			break
		}
		keep[column] = false
		rendered = render(0)
	}
	if width > 0 && lipgloss.Width(rendered) > width {
		// Last resort on very narrow terminals: shrink columns and wrap cells.
		rendered = render(width)
	}
	return rendered
}

// renderRunList writes retained runs as a table, newest first.
func renderRunList(w io.Writer, runs []Record) {
	out := profileWriter(w)
	if len(runs) == 0 {
		fmt.Fprintln(out, styleMuted.Render("No runs yet. Start one with aqp-bench run <manifest> or aqp-bench demo."))
		return
	}
	fmt.Fprintln(out, runTable(runs, outputWidth(w)))
	fmt.Fprintln(out, styleMuted.Render(plural(len(runs), "run")+" · details: aqp-bench show <run id>"))
}

// renderCampaign writes the runs of one campaign and its aggregate score.
func renderCampaign(w io.Writer, runs []Record, aggregate Record) {
	out := profileWriter(w)
	if len(runs) == 0 {
		fmt.Fprintln(out, styleMuted.Render("The campaign produced no runs."))
		return
	}
	fmt.Fprintln(out, runTable(runs, outputWidth(w)))
	mean := scoreText(Record{"score_percent": aggregate["mean_score_percent"]})
	fmt.Fprintf(out, "%s %s %s\n", styleTitle.Render("Mean score"), mean,
		styleMuted.Render("across "+plural(int(number(aggregate["eligible_runs"])), "eligible run")+" ("+formatCount(aggregate["excluded_runs"])+" excluded)"))
	fmt.Fprintln(out, styleMuted.Render("Details: aqp-bench show <run id>"))
}

// renderQuestions writes pending human requests with the command to answer them.
func renderQuestions(w io.Writer, questions []Record) {
	out := profileWriter(w)
	if len(questions) == 0 {
		fmt.Fprintln(out, styleMuted.Render("No pending questions."))
		return
	}
	for i, question := range questions {
		if i > 0 {
			fmt.Fprintln(out)
		}
		runID, requestID := cleanField(question["run_id"]), cleanField(question["id"])
		fmt.Fprintf(out, "%s %s\n", styleTitle.Render("Run "+shortID(runID)), styleMuted.Render("· request "+requestID))
		fmt.Fprintf(out, "  %s\n", cleanField(question["question"]))
		for _, option := range array(object(question["metadata"])["options"]) {
			item := object(option)
			fmt.Fprintf(out, "  %s %s %s\n", styleAccent.Render("›"), cleanField(item["optionId"]), styleMuted.Render(cleanField(item["name"])))
		}
		fmt.Fprintf(out, "  %s\n", styleMuted.Render(fmt.Sprintf("Answer: aqp-bench answer %s %s <reply>", runID, requestID)))
	}
}

// renderValidation writes the result of a manifest validation.
func renderValidation(w io.Writer, runs int, warnings []any) {
	out := profileWriter(w)
	fmt.Fprintf(out, "%s %s\n", styleSuccess.Render("✓ Manifest valid"), styleMuted.Render("· "+plural(runs, "run")+" planned"))
	for _, warning := range warnings {
		fmt.Fprintf(out, "  %s %s\n", styleWarning.Render("!"), cleanField(warning))
	}
}

// renderNotice writes a one-line confirmation.
func renderNotice(w io.Writer, message string) {
	fmt.Fprintln(profileWriter(w), styleSuccess.Render("✓ ")+cleanText(message))
}
