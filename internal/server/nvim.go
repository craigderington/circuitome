package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// JumpResult describes the outcome of a Neovim editor jump request.
type JumpResult struct {
	OK      bool   `json:"ok"`
	Jumped  bool   `json:"jumped"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message,omitempty"`
}

// CommandRunner executes an external command and returns its combined output.
type CommandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// NvimBridge validates repository-scoped paths and dispatches remote jumps to Neovim.
type NvimBridge struct {
	repoRoot   string
	realRoot   string
	socketPath string

	mu     sync.RWMutex
	runner CommandRunner
	logger func(format string, args ...any)
}

// ErrPathTraversal is returned when a jump target resolves outside the repository root.
var ErrPathTraversal = errors.New("path escapes repository root")

// NewNvimBridge creates a Neovim RPC bridge scoped to repoRoot.
// If socketPath is empty, it auto-detects the $NVIM environment variable.
func NewNvimBridge(repoRoot, socketPath string) *NvimBridge {
	if socketPath == "" {
		socketPath = os.Getenv("NVIM")
	}

	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		absRoot = filepath.Clean(repoRoot)
	}
	realRoot := absRoot
	if resolved, err := filepath.EvalSymlinks(absRoot); err == nil {
		realRoot = resolved
	}

	return &NvimBridge{
		repoRoot:   absRoot,
		realRoot:   realRoot,
		socketPath: socketPath,
		runner:     defaultCommandRunner,
		logger:     log.Printf,
	}
}

func defaultCommandRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}

// SetCommandRunner overrides the command execution function (primarily for unit tests).
func (b *NvimBridge) SetCommandRunner(fn CommandRunner) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if fn == nil {
		b.runner = defaultCommandRunner
		return
	}
	b.runner = fn
}

// SetLogger overrides the logger used for fallback jump intents.
func (b *NvimBridge) SetLogger(fn func(format string, args ...any)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if fn == nil {
		b.logger = log.Printf
		return
	}
	b.logger = fn
}

// SocketPath returns the configured or auto-detected Neovim socket path.
func (b *NvimBridge) SocketPath() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.socketPath
}

// Jump navigates an active Neovim instance to relOrAbsFile at the given 1-based line.
// It rejects any path that escapes repoRoot (including via `..` or symlinks).
// If no active Neovim socket is present, it logs the jump intent and succeeds cleanly.
func (b *NvimBridge) Jump(relOrAbsFile string, line int) (JumpResult, error) {
	if strings.TrimSpace(relOrAbsFile) == "" {
		return JumpResult{OK: false, Message: "file path is required"}, errors.New("file path is required")
	}
	if strings.ContainsAny(relOrAbsFile, "\x00\r\n") {
		return JumpResult{OK: false, Message: "invalid control characters in path"}, errors.New("invalid control characters in path")
	}

	if line < 1 {
		line = 1
	}

	absPath, relPath, err := b.resolveWithinRepo(relOrAbsFile)
	if err != nil {
		return JumpResult{
			OK:      false,
			Jumped:  false,
			File:    relOrAbsFile,
			Line:    line,
			Message: err.Error(),
		}, err
	}

	b.mu.RLock()
	sock := b.socketPath
	runner := b.runner
	logger := b.logger
	b.mu.RUnlock()

	if sock == "" {
		logger("cartograph: jump intent %s:%d (no active nvim socket)", relPath, line)
		return JumpResult{
			OK:      true,
			Jumped:  false,
			File:    relPath,
			Line:    line,
			Message: "no active nvim socket; logged jump intent",
		}, nil
	}

	if _, err := os.Stat(sock); err != nil {
		logger("cartograph: jump intent %s:%d (nvim socket unavailable: %s)", relPath, line, sock)
		return JumpResult{
			OK:      true,
			Jumped:  false,
			File:    relPath,
			Line:    line,
			Message: "no active nvim socket; logged jump intent",
		}, nil
	}

	escapedPath := strings.ReplaceAll(absPath, " ", `\ `)
	remoteCmd := fmt.Sprintf("<Esc>:e +%d %s<CR>zz", line, escapedPath)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := runner(ctx, "nvim", "--server", sock, "--remote-send", remoteCmd)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return JumpResult{
			OK:      false,
			Jumped:  false,
			File:    relPath,
			Line:    line,
			Message: fmt.Sprintf("nvim jump failed: %s", msg),
		}, fmt.Errorf("nvim remote-send failed: %w", err)
	}

	return JumpResult{
		OK:      true,
		Jumped:  true,
		File:    relPath,
		Line:    line,
		Message: fmt.Sprintf("jumped to %s:%d", relPath, line),
	}, nil
}

// resolveWithinRepo validates that target resides strictly inside b.repoRoot / b.realRoot,
// protecting against both lexical `..` traversal and symlink escapes.
func (b *NvimBridge) resolveWithinRepo(target string) (absPath, relPath string, err error) {
	var candidate string
	if filepath.IsAbs(target) {
		candidate = filepath.Clean(target)
	} else {
		candidate = filepath.Clean(filepath.Join(b.repoRoot, target))
	}

	// First check lexical containment against repoRoot (and realRoot when repoRoot itself is a symlink).
	if !isWithin(b.repoRoot, candidate) && !isWithin(b.realRoot, candidate) {
		return "", "", fmt.Errorf("%w: %s", ErrPathTraversal, target)
	}

	// Resolve symlinks on the target or its deepest existing ancestor so symlinks
	// pointing outside repoRoot are rejected even if the leaf file does not exist yet.
	resolved, err := evalSymlinksAllowMissing(candidate)
	if err != nil {
		return "", "", fmt.Errorf("resolve path %q: %w", target, err)
	}

	if !isWithin(b.realRoot, resolved) {
		return "", "", fmt.Errorf("%w: %s", ErrPathTraversal, target)
	}

	rel, err := filepath.Rel(b.realRoot, resolved)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", "", fmt.Errorf("%w: %s", ErrPathTraversal, target)
	}

	return resolved, filepath.ToSlash(rel), nil
}

func isWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func evalSymlinksAllowMissing(path string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	}

	// Walk up until we find an existing ancestor, resolve its symlinks, then re-append tail.
	cur := path
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}
