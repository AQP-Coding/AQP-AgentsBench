# Terminal UI

`aqp-bench tui` is an interactive terminal UI for retained runs. It opens the SQLite store in the artifact directory directly (no HTTP, no dashboard needed) and refreshes it about once per second, so runs started from another terminal appear as they are written.

```bash
aqp-bench --artifacts /tmp/aqp-demo tui
```

`--artifacts` is a root option and goes before the command, like every other `aqp-bench` command; the default is `.aqp-bench`. `tui` has no `--json` option. It accepts `--api-key-env API_KEY_ENV` (default `OPENROUTER_API_KEY`) and `--allow-container-oauth`, which mean the same as for `aqp-bench run` and apply to campaigns launched from the TUI (see below). Without an interactive terminal on both stdin and stdout it exits with code 2 and `Error: aqp-bench tui needs an interactive terminal; use aqp-bench list or aqp-bench show instead`, without opening the store.

## What it shows

- **Header:** logo, `AQP-AgentsBench`, the artifact directory, and `updated hh:mm:ss`, the time of the last successful store read.
- **Runs list:** newest first, with the same columns and colors as `aqp-bench list`. Columns drop by priority when the panel is narrow. The selection follows the run ID, so it stays on the same run when new runs arrive and rows move.
- **Run report:** the same readable report as `aqp-bench show` (local `DD/MM/YYYY hh:mm:ss` times, durations, colored score), fitted to the panel and scrollable.
- **Footer:** a status line (run count, active filter, or the store-read error, which keeps the last rows on screen) and the keys available in the current view.

Stored text (task names, errors, agent output) passes through the same cleaning as the CLI, which removes terminal control sequences.

## Keys

| Key | Action |
| --- | --- |
| `↑` `↓` / `j` `k` | Move in the list, or scroll the report when it has focus |
| `PgUp` `PgDn`, `g` `G`, `Home` `End` | Page, first, last |
| `Enter` | Open the selected run's report |
| `a` | Open the live agent view of the selected run (from the list or the report) |
| `u` | Open the questions view (listed only while questions are pending) |
| `x` | Stop the selected run (listed only for a preparing or running run) |
| `l` | Launch a campaign (see below) |
| `o` | Enter the container login code when one is awaited |
| `Esc` | Back to the list; clear the filter |
| `Tab` | Switch between list and report |
| `/` | Filter by task, agent, model, status, or ID; `Enter` keeps it, `Esc` clears it |
| `?` | Show or hide the key help |
| `q`, `Ctrl+C` | Quit |

While typing a filter every printable key is text, so `q`, `j`, `k`, and `?` do not trigger shortcuts; `Ctrl+C` still quits.

## Sizes

- **100 columns or more:** list and report side by side.
- **Below 100 columns:** one panel at a time; `Enter` or `Tab` shows the report, `Esc` or `Tab` returns.
- **80x24** is supported. The logo appears only on terminals at least 80 columns by 32 rows.
- **Below 50x12** the TUI shows a size message; `q` and `Ctrl+C` still quit. Resizing recomputes the layout.

## Colors and NO_COLOR

Colors come from the logo palette (navy, ice white, circuit blue) and follow the terminal's detected color support. With a non-empty `NO_COLOR` the TUI uses no colors and no logo (the plain title `AQP-AgentsBench` is shown); selection stays visible through a `›` marker and reverse video, and statuses keep their words and symbols.

## Live agent view

`a` opens the session of the selected run as a transcript, so you can follow the agent as if you were using it directly. It uses the full width of the terminal; `Esc` or `Tab` goes back, and `Enter` still opens the report.

- **Header:** agent and model, task, trial and status, agent time and the tokens the run record holds so far. The numbers come from the run record and refresh with the store polling (about once per second). For a run in progress the time is elapsed since it started.
- **Transcript**, built from the run's stored events:
  - Assistant text. Streamed fragments (`partial`) of the same agent are joined into one message. OpenCode sends the chunks and then the whole message again; a final message that only repeats the text already assembled from that agent's fragments is not shown twice.
  - Thinking, shown as one muted line (`✻ thinking · N lines`) and expanded with `t`.
  - Tool calls as one line (`✓ Bash  {"command":"ls"}`), paired with their result by tool ID: `✓` for success, `✗` in red for an error, `…` while the result is pending. The output is collapsed to 3 lines with a count of the rest; `e` expands inputs and outputs. A result with no matching call is shown on its own as `result (no matching call)`.
  - Lifecycle markers (`── agent started ──`) and sub-agent activity indented under its parent (`│`, one level per parent).
  - Events of an unknown type appear as a muted `type · text` line, read-only. Pending questions are not answered here yet.
- **Follow mode:** the view stays on the newest line. Any scroll that moves up pauses it and the status line says `follow paused — End to resume`; `End` (or `G`, or scrolling down to the end) resumes. While paused, new events do not move the view.
- **Refresh:** new events are read incrementally by sequence number, about every 275 ms while the run is preparing, running, or evaluating, and about every second once it is finished. A failed read shows `✗ Event read failed` on the status line and keeps what is on screen; the next successful read clears it. At most the last 3,000 events are kept in memory (a note at the top says how many older ones are not shown); a tool result whose call was dropped is shown unpaired.
- All event text is cleaned of terminal control sequences and wrapped to the terminal width.

| Key (agent view) | Action |
| --- | --- |
| `↑` `↓` / `j` `k`, `PgUp` `PgDn` | Scroll; scrolling up pauses follow |
| `End`, `G` | Jump to the newest line and follow |
| `Home`, `g` | Jump to the first line |
| `t` | Show or hide thinking |
| `e` | Expand or collapse tool inputs and outputs |
| `Esc`, `Tab` | Back to the list |

