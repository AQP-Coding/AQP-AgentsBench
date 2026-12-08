package bench

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func testCampaign(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input.csv"), []byte("a,b\r\n1,2\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	evaluation := map[string]any{"tests": []any{map[string]any{"id": "answer", "score": 3, "command": []any{"python", "-c", "pass"}}}}
	task := map[string]any{"id": "sum", "prompt": "Add numbers", "image": "python:3.13", "evaluation": evaluation,
		"attachments": []any{map[string]any{"source": "input.csv", "target": "data/input.csv"}}}
	data := map[string]any{"version": 1, "models": []any{"vendor/a", "vendor/b"}, "trials": 2,
		"agents": []any{map[string]any{"id": "pi", "kind": "pi"}}, "tasks": []any{task}}
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "campaign.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCampaignDefaultsAndMatrix(t *testing.T) {
	path := testCampaign(t)
	campaign, err := LoadCampaign(path)
	if err != nil {
		t.Fatal(err)
	}
	runs := ExpandRuns(campaign)
	if len(runs) != 4 {
		t.Fatalf("runs=%d", len(runs))
	}
	task := object(runs[0]["task"])
	eval := object(task["evaluation"])
	if text(eval["image"]) != "python:3.13" || number(eval["timeout_seconds"]) != 60 {
		t.Fatal(eval)
	}
	source := text(object(array(task["attachments"])[0])["source"])
	if source != filepath.Join(filepath.Dir(path), "input.csv") {
		t.Fatal(source)
	}
	object(runs[0]["task"])["prompt"] = "changed"
	if text(object(runs[1]["task"])["prompt"]) != "Add numbers" {
		t.Fatal("run specs share mutable state")
	}
}

func TestCampaignRejectsInvalidInputs(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value any
	}{
		{"version", true}, {"version", 1.0}, {"concurrency", 0}, {"trials", true}, {"models", []any{}}, {"extra", 1},
	} {
		t.Run(tt.name+string(mustJSON(tt.value)), func(t *testing.T) {
			path := testCampaign(t)
			b, _ := os.ReadFile(path)
			data := Record{}
			_ = json.Unmarshal(b, &data)
			data[tt.name] = tt.value
			// An integer JSON token is distinct from a decimal token in version/trial fields.
			b = mustJSON(data)
			if tt.name == "version" {
				if v, ok := tt.value.(float64); ok && v == 1 {
					b = []byte(`{"version":1.0,"models":[],"tasks":[],"agents":[]}`)
				}
			}
			_ = os.WriteFile(path, b, 0600)
			if _, err := LoadCampaign(path); err == nil {
				t.Fatal("accepted invalid manifest")
			}
		})
	}
	for _, target := range []string{"../escape", "/absolute", ".git/config", "a/../../b", "a\\b"} {
		if _, err := RelativePath(target); err == nil {
			t.Errorf("accepted %q", target)
		}
	}
}

