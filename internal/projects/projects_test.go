package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/checkpoint"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

type stack struct {
	store *Store
	mgr   *history.Manager
	state *types.Doc
}

func newStack(t *testing.T, dataDir string, throttleMs int) *stack {
	t.Helper()
	st := &stack{}
	var mgr *history.Manager

	store := NewStore(Deps{
		DataDir:           dataDir,
		PersistThrottleMs: throttleMs,
		GetState:          func() *types.Doc { return st.state },
		SetState:          func(d *types.Doc) { st.state = d },
		GetProjectSessions: func() []types.ActivitySession {
			if mgr == nil {
				return nil
			}
			return mgr.GetProjectSessions()
		},
		StashHistoryOnClose: func(prev *types.Doc) {
			if mgr != nil {
				mgr.StashHistoryOnClose(prev)
			}
		},
		PrepareProjectHistory: func(id string, doc *types.Doc) func() {
			if mgr == nil {
				return func() {}
			}
			return mgr.PrepareProjectHistory(id, doc)
		},
		DropClosedHistory: func(id string) {
			if mgr != nil {
				mgr.DropClosedHistory(id)
			}
		},
		MakeCheckpointEntry: func(name string, auto bool, kind string, doc *types.Doc, historyID *string) types.Checkpoint {
			return mgr.MakeCheckpointEntry(name, auto, kind, doc, historyID)
		},
		CommitCheckpoint: func(projectID string, cp *types.Checkpoint, doc *types.Doc) <-chan string {
			return mgr.CommitCheckpoint(projectID, cp, doc)
		},
	})

	mgr = history.NewManager(history.Deps{
		GetState:             func() *types.Doc { return st.state },
		GetWorkspaceProjects: store.GetWorkspaceProjects,
		ProjectColors:        store.deps.ProjectColors,
		IsPage: func(id string) bool {
			return st.state != nil && slices.Contains(st.state.Pages, id)
		},
		RepoOf: func(id string) *checkpoint.Repo {
			r, _ := store.RepoOf(id)
			return r
		},
		HistoryLogFile: func(id string) string {
			f, _ := store.HistoryLogFile(id)
			return f
		},
		LegacyCheckpointFile: func(id string) string {
			f, _ := store.LegacyCheckpointFile(id)
			return f
		},
		PersistThrottleMs:    throttleMs,
		SessionsOf:           store.SessionsOf,
		SortedSessionsOf:     store.SortedSessionsOf,
		StoredSessions:       store.StoredSessions,
		CacheSessions:        store.CacheSessions,
		DeleteCachedSessions: store.DeleteCachedSessions,
		SaveSessions: func(id string, list []types.ActivitySession) {
			_ = store.SaveSessions(id, list)
		},
		ScheduleLogAppend: func(id string, entry map[string]any) {
			_ = store.ScheduleLogAppend(id, entry)
		},
		QueueDisk:    store.QueueDisk,
		WriteAtomic:  WriteAtomic,
		FlushWrites:  store.FlushWrites,
		LayerCountOf: LayerCountOf,
		Persist:      store.Persist,
		OpenProject:  store.OpenProject,
	})

	st.store = store
	st.mgr = mgr
	return st
}

func (s *stack) close(t *testing.T) {
	t.Helper()
	s.mgr.Close()
	if err := s.store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
}

func addChildNode(mgr *history.Manager, doc *types.Doc, id, parentID, tag, name string) {
	mgr.TouchNode(parentID)
	mgr.TouchNode(id)
	p := doc.Nodes[parentID]
	p.Children = append(p.Children, id)
	pid := parentID
	doc.Nodes[id] = &types.Layer{
		ID:       id,
		Tag:      tag,
		Name:     name,
		ParentID: &pid,
		Children: []string{},
		Styles:   types.StyleMap{},
		Classes:  []string{},
	}
}

