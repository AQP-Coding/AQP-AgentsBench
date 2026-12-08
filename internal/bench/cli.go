package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AQP-Coding/AQP-AgentsBench/internal/tui"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

// cliProgram keeps usage and error prefixes consistent across command entry points.
const cliProgram = "aqp-bench"

var cliCommands = []string{"validate", "run", "demo", "list", "show", "stop", "questions", "answer", "rerun", "dashboard", "tui"}

// Match argparse's negative-number positional syntax, not arbitrary dash-prefixed text.
var cliNegativeNumber = regexp.MustCompile(`^-(?:[0-9]+|[0-9]*\.[0-9]+)$`)

type cliArgs struct {
	command, artifacts, manifest, runID, requestID, reply string
	apiKeyEnv                                             string
	port                                                  int
	allowContainerOAuth                                   bool
	enableLaunch                                          bool
	// json prints the stored JSON record instead of human-readable text.
	json bool
}

type cliParseError struct {
	usage, program, message string
}

// Error returns the diagnostic without usage or program prefixes; CLI adds those.
func (e *cliParseError) Error() string { return e.message }

func rootUsage() string {
	return "aqp-bench [-h] [--artifacts ARTIFACTS] {" + strings.Join(cliCommands, ",") + "} ..."
}

func commandUsage(command string) string {
	switch command {
	case "validate":
		return "aqp-bench validate [-h] [--json] manifest"
	case "run":
		return "aqp-bench run [-h] [--api-key-env API_KEY_ENV] [--allow-container-oauth] [--json] manifest"
	case "show":
		return "aqp-bench show [-h] [--json] run_id"
	case "stop":
		return "aqp-bench stop [-h] [--json] run_id"
	case "questions":
		return "aqp-bench questions [-h] [--run-id RUN_ID] [--json]"
	case "answer":
		return "aqp-bench answer [-h] [--json] run_id request_id reply"
	case "rerun":
		return "aqp-bench rerun [-h] [--api-key-env API_KEY_ENV] [--allow-container-oauth] [--json] run_id"
	case "dashboard":
		return "aqp-bench dashboard [-h] [--port PORT] [--api-key-env API_KEY_ENV] [--enable-launch]"
	case "demo", "list":
		return "aqp-bench " + command + " [-h] [--json]"
	case "tui":
		return "aqp-bench tui [-h] [--api-key-env API_KEY_ENV] [--allow-container-oauth]"
	default:
		return "aqp-bench " + command + " [-h]"
	}
}

func rootHelp() string {
	return "usage: " + cliProgram + " [-h] [--artifacts ARTIFACTS] {" + strings.Join(cliCommands, ",") + "} ...\n\n" +
		"Local coding-agent benchmarks; Linux x86_64\n\n" +
		"positional arguments:\n" +
		"  {validate,run,demo,list,show,stop,questions,answer,rerun,dashboard,tui}\n" +
		"    validate            Validate a campaign without model calls or Docker\n" +
		"    run                 Run a campaign; requires prepared Docker images and an explicit API key\n" +
		"    demo                Offline simulation: mock provider and trusted local execution, no Docker or paid calls\n" +
		"    list                List retained run results\n" +
		"    show                Print a retained run result\n" +
		"    stop                Request agent stop; current workspace will still be evaluated\n" +
		"    questions           Show pending human requests and complete choice metadata\n" +
		"    answer              Submit one human reply; structured question replies use JSON\n" +
		"    rerun               Explicitly rerun a retained definition as a new linked run\n" +
		"    dashboard           Serve loopback-only live monitoring; read-only unless launch is opted in\n" +
		"    tui                 Interactive terminal UI for retained runs; needs an interactive terminal\n\n" +
		"options:\n" +
		"  -h, --help            show this help message and exit\n" +
		"  --artifacts ARTIFACTS Local persistent artifact directory\n"
}

