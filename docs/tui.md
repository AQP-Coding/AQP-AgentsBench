# Terminal UI

`aqp-bench tui` is an interactive terminal UI for retained runs. It opens the SQLite store in the artifact directory directly (no HTTP, no dashboard needed) and refreshes it about once per second, so runs started from another terminal appear as they are written.

```bash
aqp-bench --artifacts /tmp/aqp-demo tui
```

`--artifacts` is a root option and goes before the command, like every other `aqp-bench` command; the default is `.aqp-bench`. `tui` has no `--json` option. Without an interactive terminal on both stdin and stdout it exits with code 2 and `Error: aqp-bench tui needs an interactive terminal; use aqp-bench list or aqp-bench show instead`, without opening the store.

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

## Not in this slice yet

The TUI cannot yet answer pending questions, stop a run, or launch campaigns. These views are planned next in [#31](https://github.com/AQP-Coding/AQP-AgentsBench/issues/31). Use `aqp-bench questions`, `answer`, `stop`, and `run` meanwhile.

## Development

The TUI lives in `internal/tui` and does not import `internal/bench` (which starts it). `internal/bench/cli.go` hands it the store (which also serves `EventsAfter` for the agent view) and exported adapters, `TUIRunTable`, `TUIRenderRun` and `TUIAgentHeader`, which delegate to the shared renderer. Model tests run without a terminal.
