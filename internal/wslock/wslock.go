// Package wslock keeps one weft process per workspace folder. Two processes writing the same workspace.json
// and project files (two desktop windows, or the desktop app and `npm start` with the same DATA_DIR) overwrite
// each other's changes, so the second one is refused instead.
package wslock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FileName is the lock file kept in the workspace folder while it's open.
const FileName = ".weft.lock"

// ErrLocked is returned (wrapped) when another process holds the workspace.
var ErrLocked = errors.New("this workspace is open in another weft window")

// Lock is a held workspace lock. The operating system releases it when the process exits, even after a crash,
// so a stale lock file left behind doesn't block the next start.
type Lock struct {
	f *os.File
}

// Acquire takes the lock on dir (which must exist), or fails with ErrLocked if another process has it.
func Acquire(dir string) (*Lock, error) {
	path := filepath.Join(dir, FileName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("lock workspace: %w", err)
	}
	if err := lockFile(f); err != nil {
		holder := ""
		if b, readErr := os.ReadFile(path); readErr == nil {
			if pid := strings.TrimSpace(string(b)); pid != "" {
				holder = " (process " + pid + ")"
			}
		}
		_ = f.Close()
		return nil, fmt.Errorf("%w%s: %s", ErrLocked, holder, dir)
	}
	// Who holds it, for the message above; best effort.
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return &Lock{f: f}, nil
}

// Release gives the lock up. It's safe to call more than once and on nil.
func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = unlockFile(l.f)
	_ = l.f.Close()
	l.f = nil
}