func commandHelp(command string) string {
	usage := commandUsage(command)
	common := "usage: " + usage + "\n\n"
	options := "  -h, --help            show this help message and exit\n"
	if command != "dashboard" && command != "tui" {
		options += "  --json                Print the stored JSON instead of human-readable text\n"
	}
	switch command {
	case "validate":
		return common + "Validate a campaign without model calls or Docker\n\npositional arguments:\n  manifest\n\noptions:\n" + options
	case "run":
		return common + "Run a campaign; requires prepared Docker images and an explicit API key (or --allow-container-oauth for Antigravity and Claude Code)\n\npositional arguments:\n  manifest\n\noptions:\n" + options + "  --api-key-env API_KEY_ENV\n                        Explicit environment variable containing the provider key\n  --allow-container-oauth\n                        Opt in to ephemeral per-run OAuth login inside Antigravity and Claude Code containers (exposes a refresh token in container tmpfs during the run; see docs/security.md)\n"
	case "demo":
		return common + "Offline simulation: mock provider and trusted local execution, no Docker or paid calls\n\noptions:\n" + options
	case "list":
		return common + "List retained run results\n\noptions:\n" + options
	case "show":
		return common + "Print a retained run result\n\npositional arguments:\n  run_id\n\noptions:\n" + options
	case "stop":
		return common + "Request agent stop; current workspace will still be evaluated\n\npositional arguments:\n  run_id\n\noptions:\n" + options
	case "questions":
		return common + "Show pending human requests and complete choice metadata\n\noptions:\n" + options + "  --run-id RUN_ID\n"
	case "answer":
		return common + "Submit one human reply; structured question replies use JSON\n\npositional arguments:\n  run_id\n  request_id\n  reply                 Text, yes/no for confirmation, JSON string[][] for OpenCode questions, optionId for Antigravity permissions, or null to cancel\n\noptions:\n" + options
	case "rerun":
		return common + "Explicitly rerun a retained definition as a new linked run\n\npositional arguments:\n  run_id\n\noptions:\n" + options + "  --api-key-env API_KEY_ENV\n  --allow-container-oauth\n                        Opt in to ephemeral per-run OAuth login inside Antigravity and Claude Code containers\n"
	case "dashboard":
		return common + "Serve loopback-only live monitoring; read-only unless launch is opted in\n\noptions:\n" + options + "  --port PORT\n  --api-key-env API_KEY_ENV\n                        Environment variable containing the gateway key resolved server-side for launches\n  --enable-launch\n                        Opt in to POST /api/launch and bounded server-owned background runs\n"
	case "tui":
		return common + "Interactive terminal UI for retained runs: list, filter and read reports with live refresh, follow agents, answer questions, stop runs, and launch benchmark campaigns (key l). Needs an interactive terminal; use --artifacts before the command to choose the store.\n\noptions:\n" + options + "  --api-key-env API_KEY_ENV\n                        Environment variable containing the provider key for launched campaigns (default OPENROUTER_API_KEY)\n  --allow-container-oauth\n                        Opt in to ephemeral per-run OAuth login inside Antigravity and Claude Code containers for launched campaigns (the login code is entered in the TUI)\n"
	default:
		return rootHelp()
	}
}

// canonicalCLIOption expands an unambiguous long-option prefix, preserving any
// =value suffix. Unknown or ambiguous tokens remain unchanged for rejection.
func canonicalCLIOption(token string, names ...string) string {
	flag, value, hasValue := strings.Cut(token, "=")
	if !strings.HasPrefix(flag, "--") || len(flag) <= 2 {
		return token
	}
	match := ""
	for _, name := range names {
		if strings.HasPrefix(name, flag) {
			if match != "" {
				return token
			}
			match = name
		}
	}
	if match == "" {
		return token
	}
	if hasValue {
		return match + "=" + value
	}
	return match
}

// optionValue reads either =value or the next argument and advances index when
// consuming that argument. Negative numbers are values, not option names.
func optionValue(args []string, index *int, name string) (string, error) {
	token := args[*index]
	if strings.HasPrefix(token, name+"=") {
		return strings.TrimPrefix(token, name+"="), nil
	}
	if *index+1 >= len(args) || args[*index+1] == "--" || strings.HasPrefix(args[*index+1], "-") && !cliNegativeNumber.MatchString(args[*index+1]) {
		return "", fmt.Errorf("argument %s: expected one argument", name)
	}
	*index++
	return args[*index], nil
}

