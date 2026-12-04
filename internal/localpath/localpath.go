// Package localpath decides which local files an agent may import by path (add_font / add_asset filePath).
//
// An imported file is copied into the asset or font library, which any client of the server can read back,
// so a path import must not become a way to read arbitrary files the server's user can read (SSH keys,
// cloud credentials, browser profiles). Paths are resolved (symlinks included) and must lie under an
// allowed root, with no hidden (dot) file or directory below that root.
package localpath

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rocketonthemoon/weft/internal/model"
)

// RootsEnv lists the directories path imports may read from, separated by the OS path-list separator
// (":" or ";"). When unset, the working directory, the home directory and the temp directory are allowed.
const RootsEnv = "WEFT_IMPORT_ROOT"

// Roots returns the allowed import roots, resolved.
func Roots() []string {
	var raw []string
	if env := strings.TrimSpace(os.Getenv(RootsEnv)); env != "" {
		raw = filepath.SplitList(env)
	} else {
		if wd, err := os.Getwd(); err == nil {
			raw = append(raw, wd)
		}
		if home, err := os.UserHomeDir(); err == nil {
			raw = append(raw, home)
		}
		raw = append(raw, os.TempDir())
	}
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if abs, err := filepath.Abs(r); err == nil {
			r = abs
		}
		if res, err := filepath.EvalSymlinks(r); err == nil {
			r = res
		}
		out = append(out, filepath.Clean(r))
	}
	return out
}

// Check resolves p and returns the real path if it may be imported, or a 403 explaining why not.
// A path that doesn't exist is returned unchanged so the caller reports it as not found.
func Check(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", model.NewHttpError(400, fmt.Sprintf("Invalid file path: %s", p))
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return p, nil
		}
		return "", model.NewHttpError(400, fmt.Sprintf("Invalid file path: %s", p))
	}
	for _, root := range Roots() {
		rel, err := filepath.Rel(root, real)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if strings.HasPrefix(part, ".") {
				return "", model.NewHttpError(403, fmt.Sprintf("Refusing to import %s: hidden files and folders (like .ssh or .config) can't be imported", p))
			}
		}
		return real, nil
	}
	return "", model.NewHttpError(403, fmt.Sprintf("Refusing to import %s: it is outside the folders imports may read (the working, home and temp folders; set %s to change them)", p, RootsEnv))
}