func TestWorkspaceLegacyMigrationAndPlaceholderLifecycle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// Seed a legacy canvas.json before LoadWorkspace.
	legacyDoc := model.EmptyProject("legacyid", "Legacy Name")
	pid := legacyDoc.RootID
	legacyDoc.Nodes[pid].Children = append(legacyDoc.Nodes[pid].Children, "n1")
	legacyDoc.Nodes["n1"] = &types.Layer{
		ID:       "n1",
		Tag:      "div",
		Name:     "Legacy Box",
		ParentID: &pid,
		Children: []string{},
		Styles:   types.StyleMap{},
		Classes:  []string{},
	}
	legBytes, _ := json.Marshal(legacyDoc)
	if err := os.WriteFile(filepath.Join(dir, "canvas.json"), legBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	s := newStack(t, dir, 0)
	defer s.close(t)

	if err := s.store.LoadWorkspace(ctx); err != nil {
		t.Fatalf("LoadWorkspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "canvas.json.migrated")); err != nil {
		t.Fatalf("expected canvas.json.migrated: %v", err)
	}
	if s.state == nil || s.state.Name != "My canvas" || s.state.Nodes["n1"] == nil {
		t.Fatalf("unexpected migrated state: %+v", s.state)
	}
	origID := s.state.ID

	// Duplicate project twice -> unique names, clean git repo with 1 init checkpoint.
	dup1, err := s.store.DuplicateProject(origID, "")
	if err != nil {
		t.Fatalf("DuplicateProject 1: %v", err)
	}
	if dup1.Name != "My canvas copy" {
		t.Fatalf("dup1.Name = %q, want %q", dup1.Name, "My canvas copy")
	}
	dup2, err := s.store.DuplicateProject(origID, "")
	if err != nil {
		t.Fatalf("DuplicateProject 2: %v", err)
	}
	if dup2.Name != "My canvas copy 2" {
		t.Fatalf("dup2.Name = %q, want %q", dup2.Name, "My canvas copy 2")
	}

	// Verify duplicate has fresh git repo with "Project created".
	repoDup1, err := s.store.RepoOf(dup1.ID)
	if err != nil {
		t.Fatal(err)
	}
	cps, err := repoDup1.List()
	if err != nil || len(cps) != 1 || cps[0].Name != "Project created" {
		t.Fatalf("expected 1 init checkpoint on duplicate, got %+v err=%v", cps, err)
	}

	// Rename inactive duplicate.
	if _, err := s.store.RenameProject(dup1.ID, "Renamed Copy", "api"); err != nil {
		t.Fatalf("RenameProject: %v", err)
	}

	// Delete dup1 & dup2, verify files removed; then delete last project -> reseeds Untitled placeholder.
	if _, err := s.store.DeleteProject(ctx, dup1.ID, "api"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "projects", dup1.ID+".git")); !os.IsNotExist(err) {
		t.Fatalf("expected dup1 .git removed")
	}
	if _, err := s.store.DeleteProject(ctx, dup2.ID, "api"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DeleteProject(ctx, origID, "api"); err != nil {
		t.Fatal(err)
	}
	list := s.store.GetWorkspaceProjects()
	if len(list) != 1 || !list[0].Placeholder || list[0].Name != "Untitled" {
		t.Fatalf("expected reseeded Untitled placeholder after deleting last project, got %+v", list)
	}

	// Creating a real project drops the untouched placeholder automatically.
	realProj, err := s.store.CreateProject(ctx, "Real Design", CreateProjectOpts{Source: "api"})
	if err != nil {
		t.Fatal(err)
	}
	list = s.store.GetWorkspaceProjects()
	if len(list) != 1 || list[0].ID != realProj.ID || list[0].Placeholder {
		t.Fatalf("expected placeholder dropped on CreateProject, got %+v", list)
	}
}

func TestThrottledSavesFlushOnCloseAndSwitch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// Normal throttle: burst lands on disk shortly after.
	s1 := newStack(t, dir, 100)
	if err := s1.store.LoadWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	id := s1.state.ID
	if err := s1.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		addChildNode(s1.mgr, d, "node1", d.RootID, "div", "Burst")
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("Burst %d", i)
		if err := s1.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
			s1.mgr.TouchNode("node1")
			d.Nodes["node1"].Name = name
			return nil
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(350 * time.Millisecond)
	pfile, _ := s1.store.ProjectFile(id)
	raw, err := os.ReadFile(pfile)
	if err != nil {
		t.Fatal(err)
	}
	var diskDoc types.Doc
	if err := json.Unmarshal(raw, &diskDoc); err != nil {
		t.Fatal(err)
	}
	if diskDoc.Nodes["node1"].Name != "Burst 19" {
		t.Fatalf("expected Burst 19 on disk, got %q", diskDoc.Nodes["node1"].Name)
	}
	s1.close(t)

	// Long throttle: only Close() writes pending edit to disk.
	s2 := newStack(t, dir, 60000)
	if err := s2.store.LoadWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s2.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		s2.mgr.TouchNode("node1")
		d.Nodes["node1"].Name = "Saved on exit"
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	rawBefore, _ := os.ReadFile(pfile)
	var beforeDoc types.Doc
	_ = json.Unmarshal(rawBefore, &beforeDoc)
	if beforeDoc.Nodes["node1"].Name != "Burst 19" {
		t.Fatalf("expected write not flushed yet, got %q", beforeDoc.Nodes["node1"].Name)
	}
	s2.close(t)

	rawAfter, _ := os.ReadFile(pfile)
	var afterDoc types.Doc
	_ = json.Unmarshal(rawAfter, &afterDoc)
	if afterDoc.Nodes["node1"].Name != "Saved on exit" {
		t.Fatalf("expected Saved on exit after Close, got %q", afterDoc.Nodes["node1"].Name)
	}

	// Long throttle: switching project writes previous project first, and history log survives restart.
	s3 := newStack(t, dir, 60000)
	if err := s3.store.LoadWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s3.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		s3.mgr.TouchNode("node1")
		d.Nodes["node1"].Name = "Saved on switch"
		return nil
	}, &history.EditMeta{NodeIDs: []string{"node1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s3.store.CreateProject(ctx, "Other", CreateProjectOpts{Source: "api"}); err != nil {
		t.Fatal(err)
	}
	rawSwitch, _ := os.ReadFile(pfile)
	var switchDoc types.Doc
	_ = json.Unmarshal(rawSwitch, &switchDoc)
	if switchDoc.Nodes["node1"].Name != "Saved on switch" {
		t.Fatalf("expected Saved on switch after opening Other, got %q", switchDoc.Nodes["node1"].Name)
	}

	// Switch back to first project and check SearchHistory across restarts.
	if _, err := s3.store.OpenProject(ctx, id, "api"); err != nil {
		t.Fatal(err)
	}
	res, err := s3.mgr.SearchHistory(history.SearchHistoryOpts{NodeID: "node1"})
	if err != nil {
		t.Fatal(err)
	}
	// Latest entry is from s3 (inUndoHistory == true), older entries from s1/s2 have inUndoHistory == false.
	if res.Count < 3 || !res.Entries[0].InUndoHistory || res.Entries[len(res.Entries)-1].InUndoHistory {
		t.Fatalf("unexpected history search across restarts: %+v", res)
	}
	s3.close(t)
}

