package projects

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

// A throttled flush that has already taken a project's pending write must still write it when the open
// project is switched before it gets the disk: otherwise the last edits of the previous project are lost.
func TestPendingWriteSurvivesProjectSwitchDuringFlush(t *testing.T) {
	dir := t.TempDir()
	var cur atomic.Pointer[types.Doc]
	s := NewStore(Deps{
		DataDir:           dir,
		PersistThrottleMs: 60_000, // the test drives the flushes itself
		GetState:          func() *types.Doc { return cur.Load() },
		GetStateSnapshot:  func() *types.Doc { return cur.Load() },
	})
	t.Cleanup(func() { _ = s.Close() })

	docA := &types.Doc{ID: "projA", Name: "A", Version: 7, Pages: []string{}, Nodes: map[string]*types.Layer{}}
	docB := &types.Doc{ID: "projB", Name: "B", Pages: []string{}, Nodes: map[string]*types.Layer{}}
	cur.Store(docA)
	s.Persist(true) // the last edit to A, waiting for the throttle

	// Another disk job is running, so the timer flush below has to wait for the disk.
	s.diskMu.Lock()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = s.FlushWrites() }() // the throttle timer firing
	time.Sleep(50 * time.Millisecond)
	go func() { // OpenProject(B): flush, then switch the open document
		defer wg.Done()
		_ = s.FlushWrites()
		cur.Store(docB)
	}()
	time.Sleep(50 * time.Millisecond)
	s.diskMu.Unlock()
	wg.Wait()

	raw, err := os.ReadFile(filepath.Join(dir, "projects", "projA.json"))
	if err != nil {
		t.Fatalf("project A was never written: %v", err)
	}
	var got types.Doc
	if err := json.Unmarshal(raw, &got); err != nil || got.Version != 7 {
		t.Fatalf("project A file has version %d (err %v), want 7", got.Version, err)
	}
}

// An unreadable workspace.json is kept aside and the project list rebuilt from the project files, instead
// of being replaced by an empty workspace that orphans every project on disk.
func TestCorruptWorkspaceIsRecoveredFromProjectFiles(t *testing.T) {
	dir := t.TempDir()
	st := newStack(t, dir, -1)
	if err := st.store.LoadWorkspace(context.Background()); err != nil {
		t.Fatalf("LoadWorkspace: %v", err)
	}
	openFalse := false
	ref, err := st.store.CreateProject(context.Background(), "Client site", CreateProjectOpts{Open: &openFalse})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	st.close(t)

	wsFile := filepath.Join(dir, "workspace.json")
	if err := os.WriteFile(wsFile, []byte(`{"projects": [ {"id": "trunc`), 0o644); err != nil {
		t.Fatal(err)
	}

	st2 := newStack(t, dir, -1)
	if err := st2.store.LoadWorkspace(context.Background()); err != nil {
		t.Fatalf("LoadWorkspace after corruption: %v", err)
	}
	defer st2.close(t)

	found := false
	for _, p := range st2.store.GetWorkspaceProjects() {
		if p.ID == ref.ID {
			found = true
			if p.Name != "Client site" {
				t.Errorf("recovered name %q, want %q", p.Name, "Client site")
			}
		}
	}
	if !found {
		t.Fatalf("project %s missing after workspace.json corruption: %+v", ref.ID, st2.store.GetWorkspaceProjects())
	}
	matches, _ := filepath.Glob(wsFile + ".corrupt-*")
	if len(matches) != 1 {
		t.Fatalf("expected the corrupt workspace.json to be kept aside, found %v", matches)
	}
	if b, _ := os.ReadFile(matches[0]); !strings.Contains(string(b), "trunc") {
		t.Fatalf("backup doesn't hold the original bytes: %q", b)
	}
}

// Sidecar files (<id>.sessions.json, <id>.remote.json, …) are never mistaken for projects.
func TestOrphanAdoptionIgnoresSidecarFiles(t *testing.T) {
	dir := t.TempDir()
	pdir := filepath.Join(dir, "projects")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := model.NewID()
	page := model.EmptyPage("Page 1", "")
	doc := types.Doc{ID: id, Name: "Orphan", Pages: []string{page.ID}, RootID: page.ID, Nodes: map[string]*types.Layer{page.ID: &page}}
	b, _ := json.Marshal(doc)
	_ = os.WriteFile(filepath.Join(pdir, id+".json"), b, 0o644)
	_ = os.WriteFile(filepath.Join(pdir, id+".sessions.json"), []byte(`[]`), 0o644)
	_ = os.WriteFile(filepath.Join(pdir, id+".remote.json"), []byte(`{}`), 0o644)

	s := NewStore(Deps{DataDir: dir})
	added := s.adoptOrphanProjects()
	if added != 1 || len(s.workspace.Projects) != 1 || s.workspace.Projects[0].ID != id {
		t.Fatalf("adopted %d: %+v, want exactly project %s", added, s.workspace.Projects, id)
	}
}
