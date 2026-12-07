package tui

import (
	"context"
	"errors"
	"io"

	tea "charm.land/bubbletea/v2"
)

// Run starts the TUI on the given terminal streams and blocks until the user
// quits or ctx is cancelled. Bubble Tea restores the terminal (alternate
// screen, raw mode, cursor) on every exit path, including cancellation.
func Run(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	program := tea.NewProgram(New(cfg), tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out))
	_, err := program.Run()
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
