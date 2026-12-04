package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopSettingsLoadSaveAndRecents(t *testing.T) {
	settingsPath := filepath.Join(t.TempDir(), "nested", "desktop-settings.json")

	// Missing file returns clean defaults.
	initial, err := loadDesktopSettings(settingsPath)
	if err != nil {
		t.Fatalf("loadDesktopSettings missing: %v", err)
	}
	if initial.DefaultWorkspaceDir == "" {
		t.Fatal("expected non-empty DefaultWorkspaceDir")
	}
	if initial.AutoOpenDefault {
		t.Fatal("expected AutoOpenDefault=false by default")
	}
	if len(initial.RecentWorkspaces) != 0 {
		t.Fatalf("expected empty RecentWorkspaces, got %v", initial.RecentWorkspaces)
	}

	// Record 10 workspaces, expect dedup + cap at 8, most recent first.
	for i := 1; i <= 10; i++ {
		dir := filepath.Join(t.TempDir(), "ws", string(rune('a'+i)))
		recordWorkspace(&initial, dir)
	}
	if len(initial.RecentWorkspaces) != maxRecentWorkspaces {
		t.Fatalf("RecentWorkspaces len=%d, want %d", len(initial.RecentWorkspaces), maxRecentWorkspaces)
	}
	first := initial.RecentWorkspaces[0]
	// Re-recording an existing entry moves it to front without duplicates.
	target := initial.RecentWorkspaces[4]
	recordWorkspace(&initial, target)
	if initial.RecentWorkspaces[0] != target || initial.LastWorkspaceDir != target {
		t.Fatalf("expected %q moved to front, got %v", target, initial.RecentWorkspaces)
	}
	if len(initial.RecentWorkspaces) != maxRecentWorkspaces {
		t.Fatalf("expected dedup to keep len=%d, got %d", maxRecentWorkspaces, len(initial.RecentWorkspaces))
	}
	if initial.RecentWorkspaces[1] != first {
		t.Fatalf("expected previous first %q at index 1, got %q", first, initial.RecentWorkspaces[1])
	}

	defWS := filepath.Join(t.TempDir(), "DefaultWeft")
	initial.DefaultWorkspaceDir = defWS
	initial.AutoOpenDefault = true
	if err := saveDesktopSettings(settingsPath, initial); err != nil {
		t.Fatalf("saveDesktopSettings: %v", err)
	}

	reloaded, err := loadDesktopSettings(settingsPath)
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if reloaded.DefaultWorkspaceDir != defWS || !reloaded.AutoOpenDefault {
		t.Fatalf("reloaded mismatch: %+v", reloaded)
	}
	if len(reloaded.RecentWorkspaces) != maxRecentWorkspaces || reloaded.LastWorkspaceDir != target {
		t.Fatalf("reloaded recents mismatch: %+v", reloaded)
	}

	// Removing a recent workspace clears LastWorkspaceDir when matching.
	removeRecentWorkspaceEntry(&reloaded, target)
	if reloaded.LastWorkspaceDir != "" {
		t.Fatalf("expected LastWorkspaceDir cleared, got %q", reloaded.LastWorkspaceDir)
	}
	if len(reloaded.RecentWorkspaces) != maxRecentWorkspaces-1 {
		t.Fatalf("expected %d recents after remove, got %d", maxRecentWorkspaces-1, len(reloaded.RecentWorkspaces))
	}
}

func TestValidateWorkspaceDirRejectsFilesAndExpandsTilde(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := validateWorkspaceDir(filePath); err == nil {
		t.Fatal("expected validateWorkspaceDir to reject regular file")
	}
	if _, err := validateWorkspaceDir("   "); err == nil {
		t.Fatal("expected validateWorkspaceDir to reject empty string")
	}

	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		got, err := normalizeDirPath("~/Documents/WeftTest")
		if err != nil {
			t.Fatalf("normalizeDirPath ~: %v", err)
		}
		if !strings.HasPrefix(got, home) {
			t.Fatalf("expected %q to expand home %q", got, home)
		}
	}
}

func TestCheckWorkspaceChoice(t *testing.T) {
	root := t.TempDir()
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkWorkspaceChoice(empty); err != nil {
		t.Fatalf("empty folder refused: %v", err)
	}
	if err := checkWorkspaceChoice(filepath.Join(root, "not-yet")); err != nil {
		t.Fatalf("missing folder (to be created) refused: %v", err)
	}
	// Hidden files don't make a folder "full".
	_ = os.WriteFile(filepath.Join(empty, ".DS_Store"), nil, 0o644)
	if err := checkWorkspaceChoice(empty); err != nil {
		t.Fatalf("folder with only .DS_Store refused: %v", err)
	}

	busy := filepath.Join(root, "documents")
	_ = os.MkdirAll(busy, 0o755)
	_ = os.WriteFile(filepath.Join(busy, "taxes.pdf"), []byte("x"), 0o644)
	if err := checkWorkspaceChoice(busy); err == nil || !strings.Contains(err.Error(), "other files") {
		t.Fatalf("folder with other files: err = %v", err)
	}

	ws := filepath.Join(root, "ws")
	_ = os.MkdirAll(filepath.Join(ws, "projects"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "workspace.json"), []byte("{}"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("x"), 0o644)
	if err := checkWorkspaceChoice(ws); err != nil {
		t.Fatalf("existing workspace refused: %v", err)
	}
	if err := checkWorkspaceChoice(filepath.Join(ws, "projects")); err == nil || !strings.Contains(err.Error(), "inside the weft workspace") {
		t.Fatalf("folder inside a workspace: err = %v", err)
	}
	if err := checkWorkspaceChoice(string(filepath.Separator)); err == nil {
		t.Fatal("the filesystem root was accepted")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if err := checkWorkspaceChoice(home); err == nil {
			t.Fatal("the home folder was accepted")
		}
	}
}

func TestWithMissingMarksUnavailableRecents(t *testing.T) {
	here := t.TempDir()
	gone := filepath.Join(here, "unplugged")
	s := withMissing(DesktopSettings{RecentWorkspaces: []string{here, gone}})
	if len(s.MissingWorkspaces) != 1 || s.MissingWorkspaces[0] != gone {
		t.Fatalf("MissingWorkspaces = %v, want [%s]", s.MissingWorkspaces, gone)
	}
	if normalizeDesktopSettings(s).MissingWorkspaces != nil {
		t.Fatal("MissingWorkspaces must not be saved")
	}
}