// parseCLIArgs preserves the original CLI option and positional-argument rules
// without reading credentials, opening storage, or mutating args.
func parseCLIArgs(args []string) (cliArgs, string, error) {
	args = append([]string(nil), args...)
	parsed := cliArgs{artifacts: ".aqp-bench", apiKeyEnv: "OPENROUTER_API_KEY", port: 8765}
	if len(args) == 0 {
		return parsed, "", &cliParseError{usage: rootUsage(), program: cliProgram, message: "the following arguments are required: command"}
	}
	commandIndex := -1
	for i := 0; i < len(args); i++ {
		token := canonicalCLIOption(args[i], "--help", "--artifacts")
		args[i] = token
		if token == "-h" || token == "--help" {
			return parsed, rootHelp(), nil
		}
		if token == "--artifacts" || strings.HasPrefix(token, "--artifacts=") {
			value, err := optionValue(args, &i, "--artifacts")
			if err != nil {
				return parsed, "", &cliParseError{usage: rootUsage(), program: cliProgram, message: err.Error()}
			}
			parsed.artifacts = value
			continue
		}
		if strings.HasPrefix(token, "-") {
			return parsed, "", &cliParseError{usage: rootUsage(), program: cliProgram, message: "unrecognized arguments: " + token}
		}
		parsed.command, commandIndex = token, i
		break
	}
	if commandIndex < 0 {
		return parsed, "", &cliParseError{usage: rootUsage(), program: cliProgram, message: "the following arguments are required: command"}
	}
	if !containsString(cliCommands, parsed.command) {
		return parsed, "", &cliParseError{usage: rootUsage(), program: cliProgram, message: fmt.Sprintf("invalid choice: %q (choose from %s)", parsed.command, strings.Join(cliCommands, ", "))}
	}
	remaining := args[commandIndex+1:]
	optionsEnded := false
	for _, token := range remaining {
		if token == "--" {
			optionsEnded = true
			continue
		}
		if !optionsEnded && (token == "-h" || canonicalCLIOption(token, "--help") == "--help") {
			return parsed, commandHelp(parsed.command), nil
		}
	}
	positionals := []string{}
	optionsEnded = false
	for i := 0; i < len(remaining); i++ {
		token := remaining[i]
		if token == "--" && !optionsEnded {
			optionsEnded = true
			continue
		}
		if !optionsEnded && strings.HasPrefix(token, "-") && !cliNegativeNumber.MatchString(token) {
			var allowed []string
			switch parsed.command {
			case "run", "rerun":
				allowed = []string{"--api-key-env", "--allow-container-oauth", "--json"}
			case "questions":
				allowed = []string{"--run-id", "--json"}
			case "dashboard":
				allowed = []string{"--port", "--api-key-env", "--enable-launch"}
			case "tui":
				allowed = []string{"--api-key-env", "--allow-container-oauth"}
			default:
				allowed = []string{"--json"}
			}
			token = canonicalCLIOption(token, allowed...)
			remaining[i] = token
			if (parsed.command == "run" || parsed.command == "rerun" || parsed.command == "tui") && token == "--allow-container-oauth" {
				parsed.allowContainerOAuth = true
				continue
			}
			if parsed.command == "dashboard" && token == "--enable-launch" {
				parsed.enableLaunch = true
				continue
			}
			if parsed.command != "dashboard" && parsed.command != "tui" && token == "--json" {
				parsed.json = true
				continue
			}
			option := ""
			for _, name := range allowed {
				if name != "--allow-container-oauth" && name != "--enable-launch" && name != "--json" && (token == name || strings.HasPrefix(token, name+"=")) {
					option = name
					break
				}
			}
			if option == "" {
				return parsed, "", &cliParseError{usage: commandUsage(parsed.command), program: cliProgram + " " + parsed.command, message: "unrecognized arguments: " + token}
			}
			value, err := optionValue(remaining, &i, option)
			if err != nil {
				return parsed, "", &cliParseError{usage: commandUsage(parsed.command), program: cliProgram + " " + parsed.command, message: err.Error()}
			}
			switch option {
			case "--api-key-env":
				parsed.apiKeyEnv = value
			case "--run-id":
				parsed.runID = value
			case "--port":
				port, parseErr := strconv.Atoi(value)
				if parseErr != nil {
					return parsed, "", &cliParseError{usage: commandUsage(parsed.command), program: cliProgram + " " + parsed.command, message: fmt.Sprintf("argument --port: invalid int value: %q", value)}
				}
				parsed.port = port
			}
			continue
		}
		positionals = append(positionals, token)
	}
	minimum, maximum := 0, 0
	switch parsed.command {
	case "validate", "run", "show", "stop", "rerun":
		minimum, maximum = 1, 1
	case "answer":
		minimum, maximum = 3, 3
	}
	if len(positionals) < minimum || len(positionals) > maximum {
		extraStart := min(maximum, len(positionals))
		message := "unrecognized arguments: " + strings.Join(positionals[extraStart:], " ")
		if len(positionals) < minimum {
			missing := map[string]string{
				"validate": "manifest", "run": "manifest", "show": "run_id", "stop": "run_id", "rerun": "run_id",
				"answer": "run_id request_id reply",
			}[parsed.command]
			got := min(len(positionals), minimum)
			parts := strings.Fields(missing)
			message = "the following arguments are required: " + strings.Join(parts[got:], ", ")
		}
		return parsed, "", &cliParseError{usage: commandUsage(parsed.command), program: cliProgram + " " + parsed.command, message: message}
	}
	if len(positionals) > 0 {
		switch parsed.command {
		case "validate", "run":
			parsed.manifest = positionals[0]
		case "show", "stop", "rerun":
			parsed.runID = positionals[0]
		case "answer":
			parsed.runID, parsed.requestID, parsed.reply = positionals[0], positionals[1], positionals[2]
		}
	}
	return parsed, "", nil
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// CLI is the public command boundary. The artifact store is opened only after
// parse-time checks, manifest validation, and live-key selection succeed.
func CLI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	parsed, help, err := parseCLIArgs(args)
	if help != "" {
		_, _ = io.WriteString(stdout, help)
		return 0
	}
	if err != nil {
		var parseErr *cliParseError
		if errors.As(err, &parseErr) {
			fmt.Fprintf(stderr, "usage: %s\n%s: error: %s\n", parseErr.usage, parseErr.program, parseErr.message)
		} else {
			fmt.Fprintf(stderr, "Error: %v\n", err)
		}
		return 2
	}
	if err := ctx.Err(); err != nil {
		return 130
	}
	writeJSON := func(value any) error { return json.NewEncoder(stdout).Encode(value) }
	// emit prints JSON with --json and human-readable text otherwise; text gets
	// colors only on a color-capable terminal.
	emit := func(value any, render func(io.Writer)) error {
		if parsed.json {
			return writeJSON(value)
		}
		render(cliOutput(stdout, nil))
		return nil
	}
	writeError := func(err error) int {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return 130
		}
		fmt.Fprintf(stderr, "Error: %v\n", cliError(err))
		return 2
	}
	switch parsed.command {
	case "validate":
		campaign, loadErr := LoadCampaign(parsed.manifest)
		if loadErr != nil {
			return writeError(loadErr)
		}
		warnings := []any{}
		for _, task := range records(campaign["tasks"]) {
			if repository := object(task["repository"]); len(repository) > 0 {
				_, messages, checkErr := preflightRepository(ctx, repository)
				if checkErr != nil {
					return writeError(checkErr)
				}
				for _, message := range messages {
					warnings = append(warnings, message)
				}
			}
		}
		planned := len(ExpandRuns(campaign))
		if err := emit(Record{"valid": true, "runs": planned, "warnings": warnings}, func(w io.Writer) { renderValidation(w, planned, warnings) }); err != nil {
			return writeError(err)
		}
		return 0
	case "run":
		campaign, loadErr := LoadCampaign(parsed.manifest)
		if loadErr != nil {
			return writeError(loadErr)
		}
		if campaignNeedsContainerOAuth(campaign) && !parsed.allowContainerOAuth {
			return writeError(errors.New(containerOAuthOptInError))
		}
		var key string
		if campaignNeedsGatewayKey(campaign) {
			var keyErr error
			key, keyErr = selectedAPIKey(parsed.apiKeyEnv)
			if keyErr != nil {
				return writeError(keyErr)
			}
		}
		store, storeErr := NewStore(parsed.artifacts)
		if storeErr != nil {
			return writeError(storeErr)
		}
		defer store.Close()
		results, runErr := RunCampaign(ctx, campaign, store, RunOptions{
			APIKey:              key,
			AllowContainerOAuth: parsed.allowContainerOAuth,
			OAuthInput:          os.Stdin,
			Notify:              cliNotify(stderr, parsed.json),
		})
		if runErr != nil {
			return writeError(runErr)
		}
		aggregate := Aggregate(results)
		if err := emit(Record{"runs": results, "aggregate": aggregate}, func(w io.Writer) { renderCampaign(w, results, aggregate) }); err != nil {
			return writeError(err)
		}
		for _, result := range results {
			if text(result["status"]) != "completed" {
				return 1
			}
		}
		return 0
	case "demo":
		store, storeErr := NewStore(parsed.artifacts)
		if storeErr != nil {
			return writeError(storeErr)
		}
		defer store.Close()
		result, demoErr := RunDemo(ctx, store)
		if demoErr != nil {
			return writeError(demoErr)
		}
		if err := emit(result, func(w io.Writer) { renderRun(w, result) }); err != nil {
			return writeError(err)
		}
		if result["status"] == "completed" && number(object(result["evaluation"])["score_percent"]) == 100 {
			return 0
		}
		return 1
	case "tui":
		if !tuiTerminal(stdout) {
			fmt.Fprintln(stderr, "Error: aqp-bench tui needs an interactive terminal; use aqp-bench list or aqp-bench show instead")
			return 2
		}
		store, storeErr := NewStore(parsed.artifacts)
		if storeErr != nil {
			return writeError(storeErr)
		}
		defer store.Close()
		if tuiErr := runTUI(ctx, store, parsed.artifacts, os.Stdin, stdout, tuiLaunchOptions{APIKeyEnv: parsed.apiKeyEnv, AllowContainerOAuth: parsed.allowContainerOAuth}); tuiErr != nil {
			return writeError(tuiErr)
		}
		return 0
	case "list", "questions", "dashboard":
		store, storeErr := NewStore(parsed.artifacts)
		if storeErr != nil {
			return writeError(storeErr)
		}
		defer store.Close()
		switch parsed.command {
		case "list":
			runs, listErr := store.List()
			if listErr != nil {
				return writeError(listErr)
			}
			if err := emit(runs, func(w io.Writer) { renderRunList(w, runs) }); err != nil {
				return writeError(err)
			}
			return 0
		case "questions":
			questions, listErr := cliPendingQuestions(store, parsed.runID)
			if listErr != nil {
				return writeError(listErr)
			}
			if err := emit(questions, func(w io.Writer) { renderQuestions(w, questions) }); err != nil {
				return writeError(err)
			}
			return 0
		case "dashboard":
			dashboard, dashboardErr := NewDashboardWithOptions(store, parsed.port, DashboardOptions{
				EnableLaunch: parsed.enableLaunch,
				APIKeyEnv:    parsed.apiKeyEnv,
			})
			if dashboardErr != nil {
				return writeError(dashboardErr)
			}
			defer dashboard.Close()
			fmt.Fprintln(stdout, "Live monitoring: "+dashboard.URL)
			<-ctx.Done()
			if errors.Is(ctx.Err(), context.Canceled) {
				return 130
			}
			return 130
		}
	case "show", "stop", "answer", "rerun":
		database := filepath.Join(parsed.artifacts, "bench.sqlite3")
		if info, statErr := os.Stat(database); statErr != nil || !info.Mode().IsRegular() {
			if statErr != nil && !os.IsNotExist(statErr) {
				return writeError(statErr)
			}
			return writeError(errors.New("No retained benchmark store at the selected artifact directory"))
		}
		store, storeErr := NewStore(parsed.artifacts)
		if storeErr != nil {
			return writeError(storeErr)
		}
		defer store.Close()
		resolved, resolveErr := resolveRunID(store, parsed.runID)
		if resolveErr != nil {
			return writeError(resolveErr)
		}
		parsed.runID = resolved
		switch parsed.command {
		case "show":
			result, getErr := store.Get(parsed.runID)
			if getErr != nil {
				return writeError(getErr)
			}
			if err := emit(result, func(w io.Writer) { renderRun(w, result) }); err != nil {
				return writeError(err)
			}
			return 0
		case "stop":
			if stopErr := stopRun(store, parsed.runID); stopErr != nil {
				return writeError(stopErr)
			}
			if err := emit(Record{"stop_requested": parsed.runID}, func(w io.Writer) {
				renderNotice(w, "Stop requested for run "+parsed.runID+". Its workspace will still be evaluated.")
			}); err != nil {
				return writeError(err)
			}
			return 0
		case "answer":
			return cliAnswer(store, parsed, stdout, stderr)
		case "rerun":
			return cliRerun(ctx, store, parsed, stdout, stderr)
		}
	}
	return 0
}

