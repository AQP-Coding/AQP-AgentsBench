package bench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func imageFixturePath(t *testing.T, name string) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "images", "pi-gentle-python", name)
}
func imageFixtureRead(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(imageFixturePath(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPythonImageRetainsVerifierToolsWithoutHostEngine(t *testing.T) {
	dockerfile := imageFixtureRead(t, "Dockerfile")
	for _, required := range []string{"FROM python:3.11-slim-bookworm", "FROM node:24-bookworm-slim", "npm ci", "pip install --no-cache-dir -r /tmp/requirements.txt", `CMD ["python", "--version"]`, "USER agent", "GENTLE_SHELL_NO_AUTO_SETUP=1"} {
		if !strings.Contains(dockerfile, required) {
			t.Errorf("image missing %q", required)
		}
	}
	if strings.Contains(dockerfile, "COPY . .") || strings.Contains(dockerfile, "-e '.[dev]'") {
		t.Error("task image still installs host engine")
	}
	if !strings.Contains(imageFixtureRead(t, "requirements.txt"), "pytest>=8") {
		t.Error("missing selected Python verifier dependency")
	}
	if !strings.Contains(imageFixtureRead(t, "apt-packages.txt"), "git") {
		t.Error("missing Git tool")
	}
}

func imageDirRead(t *testing.T, dir, name string) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "images", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAntigravityImageRetainsVerifierToolsAndPinnedBinaries(t *testing.T) {
	dockerfile := imageDirRead(t, "antigravity-gentle-python", "Dockerfile")
	for _, required := range []string{
		"FROM python:3.11-slim-bookworm",
		"sha512sum -c",
		"sha256sum -c",
		"/usr/local/bin/agy",
		"/usr/local/bin/gentle-ai",
		"GENTLE_AI_NO_SELF_UPDATE=1",
		"pip install --no-cache-dir -r /tmp/requirements.txt",
		"USER agent",
		"ENV HOME=/home/agent",
		"WORKDIR /workspace",
		`CMD ["python", "--version"]`,
	} {
		if !strings.Contains(dockerfile, required) {
			t.Errorf("antigravity image missing %q", required)
		}
	}
	for _, forbidden := range []string{"COPY . .", "-e '.[dev]'", "| bash", "| sh ", "| sh\n", "install.sh"} {
		if strings.Contains(dockerfile, forbidden) {
			t.Errorf("antigravity image contains forbidden pattern %q", forbidden)
		}
	}
	if !strings.Contains(imageDirRead(t, "antigravity-gentle-python", "requirements.txt"), "pytest>=8") {
		t.Error("missing selected Python verifier dependency")
	}
	apt := imageDirRead(t, "antigravity-gentle-python", "apt-packages.txt")
	for _, pkg := range []string{"ca-certificates", "git", "ripgrep"} {
		if !strings.Contains(apt, pkg) {
			t.Errorf("missing OS package %q", pkg)
		}
	}
	patterns := strings.Split(imageDirRead(t, "antigravity-gentle-python", "Dockerfile.dockerignore"), "\n")
	for _, required := range []string{".git", ".aqp-bench", ".atl", "INIT.md", "**/.env", "**/.aws", "**/.gemini", "**/auth.json", "**/credentials.json", "**/node_modules"} {
		found := false
		for _, p := range patterns {
			if p == required {
				found = true
			}
		}
		if !found {
			t.Errorf("missing build guard %s", required)
		}
	}
	readme := imageDirRead(t, "antigravity-gentle-python", "README.md")
	parts := strings.SplitN(readme, "```json\n", 2)
	if len(parts) != 2 {
		t.Fatal("missing documented agent configuration")
	}
	body := strings.SplitN(parts[1], "\n```", 2)[0]
	var example struct {
		Agents []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(body), &example); err != nil {
		t.Fatal(err)
	}
	if len(example.Agents) != 1 || example.Agents[0].Kind != "antigravity" {
		t.Fatalf("unexpected example: %+v", example)
	}
}

func TestPythonImagePreservesPinnedAgentGraphAndBuildGuards(t *testing.T) {
	var packages, lock map[string]any
	if err := json.Unmarshal([]byte(imageFixtureRead(t, "package.json")), &packages); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(imageFixtureRead(t, "package-lock.json")), &lock); err != nil {
		t.Fatal(err)
	}
	deps := packages["dependencies"].(map[string]any)
	if len(deps) != 2 || deps["@earendil-works/pi-coding-agent"] != "1.5.0" || deps["gentle-pi"] != "4.5.1" {
		t.Fatal(deps)
	}
	locked := lock["packages"].(map[string]any)
	root := locked[""].(map[string]any)["dependencies"].(map[string]any)
	for name, version := range deps {
		entry := locked["node_modules/"+name].(map[string]any)
		if root[name] != version || entry["version"] != version || !strings.HasPrefix(entry["integrity"].(string), "sha512-") {
			t.Fatal(name, entry)
		}
	}
	patterns := strings.Split(imageFixtureRead(t, "Dockerfile.dockerignore"), "\n")
	for _, required := range []string{".git", ".aqp-bench", ".atl", "INIT.md", "**/.env", "**/.aws", "**/node_modules"} {
		found := false
		for _, p := range patterns {
			if p == required {
				found = true
			}
		}
		if !found {
			t.Errorf("missing build guard %s", required)
		}
	}
	readme := imageFixtureRead(t, "README.md")
	parts := strings.SplitN(readme, "```json\n", 2)
	if len(parts) != 2 {
		t.Fatal("missing documented agent configuration")
	}
	body := strings.SplitN(parts[1], "\n```", 2)[0]
	var example struct {
		Agents []struct {
			Command []string `json:"command"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(body), &example); err != nil {
		t.Fatal(err)
	}
	if len(example.Agents) != 1 || strings.Join(example.Agents[0].Command, " ") != "gentle-shell --link" {
		t.Fatal(example)
	}
}

func TestClaudeCodeImageRetainsVerifierToolsAndPinnedBinaries(t *testing.T) {
	dockerfile := imageDirRead(t, "claude-code-gentle-python", "Dockerfile")
	for _, required := range []string{
		"FROM python:3.11-slim-bookworm",
		"claude-code-linux-x64-2.1.332.tgz",
		"sha512sum -c",
		"sha256sum -c",
		"ARG WITH_GENTLE_AI=1",
		`if [ "${WITH_GENTLE_AI}" = "1" ]; then`,
		"COPY --from=fetch /out/ /usr/local/bin/",
		"DISABLE_AUTOUPDATER=1",
		"GENTLE_AI_NO_SELF_UPDATE=1",
		"pip install --no-cache-dir -r /tmp/requirements.txt",
		"USER agent",
		"ENV HOME=/home/agent",
		"WORKDIR /workspace",
		`CMD ["python", "--version"]`,
	} {
		if !strings.Contains(dockerfile, required) {
			t.Errorf("claude-code image missing %q", required)
		}
	}
	for _, forbidden := range []string{"COPY . .", "| bash", "| sh ", "| sh\n", "install.sh", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "npm install"} {
		if strings.Contains(dockerfile, forbidden) {
			t.Errorf("claude-code image contains forbidden pattern %q", forbidden)
		}
	}
	if !strings.Contains(imageDirRead(t, "claude-code-gentle-python", "requirements.txt"), "pytest>=8") {
		t.Error("missing selected Python verifier dependency")
	}
	apt := imageDirRead(t, "claude-code-gentle-python", "apt-packages.txt")
	for _, pkg := range []string{"ca-certificates", "git", "ripgrep"} {
		if !strings.Contains(apt, pkg) {
			t.Errorf("missing OS package %q", pkg)
		}
	}
	patterns := strings.Split(imageDirRead(t, "claude-code-gentle-python", "Dockerfile.dockerignore"), "\n")
	for _, required := range []string{".git", ".aqp-bench", ".atl", "INIT.md", "**/.env", "**/.aws", "**/.claude", "**/.claude.json", "**/.credentials.json", "**/auth.json", "**/credentials.json", "**/node_modules"} {
		found := false
		for _, p := range patterns {
			if p == required {
				found = true
			}
		}
		if !found {
			t.Errorf("missing build guard %s", required)
		}
	}
	if strings.Contains(dockerfile, "COPY --from=fetch /out/gentle-ai") {
		t.Error("gentle-ai must be optional, not copied unconditionally")
	}
	readme := imageDirRead(t, "claude-code-gentle-python", "README.md")
	if !strings.Contains(readme, "--build-arg WITH_GENTLE_AI=0") {
		t.Error("README must document building without gentle-ai")
	}
	parts := strings.SplitN(readme, "```json\n", 2)
	if len(parts) != 2 {
		t.Fatal("missing documented agent configuration")
	}
	body := strings.SplitN(parts[1], "\n```", 2)[0]
	var example struct {
		Agents []struct {
			Kind string `json:"kind"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(body), &example); err != nil {
		t.Fatal(err)
	}
	if len(example.Agents) != 1 || example.Agents[0].Kind != "claude-code" {
		t.Fatalf("unexpected example: %+v", example)
	}
}
