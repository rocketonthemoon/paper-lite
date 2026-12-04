package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxRecentWorkspaces = 8

// DesktopSettings stores persistent desktop preferences (default location, startup mode, recents).
type DesktopSettings struct {
	DefaultWorkspaceDir string   `json:"defaultWorkspaceDir"`
	LastWorkspaceDir    string   `json:"lastWorkspaceDir,omitempty"`
	RecentWorkspaces    []string `json:"recentWorkspaces"`
	AutoOpenDefault     bool     `json:"autoOpenDefault"`
	// MissingWorkspaces lists the recent folders that can't be found right now (an unplugged drive, a deleted
	// folder), so the picker can mark them. Worked out when settings are handed to the UI; never saved.
	MissingWorkspaces []string `json:"missingWorkspaces,omitempty"`
}

func defaultSettingsPath() string {
	if p := strings.TrimSpace(os.Getenv("WEFT_DESKTOP_SETTINGS")); p != "" {
		return p
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		return filepath.Join(cfgDir, "weft", "desktop-settings.json")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".weft", "desktop-settings.json")
	}
	return "desktop-settings.json"
}

func defaultWorkspaceLocation() string {
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, "Documents", "Weft")
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		return filepath.Join(cfgDir, "weft", "workspaces")
	}
	return "data"
}

func resolveDataDir() string {
	for _, key := range []string{"WEFT_DATA_DIR", "DATA_DIR"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		return filepath.Join(cfgDir, "weft")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".weft")
	}
	return "data"
}

func explicitEnvDataDir() string {
	for _, key := range []string{"WEFT_DATA_DIR", "DATA_DIR"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

func normalizeDirPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, "~\\") {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", errors.New("could not resolve home directory")
		}
		if trimmed == "~" {
			trimmed = home
		} else {
			trimmed = filepath.Join(home, trimmed[2:])
		}
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func validateWorkspaceDir(raw string) (string, error) {
	norm, err := normalizeDirPath(raw)
	if err != nil {
		return "", err
	}
	if norm == "" {
		return "", errors.New("workspace folder path is required")
	}
	if info, statErr := os.Stat(norm); statErr == nil && !info.IsDir() {
		return "", fmt.Errorf("%s is a file, not a folder", norm)
	}
	return norm, nil
}

func ensureDirExists(dir string) error {
	clean, err := validateWorkspaceDir(dir)
	if err != nil {
		return err
	}
	return os.MkdirAll(clean, 0o755)
}

func defaultDesktopSettings() DesktopSettings {
	defDir := defaultWorkspaceLocation()
	if norm, err := normalizeDirPath(defDir); err == nil && norm != "" {
		defDir = norm
	}
	return DesktopSettings{
		DefaultWorkspaceDir: defDir,
		RecentWorkspaces:    []string{},
		AutoOpenDefault:     false,
	}
}

func normalizeDesktopSettings(s DesktopSettings) DesktopSettings {
	def := defaultDesktopSettings()
	if strings.TrimSpace(s.DefaultWorkspaceDir) == "" {
		s.DefaultWorkspaceDir = def.DefaultWorkspaceDir
	} else if norm, err := normalizeDirPath(s.DefaultWorkspaceDir); err == nil && norm != "" {
		s.DefaultWorkspaceDir = norm
	}
	if strings.TrimSpace(s.LastWorkspaceDir) != "" {
		if norm, err := normalizeDirPath(s.LastWorkspaceDir); err == nil {
			s.LastWorkspaceDir = norm
		}
	}
	seen := make(map[string]struct{}, len(s.RecentWorkspaces))
	cleanRecent := make([]string, 0, len(s.RecentWorkspaces))
	for _, r := range s.RecentWorkspaces {
		norm, err := normalizeDirPath(r)
		if err != nil || norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		cleanRecent = append(cleanRecent, norm)
		if len(cleanRecent) >= maxRecentWorkspaces {
			break
		}
	}
	s.RecentWorkspaces = cleanRecent
	s.MissingWorkspaces = nil
	return s
}

// withMissing returns s with MissingWorkspaces filled in. It stats each recent folder, so call it without locks held.
func withMissing(s DesktopSettings) DesktopSettings {
	s.MissingWorkspaces = nil
	for _, dir := range s.RecentWorkspaces {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			s.MissingWorkspaces = append(s.MissingWorkspaces, dir)
		}
	}
	return s
}