What each agent reports is what its adapter records, nothing is invented (see [agents.md](agents.md)): Claude Code reports text, thinking, tool calls and results, and sub-agent attribution; Antigravity reports message and thought chunks, tool calls and results; Pi reports text and thinking deltas and tool executions; OpenCode reports text and reasoning parts, tool states, and child sessions as sub-agents. Thinking appears only where the agent exposes it. Antigravity, Pi and OpenCode shapes are from their documented protocols and have not been verified against live runs.

## Questions and stop

A footer badge such as `? 2 questions pending` counts the pending human questions of running runs (the same set `aqp-bench questions` lists). Press `u` for the questions view: one row per question, and below it the selected question's run, request ID, text, and full stored metadata (method, offered options, structured questions). `r` narrows the view to the run selected in the list and back to all runs; `Enter` answers; `Esc` goes back. In the agent view of a run with a pending question, the status line shows the question and `u` answers it directly.

| Key (questions view) | Action |
| --- | --- |
| `↑` `↓` / `j` `k`, `g` `G` | Move |
| `Enter` | Answer the selected question |
| `r` | This run only / all runs |
| `Esc`, `Tab` | Back to the list |

**Answering.** `Enter` opens a dialog. Questions with offered replies (Antigravity `optionId` options, OpenCode permission `once`/`always`/`reject`, confirmations `yes`/`no`, select options) show a list: move with `↑` `↓` and submit with `Enter`. The last entry, `null`, cancels the request. Other questions show a text input (JSON for structured questions, as in `aqp-bench answer`); `Enter` submits, `Ctrl+U` clears. Replies are validated by the same code as `aqp-bench answer`, so an invalid reply shows its error inside the dialog and the dialog stays open. The dialog keeps the keyboard until it is submitted or cancelled with `Esc`: `q`, `j`, `/`, `?`, `x`, and `u` are typed text (`Ctrl+C` still quits), and pasted newlines become spaces instead of submitting. After success the footer confirms `Answer recorded` and the list refreshes.

**Stopping.** `x` on a preparing or running run opens a confirmation naming the run (short ID, task, agent, model): the agent stops and its workspace is still evaluated. `y` confirms; `n` or `Esc` cancels; any other key is ignored. For any other run the footer says why stop is unavailable. It uses the same rule and marker as `aqp-bench stop`.

## Launching campaigns

`l` opens the launch view in three steps: choose a benchmark (the same catalog the dashboard lists, discovered under `./benchmarks` relative to the directory you start `aqp-bench` from), choose or type a model, then confirm with `Enter`. In the model step `↑` `↓` pick from the catalog models (the campaign's own models plus the OpenRouter list when reachable) and any typed text filters them; a typed model outside the catalog is allowed under the same default policy as the dashboard. `Esc` goes back one step. The same validation as the dashboard runs before anything starts, and its messages (unknown benchmark, invalid model, custom-model policy) appear in the view.

A launched campaign runs inside the TUI process, with a context the TUI owns, through the same runner as `aqp-bench run`. Its messages go to the launch log below the steps, and its runs appear in the list through the normal store refresh. When the first new run reaches `running` (after any container login), its agent view opens by itself so the agent's messages and tool calls show as they happen; it waits while a dialog is open, takes over only the launch view or the runs list, and clears the list filter. `Esc` returns to the list; later runs of the campaign are opened with `a`. Credentials follow `run`: a campaign that needs the model gateway reads the key from the `--api-key-env` variable and refuses to start with `Set the explicitly selected API-key environment variable NAME` when it is empty; a campaign for Antigravity or Claude Code refuses to start unless `--allow-container-oauth` was given. Without the launch callbacks (never the case for `aqp-bench tui`) key `l` is hidden.

**Container login.** When a launched campaign signs in inside a container, the footer shows `login code needed` and a dialog opens on the sign-in step. Press `c` to copy the whole sign-in URL to the clipboard (OSC 52; Windows Terminal, iTerm2, kitty, WezTerm and recent xterm support it, and inside tmux it needs `set -g set-clipboard on`), and the dialog moves to the code field and asks for the code: open the URL in a browser, sign in, paste the code and press `Enter`. `Enter` or a paste also moves to the code field without copying. On the code field every key is text, so `c` is typed; `Esc` then `o` brings back the sign-in step. The code is shown as dots, sent only to that campaign's login input, and never kept in the model, the log, notifications or the store. `Esc` closes the dialog for later and `o` reopens it.

**Quitting.** With launched campaigns running, `q` or `Ctrl+C` asks first: `y` stops them, waits (up to 90 seconds) while they clean up their containers (`Stopping…`) and then exits; `n` or `Esc` returns. With nothing running, quitting is immediate.

Known limits: the dialog cannot tell a login that failed from one still waiting, so `Esc` it and check the log.

## Development

The TUI lives in `internal/tui` and does not import `internal/bench` (which starts it). `internal/bench/cli.go` hands it callbacks for launching (`tui_launch.go`, built on the dashboard's catalog scan and manifest preparation), pending questions, answering and stopping (`answerRequest` and `stopRun`, the same functions behind `aqp-bench answer` and `stop`), the store (which also serves `EventsAfter` for the agent view) and exported adapters, `TUIRunTable`, `TUIRenderRun` and `TUIAgentHeader`, which delegate to the shared renderer. Model tests run without a terminal.
