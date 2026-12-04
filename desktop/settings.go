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
	return s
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