func selectedAPIKey(name string) (string, error) {
	value := os.Getenv(name)
	if value == "" {
		return "", fmt.Errorf("Set the explicitly selected API-key environment variable %s", name)
	}
	return value, nil
}

// cliPendingQuestions filters pending questions to running runs without changing
// their insertion order. An empty runID includes requests from all runs.
func cliPendingQuestions(store *Store, runID string) ([]Record, error) {
	result := []Record{}
	questions, err := store.Questions(runID)
	if err != nil {
		return nil, err
	}
	for _, question := range questions {
		run, err := store.Get(text(question["run_id"]))
		if err != nil {
			return nil, err
		}
		if run["status"] == "running" {
			result = append(result, question)
		}
	}
	return result, nil
}

// answerRequest is the answer path shared by `aqp-bench answer` and the TUI:
// it finds the pending request, requires a running run, validates the reply
// with CoerceAnswer and stores it. The error text is exactly what the CLI
// prints after "Error: ".
func answerRequest(store *Store, runID, requestID, reply string) error {
	questions, err := store.Questions(runID)
	if err != nil {
		return cliError(err)
	}
	var question Record
	for _, candidate := range questions {
		if candidate["id"] == requestID {
			question = candidate
			break
		}
	}
	if question == nil {
		return errors.New("Unknown or already answered request")
	}
	run, err := store.Get(runID)
	if err != nil {
		return cliError(err)
	}
	if run["status"] != "running" {
		return errors.New("Run is no longer waiting for agent replies")
	}
	if _, err := CoerceAnswer(reply, object(question["metadata"])); err != nil {
		return err
	}
	answered, err := store.Answer(runID, requestID, reply)
	if err != nil {
		return err
	}
	if !answered {
		return errors.New("Request was already answered")
	}
	return nil
}

