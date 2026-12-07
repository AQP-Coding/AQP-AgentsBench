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

## Not in this slice yet

The TUI cannot yet show the live agent events and messages of a running agent, answer pending questions, stop a run, or launch campaigns. These views are planned next in [#31](https://github.com/AQP-Coding/AQP-AgentsBench/issues/31). Use `aqp-bench questions`, `answer`, `stop`, and `run` meanwhile.

## Development

The TUI lives in `internal/tui` and does not import `internal/bench` (which starts it). `internal/bench/cli.go` hands it the store and two exported adapters, `TUIRunTable` and `TUIRenderRun`, which delegate to the shared renderer. Model tests run without a terminal.