// checkWorkspaceChoice refuses folders that would make a poor workspace when the user picks one: the top of a
// drive, the home folder itself, a folder inside another workspace, or a folder that already holds other files
// (weft would scatter projects/, fonts/, assets/ and workspace.json among them). An empty or missing folder, or
// an existing workspace, is fine.
func checkWorkspaceChoice(dir string) error {
	if filepath.Dir(dir) == dir {
		return fmt.Errorf("%s is the top of a drive. Choose or create a folder for weft inside it", dir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && sameDir(home, dir) {
		return fmt.Errorf("Choose a folder inside your home folder, such as %s, not the home folder itself", filepath.Join(home, "weft"))
	}
	for p := filepath.Dir(dir); filepath.Dir(p) != p; p = filepath.Dir(p) {
		if fileExists(filepath.Join(p, "workspace.json")) {
			return fmt.Errorf("%s is inside the weft workspace %s. Open that folder instead", dir, p)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("can't read %s: %w", dir, err)
	}
	others := 0
	for _, e := range entries {
		switch name := e.Name(); {
		case name == "workspace.json", name == "projects" && e.IsDir():
			return nil // already a workspace
		case strings.HasPrefix(name, "."), name == "desktop.ini", name == "Thumbs.db":
			// hidden and system files don't count
		default:
			others++
		}
	}
	if others > 0 {
		return fmt.Errorf("%s already has other files in it. Choose an empty folder or a weft workspace, or make a new folder such as %s", dir, filepath.Join(dir, "weft"))
	}
	return nil
}

func sameDir(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(ia, ib)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// checkWritable creates and removes a file in dir: a read-only folder (a mounted disk image, a locked network
// share) fails here, before the open workspace is closed, instead of halfway through the switch.
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".weft-write-test-*")
	if err != nil {
		return fmt.Errorf("can't save in %s: %w", dir, err)
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

func cloneDesktopSettings(s DesktopSettings) DesktopSettings {
	out := s
	if s.RecentWorkspaces == nil {
		out.RecentWorkspaces = []string{}
	} else {
		out.RecentWorkspaces = append([]string(nil), s.RecentWorkspaces...)
	}
	return out
}

func recordWorkspace(s *DesktopSettings, dir string) {
	clean, err := normalizeDirPath(dir)
	if err != nil || clean == "" {
		return
	}
	s.LastWorkspaceDir = clean
	next := make([]string, 0, maxRecentWorkspaces)
	next = append(next, clean)
	for _, item := range s.RecentWorkspaces {
		norm, err := normalizeDirPath(item)
		if err != nil || norm == "" || norm == clean {
			continue
		}
		next = append(next, norm)
		if len(next) >= maxRecentWorkspaces {
			break
		}
	}
	s.RecentWorkspaces = next
}

func removeRecentWorkspaceEntry(s *DesktopSettings, dir string) {
	clean, err := normalizeDirPath(dir)
	if err != nil || clean == "" {
		clean = strings.TrimSpace(dir)
	}
	next := make([]string, 0, len(s.RecentWorkspaces))
	for _, item := range s.RecentWorkspaces {
		if item == clean || item == dir {
			continue
		}
		next = append(next, item)
	}
	s.RecentWorkspaces = next
	if s.LastWorkspaceDir == clean || s.LastWorkspaceDir == dir {
		s.LastWorkspaceDir = ""
	}
}

func loadDesktopSettings(path string) (DesktopSettings, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return defaultDesktopSettings(), nil
		}
		return defaultDesktopSettings(), err
	}
	var parsed DesktopSettings
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return defaultDesktopSettings(), err
	}
	return normalizeDesktopSettings(parsed), nil
}

func saveDesktopSettings(path string, s DesktopSettings) error {
	clean := normalizeDesktopSettings(s)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".desktop-settings-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}