func cliAnswer(store *Store, args cliArgs, stdout, stderr io.Writer) int {
	if err := answerRequest(store, args.runID, args.requestID, args.reply); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	var err error
	if args.json {
		err = json.NewEncoder(stdout).Encode(Record{"answered": args.requestID})
	} else {
		renderNotice(cliOutput(stdout, nil), "Answer recorded for request "+args.requestID+".")
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	return 0
}

// stopRun is the stop path shared by `aqp-bench stop` and the TUI: only a run
// that is preparing or running can be stopped; the marker is idempotent.
func stopRun(store *Store, runID string) error {
	result, err := store.Get(runID)
	if err != nil {
		return err
	}
	if status := text(result["status"]); status != "preparing" && status != "running" {
		return errors.New("Run is not currently executing an agent")
	}
	return store.Stop(runID)
}

func cliRerun(ctx context.Context, store *Store, args cliArgs, stdout, stderr io.Writer) int {
	old, err := store.Get(args.runID)
	if err != nil {
		if !args.allowContainerOAuth {
			if _, keyErr := selectedAPIKey(args.apiKeyEnv); keyErr != nil {
				fmt.Fprintf(stderr, "Error: %v\n", keyErr)
				return 2
			}
		}
		fmt.Fprintf(stderr, "Error: %v\n", cliError(err))
		return 2
	}
	if old["simulation"] == true {
		if !args.allowContainerOAuth {
			if _, keyErr := selectedAPIKey(args.apiKeyEnv); keyErr != nil {
				fmt.Fprintf(stderr, "Error: %v\n", keyErr)
				return 2
			}
		}
		fmt.Fprintln(stderr, "Error: Use demo for offline simulation; rerun is for live definitions")
		return 2
	}
	runDir, err := store.RunDir(args.runID)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	definitionBytes, err := os.ReadFile(filepath.Join(runDir, "definition.json"))
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	var definition Record
	if err := decodeJSON(definitionBytes, &definition); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	campaign := Record{"version": 1, "tasks": []any{definition["task"]}, "agents": []any{definition["agent"]},
		"models": []any{definition["model"]}, "harnesses": []any{definition["harness"]}, "trials": 1,
		"concurrency": 1, "limits": definition["limits"]}
	if campaignNeedsContainerOAuth(campaign) && !args.allowContainerOAuth {
		fmt.Fprintf(stderr, "Error: %s\n", containerOAuthOptInError)
		return 2
	}
	var key string
	if campaignNeedsGatewayKey(campaign) {
		key, err = selectedAPIKey(args.apiKeyEnv)
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 2
		}
	}
	results, err := RunCampaign(ctx, campaign, store, RunOptions{
		APIKey:              key,
		AllowContainerOAuth: args.allowContainerOAuth,
		OAuthInput:          os.Stdin,
		Notify:              cliNotify(stderr, args.json),
	})
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", cliError(err))
		if errors.Is(ctx.Err(), context.Canceled) {
			return 130
		}
		return 2
	}
	for _, result := range results {
		result["rerun_of"] = args.runID
		if err := store.Save(result); err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 2
		}
	}
	aggregate := Aggregate(results)
	if args.json {
		err = json.NewEncoder(stdout).Encode(Record{"runs": results, "aggregate": aggregate})
	} else {
		renderCampaign(cliOutput(stdout, nil), results, aggregate)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 2
	}
	for _, result := range results {
		if text(result["status"]) != "completed" {
			return 1
		}
	}
	return 0
}

