package bench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStageHarnessPreservesSelectedFilesAndBytes(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "selected")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("instructions\n\x00bytes")
	if err := os.WriteFile(filepath.Join(source, "AGENTS.md"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "home")
	if err := StageHarness([]Record{{"source": source, "target": ".pi/./agent//skills"}}, destination); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(destination, ".pi", "agent", "skills", "AGENTS.md"))
	if err != nil || string(got) != string(content) {
		t.Fatalf("staged content = %q, err %v", got, err)
	}
}

func TestStageHarnessRejectsUnsafeTargetsSecretsAndSymlinksBeforeCopy(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "instructions")
	if err := os.WriteFile(source, []byte("safe"), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "home")
	for _, target := range []string{"../escape", "/absolute", ".", "x/../../escape"} {
		if err := StageHarness([]Record{{"source": source, "target": target}}, destination); err == nil {
			t.Errorf("StageHarness(%q) unexpectedly succeeded", target)
		}
		if _, err := os.Stat(destination); !os.IsNotExist(err) {
			t.Fatalf("unsafe target created destination: %v", err)
		}
	}
	secret := filepath.Join(root, "settings.json")
	if err := os.WriteFile(secret, []byte(`{"apiKey":"literal-secret"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StageHarness([]Record{{"source": secret, "target": "settings.json"}}, destination); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("literal JSON credential error = %v", err)
	}
	secretName := filepath.Join(root, "auth.json")
	if err := os.WriteFile(secretName, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StageHarness([]Record{{"source": secretName, "target": "auth.json"}}, destination); err == nil {
		t.Fatal("StageHarness accepted a credential filename")
	}
	if err := StageHarness([]Record{{"source": source, "target": "selected.txt"}, {"source": secretName, "target": "auth.json"}}, destination); err == nil {
		t.Fatal("StageHarness accepted a batch containing a credential file")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("later invalid source left an earlier file staged: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(source, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := StageHarness([]Record{{"source": link, "target": "link"}}, destination); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink source error = %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("invalid sources created destination: %v", err)
	}
	selected := filepath.Join(root, "selected")
	if err := os.Mkdir(selected, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(selected, "auth.json"), []byte(`{"apiKey":"secret"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StageHarness([]Record{{"source": selected, "target": ".pi/agent"}}, destination); err == nil {
		t.Fatal("StageHarness accepted a directory containing auth.json")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("secret-bearing directory created destination: %v", err)
	}
	if err := os.Remove(filepath.Join(selected, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, filepath.Join(selected, "nested-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := StageHarness([]Record{{"source": selected, "target": ".pi/agent"}}, destination); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("directory symlink error = %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("directory symlink created destination: %v", err)
	}
}

func TestConfigureHarnessRoutesGatewayWithoutPersistingToken(t *testing.T) {
	for _, test := range []struct {
		kind string
		path string
	}{
		{kind: "pi", path: ".pi/agent/models.json"},
		{kind: "opencode", path: ".config/opencode/opencode.json"},
	} {
		t.Run(test.kind, func(t *testing.T) {
			home := t.TempDir()
			env, err := ConfigureHarness(home, test.kind, "org/model", "http://host.docker.internal:1234/v1", "ephemeral-token")
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(home, test.path))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "ephemeral-token") || !strings.Contains(string(data), "host.docker.internal:1234/v1") || !strings.Contains(string(data), "org/model") {
				t.Fatalf("unexpected generated config: %s", data)
			}
			if env["AQP_GATEWAY_TOKEN"] != "ephemeral-token" || env["HOME"] != "/home/agent" {
				t.Fatalf("gateway environment = %#v", env)
			}
			if test.kind == "pi" {
				settings, err := os.ReadFile(filepath.Join(home, ".pi", "agent", "settings.json"))
				if err != nil || !strings.Contains(string(settings), `"defaultProvider": "aqp"`) || !strings.Contains(string(settings), `"defaultModel": "org/model"`) {
					t.Fatalf("Pi settings = %s, err %v", settings, err)
				}
			}
		})
	}
}

func TestConfigureHarnessPreservesSettingsAndRejectsProviderConflicts(t *testing.T) {
	home := t.TempDir()
	configPath := filepath.Join(home, ".config", "opencode", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(`{"instructions":["AGENTS.md"],"plugin":["gentle-ai"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfigureHarness(home, "opencode", "org/model", "http://gateway/v1", "local"); err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	data, err := os.ReadFile(configPath)
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatalf("read generated config: %v", err)
	}
	if len(array(config["plugin"])) != 1 {
		t.Fatalf("existing plugin setting was lost: %#v", config)
	}
	conflict := []byte(`{"provider":{"other":{}}}`)
	if err := os.WriteFile(configPath, conflict, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfigureHarness(home, "opencode", "org/model", "http://gateway/v1", "local"); err == nil || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("provider conflict error = %v", err)
	}
	after, err := os.ReadFile(configPath)
	if err != nil || string(after) != string(conflict) {
		t.Fatalf("provider conflict modified config: %q, err %v", after, err)
	}
}

func TestConfigureHarnessRejectsSymlinkEscapeAndUnsupportedKindWithoutWriting(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, ".pi")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ConfigureHarness(home, "pi", "org/model", "http://gateway/v1", "local"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink destination error = %v", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("symlink escape wrote outside files: %v, err %v", entries, err)
	}
	newHome := filepath.Join(root, "new-home")
	if _, err := ConfigureHarness(newHome, "other", "org/model", "http://gateway/v1", "local"); err == nil || !strings.Contains(err.Error(), "Unsupported") {
		t.Fatalf("unsupported kind error = %v", err)
	}
	if _, err := os.Stat(newHome); !os.IsNotExist(err) {
		t.Fatalf("unsupported kind created home: %v", err)
	}
}

func TestValidateWorkspaceRejectsKnownRoutingOverrides(t *testing.T) {
	root := t.TempDir()
	if err := ValidateWorkspace(root, "opencode", "org/model"); err != nil {
		t.Fatalf("empty workspace rejected: %v", err)
	}
	config := filepath.Join(root, "opencode.json")
	if err := os.WriteFile(config, []byte(`{"provider":{"other":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkspace(root, "opencode", "org/model"); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("provider override error = %v", err)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".opencode", "agent.md"), []byte("---\nmodel: other/model\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkspace(root, "opencode", "org/model"); err == nil || !strings.Contains(err.Error(), "Project agent model") {
		t.Fatalf("agent model override error = %v", err)
	}
}

func TestStageHarnessRejectsSourceTargetOverlap(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "instructions.md"), []byte("safe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StageHarness([]Record{{"source": directory, "target": "copied"}}, directory); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("source/target overlap error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(directory, "copied")); !os.IsNotExist(err) {
		t.Fatalf("overlapping directory was copied into itself: %v", err)
	}
}

func TestConfigureHarnessAntigravityIsolatesHomeAndRejectsStagedSecrets(t *testing.T) {
	home := t.TempDir()
	env, err := ConfigureHarness(home, "antigravity", "gemini-3.8-flash", "", "")
	if err != nil {
		t.Fatalf("antigravity configure failed: %v", err)
	}
	if len(env) != 1 || env["HOME"] != "/home/agent" {
		t.Fatalf("unexpected antigravity env: %#v", env)
	}
	for _, secretPath := range []string{
		filepath.Join(".config", "antigravity", "plugin-secrets.json"),
		filepath.Join(".gemini", "oauth_creds.json"),
	} {
		dir := t.TempDir()
		full := filepath.Join(dir, secretPath)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(`{"token":"x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ConfigureHarness(dir, "antigravity", "gemini-3.8-flash", "", ""); err == nil || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("%s was not rejected: %v", secretPath, err)
		}
		source := t.TempDir()
		srcFile := filepath.Join(source, filepath.Base(secretPath))
		if err := os.WriteFile(srcFile, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := StageHarness([]Record{{"source": srcFile, "target": filepath.ToSlash(secretPath)}}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("StageHarness accepted %s: %v", secretPath, err)
		}
	}
	// Workspace validation for antigravity rejects .gemini symlinks and provider overrides.
	ws := t.TempDir()
	if err := ValidateWorkspace(ws, "antigravity", "gemini-3.8-flash"); err != nil {
		t.Fatalf("empty workspace rejected: %v", err)
	}
	settings := filepath.Join(ws, ".gemini", "antigravity-cli", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"model":"other-model"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkspace(ws, "antigravity", "gemini-3.8-flash"); err == nil {
		t.Fatal("expected workspace .gemini model override to be rejected")
	}
}

func writeHarnessTestFile(t *testing.T, root, relative, content string) string {
	t.Helper()
	full := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestConfigureHarnessClaudeCodeIsolatesHomeAndRejectsStagedCredentials(t *testing.T) {
	env, err := ConfigureHarness(t.TempDir(), "claude-code", "haiku", "", "")
	if err != nil {
		t.Fatalf("claude-code configure failed: %v", err)
	}
	if len(env) != 1 || env["HOME"] != "/home/agent" {
		t.Fatalf("claude-code must get only an isolated HOME, no gateway token or API key: %#v", env)
	}
	allowed := t.TempDir()
	writeHarnessTestFile(t, allowed, ".claude/settings.json", `{"model":"haiku","env":{"BASH_DEFAULT_TIMEOUT_MS":"60000"}}`)
	writeHarnessTestFile(t, allowed, ".claude.json", `{"mcpServers":{}}`)
	if _, err := ConfigureHarness(allowed, "claude-code", "haiku", "", ""); err != nil {
		t.Fatalf("harmless Claude Code settings rejected: %v", err)
	}
	for _, tt := range []struct {
		name, path, content, want string
	}{
		{"credential file", ".claude/.credentials.json", `{}`, "credential"},
		{"account login state", ".claude.json", `{"oauthAccount":{"emailAddress":"x"}}`, "credential"},
		{"console API key", ".claude.json", `{"primaryApiKey":"x"}`, "credential"},
		{"API key helper", ".claude/settings.json", `{"apiKeyHelper":"echo key"}`, "Claude Code settings must not set credentials or API routing"},
		{"API key env", ".claude/settings.json", `{"env":{"ANTHROPIC_API_KEY":"$KEY"}}`, "Claude Code settings must not set credentials or API routing"},
		{"base URL env", ".claude/settings.json", `{"env":{"ANTHROPIC_BASE_URL":"http://proxy"}}`, "Claude Code settings must not set credentials or API routing"},
		{"OAuth token env", ".claude/settings.json", `{"env":{"CLAUDE_CODE_OAUTH_TOKEN":"$T"}}`, "Claude Code settings must not set credentials or API routing"},
		{"model conflict", ".claude/settings.json", `{"model":"opus"}`, "Selected harness model conflicts with benchmark provider"},
		{"Bedrock switch env", ".claude/settings.json", `{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`, "Claude Code settings must not set credentials or API routing"},
		{"Vertex base URL env", ".claude/settings.json", `{"env":{"ANTHROPIC_VERTEX_BASE_URL":"http://x"}}`, "Claude Code settings must not set credentials or API routing"},
		{"model env", ".claude/settings.json", `{"env":{"ANTHROPIC_MODEL":"opus"}}`, "Claude Code settings must not set credentials or API routing"},
		{"AWS credential env", ".claude/settings.json", `{"env":{"AWS_BEARER_TOKEN_BEDROCK":"$T"}}`, "Claude Code settings must not set credentials or API routing"},
		{"proxy env", ".claude/settings.json", `{"env":{"HTTPS_PROXY":"http://proxy"}}`, "Claude Code settings must not set credentials or API routing"},
		{"AWS auth refresh", ".claude/settings.json", `{"awsAuthRefresh":"aws sso login"}`, "Claude Code settings must not set credentials or API routing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			writeHarnessTestFile(t, home, tt.path, tt.content)
			if _, err := ConfigureHarness(home, "claude-code", "haiku", "", ""); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err=%v want %q", err, tt.want)
			}
		})
	}
}

func TestStageHarnessRejectsClaudeCodeCredentials(t *testing.T) {
	source := t.TempDir()
	credentials := writeHarnessTestFile(t, source, ".credentials.json", `{}`)
	if err := StageHarness([]Record{{"source": credentials, "target": ".claude/.credentials.json"}}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("StageHarness accepted .credentials.json: %v", err)
	}
	for _, key := range []string{"accessToken", "refreshToken", "primaryApiKey"} {
		renamed := writeHarnessTestFile(t, source, key+".json", `{"claudeAiOauth":{"`+key+`":"literal"}}`)
		if err := StageHarness([]Record{{"source": renamed, "target": "copy.json"}}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "literal credentials") {
			t.Fatalf("StageHarness accepted literal %s: %v", key, err)
		}
	}
	reference := writeHarnessTestFile(t, source, "reference.json", `{"accessToken":"$TOKEN","refreshToken":false}`)
	if err := StageHarness([]Record{{"source": reference, "target": "reference.json"}}, t.TempDir()); err != nil {
		t.Fatalf("environment references and falsy values stay allowed: %v", err)
	}
}

func TestValidateWorkspaceClaudeCodeRejectsProjectRouting(t *testing.T) {
	if err := ValidateWorkspace(t.TempDir(), "claude-code", "haiku"); err != nil {
		t.Fatalf("empty workspace rejected: %v", err)
	}
	allowed := t.TempDir()
	writeHarnessTestFile(t, allowed, ".claude/settings.json", `{"permissions":{"allow":["Bash(ls:*)"]}}`)
	writeHarnessTestFile(t, allowed, ".claude/agents/inherit.md", "---\nname: helper\nmodel: inherit\n---\nHelp.")
	writeHarnessTestFile(t, allowed, ".claude/agents/same.md", "---\nname: same\nmodel: haiku\n---\nHelp.")
	if err := ValidateWorkspace(allowed, "claude-code", "haiku"); err != nil {
		t.Fatalf("project settings without routing rejected: %v", err)
	}
	for _, tt := range []struct{ name, path, content string }{
		{"settings base URL", ".claude/settings.json", `{"env":{"ANTHROPIC_BASE_URL":"http://proxy"}}`},
		{"local settings key helper", ".claude/settings.local.json", `{"apiKeyHelper":"echo k"}`},
		{"settings model", ".claude/settings.json", `{"model":"opus"}`},
		{"subagent model", ".claude/agents/other.md", "---\nname: other\nmodel: opus\n---\nHelp."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ws := t.TempDir()
			writeHarnessTestFile(t, ws, tt.path, tt.content)
			if err := ValidateWorkspace(ws, "claude-code", "haiku"); err == nil {
				t.Fatal("expected project override to be rejected")
			}
		})
	}
	linked := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, ".claude")); err != nil {
		t.Fatal(err)
	}
	if err := ValidateWorkspace(linked, "claude-code", "haiku"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlinked .claude accepted: %v", err)
	}
}