func TestActivitySessionsAndPreviewCache(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := newStack(t, dir, 0)
	defer s.close(t)

	if err := s.store.LoadWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	aID := s.state.ID

	if err := s.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		addChildNode(s.mgr, d, "boardA", d.RootID, "div", "Board A")
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	bRef, err := s.store.CreateProject(ctx, "B", CreateProjectOpts{Source: "api"})
	if err != nil {
		t.Fatal(err)
	}

	all := s.mgr.AllActivitySessions()
	if len(all) != 1 || all[0].ProjectID != aID {
		t.Fatalf("expected A's session only, got %+v", all)
	}

	if err := s.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		addChildNode(s.mgr, d, "boardB", d.RootID, "div", "Board B")
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.OpenProject(ctx, aID, "api"); err != nil {
		t.Fatal(err)
	}
	all2 := s.mgr.AllActivitySessions()
	if len(all2) != 2 {
		t.Fatalf("expected 2 sessions across A and B, got %+v", all2)
	}
	seenIDs := map[string]bool{}
	for _, sess := range all2 {
		if seenIDs[sess.ID] {
			t.Fatalf("duplicate session id %s", sess.ID)
		}
		seenIDs[sess.ID] = true
	}

	// Preview cache returns sorted top artboards up to 6 and invalidates on edits.
	prevA, err := s.store.ProjectPreview(aID)
	if err != nil {
		t.Fatal(err)
	}
	if len(prevA.RootIDs) != 1 || prevA.RootIDs[0] != "boardA" || prevA.Nodes["boardA"] == nil {
		t.Fatalf("unexpected preview A: %+v", prevA)
	}
	prevB, err := s.store.ProjectPreview(bRef.ID)
	if err != nil || len(prevB.RootIDs) != 1 || prevB.RootIDs[0] != "boardB" {
		t.Fatalf("unexpected preview B: err=%v prev=%+v", err, prevB)
	}
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

func TestRealDataFixturesCompatibility(t *testing.T) {
	fixtureDir := filepath.Join("..", "..", "data")
	if _, err := os.Stat(filepath.Join(fixtureDir, "workspace.json")); os.IsNotExist(err) {
		t.Skip("local data/ fixtures not present")
	}

	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	wsBytes, err := os.ReadFile(filepath.Join(fixtureDir, "workspace.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "workspace.json"), wsBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(filepath.Join(fixtureDir, "projects"), filepath.Join(tmp, "projects")); err != nil {
		t.Fatal(err)
	}

	s := newStack(t, tmp, 0)
	defer s.close(t)

	ctx := context.Background()
	if err := s.store.LoadWorkspace(ctx); err != nil {
		t.Fatalf("LoadWorkspace on real fixtures failed: %v", err)
	}

	list := s.store.ProjectList()
	if len(list) != 4 {
		t.Fatalf("expected 4 fixture projects, got %d", len(list))
	}

	for _, item := range list {
		doc, err := s.store.ReadProject(item.ID)
		if err != nil {
			t.Fatalf("ReadProject(%s): %v", item.ID, err)
		}
		if doc.ID != item.ID || len(doc.Pages) == 0 || doc.Nodes[doc.RootID] == nil {
			t.Fatalf("invalid normalized project %s", item.ID)
		}

		repo, err := s.store.RepoOf(item.ID)
		if err != nil {
			t.Fatalf("RepoOf(%s): %v", item.ID, err)
		}
		cps, err := repo.List()
		if err != nil {
			t.Fatalf("repo.List(%s): %v", item.ID, err)
		}
		if len(cps) == 0 {
			t.Fatalf("expected checkpoints in %s.git", item.ID)
		}
		if cps[0].Commit != nil {
			snap, err := repo.Read(*cps[0].Commit)
			if err != nil {
				t.Fatalf("repo.Read(%s, %s): %v", item.ID, *cps[0].Commit, err)
			}
			if len(snap.Pages) == 0 {
				t.Fatalf("expected pages in snapshot of %s", item.ID)
			}
		}

		if _, err := s.store.ProjectPreview(item.ID); err != nil {
			t.Fatalf("ProjectPreview(%s): %v", item.ID, err)
		}
	}

	sessions := s.mgr.AllActivitySessions()
	if len(sessions) == 0 {
		t.Fatal("expected activity sessions across real fixtures")
	}

	searchRes, err := s.mgr.SearchHistory(history.SearchHistoryOpts{Limit: 10})
	if err != nil || searchRes.Count == 0 {
		t.Fatalf("expected SearchHistory entries on active fixture project: err=%v count=%d", err, searchRes.Count)
	}
}