func cliError(err error) error {
	const prefix, suffix = "run ", " not found"
	message := err.Error()
	if strings.HasPrefix(message, prefix) && strings.HasSuffix(message, suffix) {
		quoted := strings.TrimSuffix(strings.TrimPrefix(message, prefix), suffix)
		if missing, parseErr := strconv.Unquote(quoted); parseErr == nil {
			return fmt.Errorf("'%s'", missing)
		}
	}
	return err
}

// cliNotify prints runner notices on stderr. A pending human request arrives
// as a JSON line; without --json it is shown as readable text instead.
func cliNotify(stderr io.Writer, raw bool) func(string) {
	return func(message string) {
		var question Record
		if !raw && strings.HasPrefix(message, "{") && decodeJSON([]byte(message), &question) == nil && question["request_id"] != nil {
			renderQuestions(cliOutput(stderr, nil), []Record{{"id": question["request_id"], "run_id": question["run_id"],
				"question": question["question"], "metadata": question["metadata"]}})
			return
		}
		fmt.Fprintln(stderr, message)
	}
}

// resolveRunID accepts a full run ID or a unique prefix of one, such as the
// eight characters shown in tables.
func resolveRunID(store *Store, id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", errors.New("A run ID is required")
	}
	_, getErr := store.Get(id)
	if getErr == nil {
		return id, nil
	}
	runs, err := store.List()
	if err != nil {
		return "", err
	}
	matches := []string{}
	for _, run := range runs {
		if candidate := text(run["id"]); strings.HasPrefix(candidate, id) {
			matches = append(matches, candidate)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		// Keep the store's own error for unknown IDs (an existing contract).
		return "", getErr
	default:
		return "", fmt.Errorf("Run ID %s matches %d runs; use more characters", id, len(matches))
	}
}

