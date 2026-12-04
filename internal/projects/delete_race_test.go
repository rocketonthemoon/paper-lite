package projects

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/rocketonthemoon/weft/internal/checkpoint"
	"github.com/rocketonthemoon/weft/internal/types"
)

// A checkpoint that arrives after its project was deleted, through a *Repo taken before the delete or a fresh
// RepoOf, must not recreate projects/<id>.git.
func TestDeletedProjectRepoIsNotRecreated(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := newStack(t, dir, 0)
	defer s.close(t)
	if err := s.store.LoadWorkspace(ctx); err != nil {
		t.Fatal(err)
	}
	doomed, err := s.store.DuplicateProject(s.state.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	held, err := s.store.RepoOf(doomed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DeleteProject(ctx, doomed.ID, "api"); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(dir, "projects", doomed.ID+".git")

	_, err = held.Commit(types.Checkpoint{Name: "late"}, checkpoint.Snapshot{ID: doomed.ID, Name: "x", Nodes: map[string]*types.Layer{}})
	if !errors.Is(err, checkpoint.ErrClosed) {
		t.Fatalf("commit on a deleted project's repo: err = %v, want ErrClosed", err)
	}
	if _, err := s.store.RepoOf(doomed.ID); !errors.Is(err, checkpoint.ErrClosed) {
		t.Fatalf("RepoOf(deleted) err = %v, want ErrClosed", err)
	}
	if _, err := os.Stat(gitDir); !os.IsNotExist(err) {
		t.Fatalf("%s was recreated (stat err %v)", gitDir, err)
	}
}