// writeCampaignWith rewrites the shared test campaign with the given agents and models.
func writeCampaignWith(t *testing.T, agents, models []any) string {
	t.Helper()
	path := testCampaign(t)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data := Record{}
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	data["agents"], data["models"] = agents, models
	if err := os.WriteFile(path, mustJSON(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCampaignAcceptsAntigravityWithNativeModelIDs(t *testing.T) {
	path := writeCampaignWith(t, []any{Record{"id": "agy", "kind": "antigravity"}}, []any{"gemini-pro", "gemini-flash"})
	campaign, err := LoadCampaign(path)
	if err != nil {
		t.Fatal(err)
	}
	runs := ExpandRuns(campaign)
	if len(runs) != 4 {
		t.Fatalf("runs=%d", len(runs))
	}
	if text(object(runs[0]["agent"])["kind"]) != "antigravity" || text(runs[0]["model"]) != "gemini-pro" {
		t.Fatal(runs[0])
	}
}

func TestCampaignAcceptsClaudeCodeWithNativeModelIDs(t *testing.T) {
	path := writeCampaignWith(t, []any{Record{"id": "cc", "kind": "claude-code"}}, []any{"haiku", "claude-sonnet-5-5"})
	campaign, err := LoadCampaign(path)
	if err != nil {
		t.Fatal(err)
	}
	runs := ExpandRuns(campaign)
	if len(runs) != 4 {
		t.Fatalf("runs=%d", len(runs))
	}
	if text(object(runs[0]["agent"])["kind"]) != "claude-code" || text(runs[0]["model"]) != "haiku" {
		t.Fatal(runs[0])
	}
}

func TestCampaignModelAndKindRulesForExistingAgents(t *testing.T) {
	for _, tt := range []struct {
		name   string
		agents []any
		models []any
		want   string
	}{
		{"pi rejects native model id", []any{Record{"id": "pi", "kind": "pi"}}, []any{"gemini-pro"}, "Use OpenRouter model IDs in provider/model form"},
		{"opencode rejects native model id", []any{Record{"id": "oc", "kind": "opencode"}}, []any{"gemini-pro"}, "Use OpenRouter model IDs in provider/model form"},
		{"mixed agents reject native model id", []any{Record{"id": "pi", "kind": "pi"}, Record{"id": "agy", "kind": "antigravity"}}, []any{"gemini-pro"}, "Use OpenRouter model IDs in provider/model form"},
		{"mixed agents keep provider/model", []any{Record{"id": "pi", "kind": "pi"}, Record{"id": "agy", "kind": "antigravity"}}, []any{"vendor/a"}, ""},
		{"unknown kind stays rejected", []any{Record{"id": "x", "kind": "claude"}}, []any{"vendor/a"}, "Supported live agents: pi, opencode, antigravity, claude-code"},
		{"claude-code mixed with pi rejects native model id", []any{Record{"id": "pi", "kind": "pi"}, Record{"id": "cc", "kind": "claude-code"}}, []any{"haiku"}, "Use OpenRouter model IDs in provider/model form"},
		{"claude-code mixed with antigravity rejects native model id", []any{Record{"id": "agy", "kind": "antigravity"}, Record{"id": "cc", "kind": "claude-code"}}, []any{"haiku"}, "Use OpenRouter model IDs in provider/model form"},
		{"claude-code still rejects duplicate models", []any{Record{"id": "cc", "kind": "claude-code"}}, []any{"haiku", "haiku"}, "Duplicate models"},
		{"antigravity still rejects duplicate models", []any{Record{"id": "agy", "kind": "antigravity"}}, []any{"gemini-pro", "gemini-pro"}, "Duplicate models"},
		{"antigravity still rejects empty model", []any{Record{"id": "agy", "kind": "antigravity"}}, []any{""}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadCampaign(writeCampaignWith(t, tt.agents, tt.models))
			switch {
			case tt.want == "" && tt.name != "antigravity still rejects empty model" && err != nil:
				t.Fatal(err)
			case tt.name == "antigravity still rejects empty model" && err == nil:
				t.Fatal("accepted empty model")
			case tt.want != "" && (err == nil || err.Error() != tt.want):
				t.Fatalf("err=%v want %q", err, tt.want)
			}
		})
	}
}

func TestWeightedScoringAndUnknownUsage(t *testing.T) {
	scored, err := ScoreTests([]Record{{"id": "a", "score": 2}, {"id": "b", "score": 8}}, []Record{{"id": "a", "status": "passed"}, {"id": "b", "status": "failed"}})
	if err != nil {
		t.Fatal(err)
	}
	if number(scored["score_percent"]) != 20 || number(scored["passed_percent"]) != 50 {
		t.Fatal(scored)
	}
	agg := Aggregate([]Record{{"status": "completed", "evaluation": scored}, {"status": "infrastructure_failed", "evaluation": Record{"score_percent": 100}}})
	if number(agg["mean_score_percent"]) != 20 {
		t.Fatal(agg)
	}
	if _, err := ScoreTests([]Record{{"id": "a", "score": 1}}, []Record{{"id": "a"}, {"id": "a"}}); err == nil {
		t.Fatal("duplicate accepted")
	}
	attempt := Record{"attempt_id": "a", "agent_id": "main", "input_tokens": 2, "output_tokens": 3, "cost_usd": 0.1}
	metrics := SummarizeAttempts([]Record{attempt, attempt, {"attempt_id": "b", "agent_id": "child", "error_kind": "network"}})
	if number(metrics["request_count"]) != 2 || metrics["cost_usd"] != nil || number(metrics["known_cost_usd"]) != 0.1 || metrics["accounting_complete"] != false {
		t.Fatal(metrics)
	}
}

func TestTimelineCountsActiveUnionAndChildren(t *testing.T) {
	clock := 0.0
	timeline := NewTimeline(func() float64 { return clock })
	for _, e := range []struct {
		at               float64
		kind, id, parent string
	}{
		{0, "agent_start", "main", ""}, {1, "agent_start", "child", "main"}, {2, "agent_wait", "main", ""}, {4, "agent_wait", "child", ""},
		{7, "agent_resume", "main", ""}, {8, "agent_end", "child", ""}, {10, "agent_end", "main", ""},
	} {
		clock = e.at
		if err := timeline.Event(Record{"type": e.kind, "agent_id": e.id, "parent_id": e.parent}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := timeline.Snapshot()
	if number(snapshot["agent_seconds"]) != 7 || number(snapshot["human_wait_seconds"]) != 3 || number(snapshot["cumulative_agent_seconds"]) != 8 {
		t.Fatal(snapshot)
	}
	clock = 9
	if err := timeline.Event(Record{"type": "agent_start"}); err == nil {
		t.Fatal("accepted non-monotonic event")
	}
}

func TestAttemptTotalsPreserveRequestOrder(t *testing.T) {
	// Python's ordered dict keeps the first position when an attempt is updated.
	// Retaining that order also avoids randomized floating-point addition in Go.
	values := []float64{0.1, 0.2, 0.3}
	expected := 0.0
	attempts := []Record{}
	for i, v := range values {
		expected += v
		attempts = append(attempts, Record{"attempt_id": string(rune('a' + i)), "agent_id": "main", "cost_usd": v, "input_tokens": 1, "output_tokens": 1})
	}
	for i := 0; i < 100; i++ {
		got := SummarizeAttempts(attempts)
		if number(got["cost_usd"]) != expected {
			t.Fatalf("non-reference summation order: got %.17g, want %.17g", number(got["cost_usd"]), expected)
		}
	}
}

func TestManifestErrorKeepsEmptyRequiredList(t *testing.T) {
	err := checkKeys(Record{"unexpected": true}, []string{"allowed"}, nil)
	if err == nil || err.Error() != "Expected object with keys ['allowed']; required []" {
		t.Fatalf("unexpected contract error: %v", err)
	}
}

func TestGeneratedIdentifiersKeepUUID4Layout(t *testing.T) {
	for i := 0; i < 16; i++ {
		id := newID()
		b, err := hex.DecodeString(id)
		if err != nil || len(b) != 16 {
			t.Fatalf("invalid ID %q", id)
		}
		if b[6]&0xf0 != 0x40 || b[8]&0xc0 != 0x80 {
			t.Fatalf("identifier is not UUID4-compatible: %s", id)
		}
	}
}

func TestLoadCampaignWithBaseDirResolvesRelativeInputs(t *testing.T) {
	base, manifestDir := t.TempDir(), t.TempDir()
	for name, content := range map[string]string{"input.csv": "a", "grader.py": "g", "harness.txt": "h"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(base, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{"version": 1, "models": []any{"vendor/a"},
		"agents":    []any{map[string]any{"id": "pi", "kind": "pi"}},
		"harnesses": []any{map[string]any{"id": "h", "mode": "explicit", "files": []any{map[string]any{"source": "harness.txt", "target": "harness.txt"}}}},
		"tasks": []any{map[string]any{"id": "t", "prompt": "p", "image": "img",
			"repository":  map[string]any{"source": "repo", "revision": "main"},
			"attachments": []any{map[string]any{"source": "input.csv", "target": "data/input.csv"}},
			"evaluation": map[string]any{
				"files": []any{map[string]any{"source": "grader.py", "target": "grader.py"}},
				"tests": []any{map[string]any{"id": "x", "score": 1, "command": []any{"true"}}}}}}}
	path := filepath.Join(manifestDir, "campaign.json")
	if err := os.WriteFile(path, mustJSON(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	// Relative sources do not exist beside the manifest, only under baseDir.
	if _, err := LoadCampaign(path); err == nil {
		t.Fatal("LoadCampaign must not find sources outside the manifest directory")
	}
	campaign, err := LoadCampaignWithBaseDir(path, base)
	if err != nil {
		t.Fatal(err)
	}
	task := records(campaign["tasks"])[0]
	harness := records(campaign["harnesses"])[0]
	eval := object(task["evaluation"])
	for name, got := range map[string]string{
		"attachments":      text(object(array(task["attachments"])[0])["source"]),
		"evaluation.files": text(object(array(eval["files"])[0])["source"]),
		"repository":       text(object(task["repository"])["source"]),
		"harness.files":    text(object(array(harness["files"])[0])["source"]),
	} {
		want := map[string]string{
			"attachments":      filepath.Join(base, "input.csv"),
			"evaluation.files": filepath.Join(base, "grader.py"),
			"repository":       filepath.Join(base, "repo"),
			"harness.files":    filepath.Join(base, "harness.txt"),
		}[name]
		if got != want {
			t.Errorf("%s source = %q, want %q", name, got, want)
		}
	}
}