// tuiTerminal reports whether both stdin and the command's stdout are
// interactive terminals; the TUI cannot run on pipes or files.
func tuiTerminal(stdout io.Writer) bool {
	file, ok := stdout.(*os.File)
	return ok && term.IsTerminal(file.Fd()) && term.IsTerminal(os.Stdin.Fd())
}

// runTUI starts the terminal UI on an open store. Package tui cannot import
// bench (bench starts it), so the shared readable renderer reaches it through
// the exported TUIRenderRun and TUIRunTable adapters below.
func runTUI(ctx context.Context, store *Store, artifacts string, in io.Reader, out io.Writer, launch tuiLaunchOptions) error {
	cfg := tuiConfig(store, artifacts)
	launcher := newTUILauncher(store, launch)
	launcher.attach(&cfg)
	defer launcher.Stop()
	return tui.Run(ctx, cfg, in, out)
}

// tuiConfig wires the TUI to the store: runs, the incremental event reader of
// the agent view, and the shared renderers.
func tuiConfig(store *Store, artifacts string) tui.Config {
	return tui.Config{
		Source:      store,
		Events:      store,
		Artifacts:   artifacts,
		RunTable:    TUIRunTable,
		RenderRun:   TUIRenderRun,
		AgentHeader: TUIAgentHeader,
		Questions:   func() ([]Record, error) { return cliPendingQuestions(store, "") },
		Answer:      func(runID, requestID, reply string) error { return answerRequest(store, runID, requestID, reply) },
		Stop:        func(runID string) error { return stopRun(store, runID) },
		NoColor:     os.Getenv("NO_COLOR") != "",
	}
}

