package bench

import (
	"encoding/json"
	"strings"
)

// Normalized agent activity events recorded for the live agent view, in
// addition to the lifecycle events (agent_start, agent_end, agent_usage):
//
//	message     {text, partial?}                        assistant text
//	thinking    {text, partial?}                        reasoning the agent exposes
//	tool_call   {tool_id, name, input, truncated?}      a tool invocation
//	tool_result {tool_id, status: ok|error, output, truncated?}
//
// partial marks a fragment of streamed text; consecutive partial events of one
// agent belong together. Adapters emit only what their agent actually reports;
// nothing is invented.
// Text fields are capped so one huge tool output cannot bloat the store.

// adapterEventTextLimit caps the bytes of one event text field.
const adapterEventTextLimit = 4000

// adapterLimitText caps text at adapterEventTextLimit bytes on a UTF-8
// boundary and reports whether it was shortened.
func adapterLimitText(value string) (string, bool) {
	if len(value) <= adapterEventTextLimit {
		return value, false
	}
	cut := adapterEventTextLimit
	for cut > 0 && !utf8RuneStart(value[cut]) {
		cut--
	}
	return value[:cut], true
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// adapterLimitedFields sets key to the capped value and marks truncation.
func adapterLimitedFields(fields Record, key, value string) Record {
	limited, truncated := adapterLimitText(value)
	fields[key] = limited
	if truncated {
		fields["truncated"] = true
	}
	return fields
}

// adapterCompactJSON renders a tool input compactly for display.
func adapterCompactJSON(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(data)
}

// adapterContentText joins the text parts of a string or a list of content
// blocks (`{type: "text", text}`), ignoring non-text parts such as images.
func adapterContentText(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	parts := []string{}
	for _, item := range array(value) {
		if block := object(item); block["type"] == "text" {
			parts = append(parts, text(block["text"]))
		}
	}
	return strings.Join(parts, "\n")
}
