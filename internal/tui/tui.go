package tui

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"

	tea "github.com/charmbracelet/bubbletea"
)

// Run connects to the local Circuitome WebSocket hub and runs the interactive Bubbletea TUI.
func Run(ctx context.Context, wsURL string, webURL string) error {
	client, err := DialWS(ctx, wsURL)
	if err != nil {
		return fmt.Errorf("connect to circuitome server: %w", err)
	}
	defer func() {
		_ = client.Close()
	}()

	model := NewModel(client, client.Events(), webURL)
	program := tea.NewProgram(
		model,
		tea.WithAltScreen(),
		tea.WithContext(ctx),
	)

	if _, err := program.Run(); err != nil {
		return fmt.Errorf("run tui: %w", err)
	}
	return nil
}

func openURLInBrowser(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}