// tuiBuffer collects rendered text and reports the pane width to the renderer.
type tuiBuffer struct {
	bytes.Buffer
	width int
}

func (b *tuiBuffer) Width() int { return b.width }

// TUIRenderRun renders the readable run report (the text `aqp-bench show`
// prints) fitted to width. With color, styles are kept for the TUI to
// downsample to the terminal profile; without, the text is plain.
func TUIRenderRun(run Record, width int, color bool) string {
	buffer := &tuiBuffer{width: width}
	profile := colorprofile.NoTTY
	if color {
		profile = colorprofile.TrueColor
	}
	renderRun(&colorprofile.Writer{Forward: buffer, Profile: profile}, run)
	return buffer.String()
}

// TUIRunTable renders runs as the shared runs table fitted to width and
// returns its lines: top border, header, separator, one line per run, bottom
// border.
func TUIRunTable(runs []Record, width int, color bool) []string {
	rendered := runTable(runs, width)
	if !color {
		rendered = ansi.Strip(rendered)
	}
	return strings.Split(rendered, "\n")
}

// TUIAgentHeader renders the agent view header of a run as three lines fitted
// to width: agent and model, task with trial and status, and agent time with
// the token counts the run record holds so far. For a run still in progress
// the time is elapsed since it started, measured at now.
func TUIAgentHeader(run Record, now time.Time, width int, color bool) []string {
	status := text(run["status"])
	var elapsed any
	label := "agent time"
	if timing, ok := run["timing"].(Record); ok {
		elapsed = timing["agent_seconds"]
	}
	if started := run["started_at"]; numeric(started) && (status == "preparing" || status == "running" || status == "evaluating") {
		elapsed, label = float64(now.UnixNano())/1e9-number(started), "elapsed"
	}
	metrics, _ := run["metrics"].(Record)
	trial := ""
	if numeric(run["trial"]) {
		trial = " · trial " + formatNumber(run["trial"])
	}
	lines := []string{
		styleTitle.Render(cleanField(run["agent"])) + styleMuted.Render(" · "+cleanField(run["model"])),
		cleanField(run["task"]) + styleMuted.Render(trial+" · ") + statusBadge(status),
		styleMuted.Render(label+" ") + formatDurationField(elapsed) + styleMuted.Render(" · tokens in ") + formatCount(metrics["input_tokens"]) +
			styleMuted.Render(" / out ") + formatCount(metrics["output_tokens"]),
	}
	for i, line := range lines {
		if !color {
			line = ansi.Strip(line)
		}
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return lines
}
