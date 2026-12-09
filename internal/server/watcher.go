package server

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

const defaultWatchDebounce = 150 * time.Millisecond

var skippedDirs = map[string]struct{}{
	".git":         {},
	"node_modules": {},
	"dist":         {},
	"bin":          {},
	"vendor":       {},
	"target":       {},
	"__pycache__":  {},
	".venv":        {},
	"venv":         {},
}

var watchedExtensions = map[string]struct{}{
	".go":  {},
	".c":   {},
	".h":   {},
	".ts":  {},
	".tsx": {},
	".py":  {},
	".rs":  {},
}

// Watcher monitors source files in a repository and invokes a debounced callback on change.
type Watcher struct {
	repoRoot string
	debounce time.Duration
	onChange func()
	fsw      *fsnotify.Watcher
}

// NewWatcher creates a recursive source-file watcher rooted at repoRoot.
// If debounce <= 0, it defaults to 150ms.
func NewWatcher(repoRoot string, debounce time.Duration, onChange func()) (*Watcher, error) {
	if debounce <= 0 {
		debounce = defaultWatchDebounce
	}

	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve watch root: %w", err)
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}

	w := &Watcher{
		repoRoot: absRoot,
		debounce: debounce,
		onChange: onChange,
		fsw:      fsw,
	}

	if err := w.addDirRecursive(absRoot); err != nil {
		_ = fsw.Close()
		return nil, err
	}

	return w, nil
}

// Run blocks until ctx is cancelled, invoking onChange after debounced source edits.
func (w *Watcher) Run(ctx context.Context) error {
	defer func() {
		_ = w.fsw.Close()
	}()

	var (
		timer   *time.Timer
		timerCh <-chan time.Time
	)

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerCh = nil
		}
	}

	resetTimer := func() {
		if timer == nil {
			timer = time.NewTimer(w.debounce)
			timerCh = timer.C
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(w.debounce)
		}
	}

	defer stopTimer()

	for {
		select {
		case <-ctx.Done():
			return nil

		case event, ok := <-w.fsw.Events:
			if !ok {
				return nil
			}
			if w.handleEvent(event) {
				resetTimer()
			}

		case _, ok := <-w.fsw.Errors:
			if !ok {
				return nil
			}
			// Transient watcher errors (e.g. removed dirs) are non-fatal.

		case <-timerCh:
			timer = nil
			timerCh = nil
			if w.onChange != nil && ctx.Err() == nil {
				w.onChange()
			}
		}
	}
}

// Close closes the underlying fsnotify watcher.
func (w *Watcher) Close() error {
	return w.fsw.Close()
}

func (w *Watcher) handleEvent(event fsnotify.Event) bool {
	if event.Name == "" {
		return false
	}

	// If a new directory is created, start watching it recursively.
	if event.Op.Has(fsnotify.Create) {
		if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
			if !shouldSkipDir(filepath.Base(event.Name)) {
				_ = w.addDirRecursive(event.Name)
			}
			return false
		}
	}

	relevantOp := event.Op.Has(fsnotify.Write) ||
		event.Op.Has(fsnotify.Create) ||
		event.Op.Has(fsnotify.Rename) ||
		event.Op.Has(fsnotify.Remove)
	if !relevantOp {
		return false
	}

	return isWatchedFile(event.Name)
}

func (w *Watcher) addDirRecursive(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if path != w.repoRoot && shouldSkipDir(d.Name()) {
			return filepath.SkipDir
		}
		if addErr := w.fsw.Add(path); addErr != nil {
			// Ignore race if directory vanished during walk.
			if os.IsNotExist(addErr) {
				return nil
			}
			return addErr
		}
		return nil
	})
}

func shouldSkipDir(name string) bool {
	if name == "" || name == "." {
		return false
	}
	if strings.HasPrefix(name, ".") {
		return true
	}
	_, skip := skippedDirs[name]
	return skip
}

func isWatchedFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	_, ok := watchedExtensions[ext]
	return ok
}
