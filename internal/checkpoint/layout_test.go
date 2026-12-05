package checkpoint

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func commitFiles(t *testing.T, gitdir, oid string) []string {
	t.Helper()
	repo, err := git.PlainOpen(gitdir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.CommitObject(plumbing.NewHash(oid))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := c.Tree()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	_ = tree.Files().ForEach(func(f *object.File) error { out = append(out, f.Name); return nil })
	slices.Sort(out)
	return out
}

// A checkpoint reads like a project: readable files at the top, design data in .weft/, unsafe paths dropped.
func TestCommitPutsReadableFilesBesideDesignData(t *testing.T) {
	tmp := t.TempDir()
	gitdir := filepath.Join(tmp, "p.git")
	repo := NewRepo(gitdir, filepath.Join(tmp, "p.remote.json"))
	var gotName string
	repo.SetReadableFiles(func(cp types.Checkpoint, snap Snapshot) []File {
		gotName = cp.Name
		return []File{
			{Path: "README.md", Data: []byte("# " + snap.Name)},
			{Path: "home/screen.html", Data: []byte("<p>hi</p>")},
			{Path: "assets/logo.png", Data: []byte{0x89, 'P', 'N', 'G', 0, 1}},
			{Path: "README.md", Data: []byte("duplicate")},
			{Path: ".weft/project.json", Data: []byte("{}")},
			{Path: ".WEFT/x", Data: []byte("x")},
			{Path: "../escape", Data: []byte("x")},
			{Path: "a/../b", Data: []byte("x")},
			{Path: ".git/config", Data: []byte("x")},
			{Path: "weft.json", Data: []byte("x")},
			{Path: "nodes/x.json", Data: []byte("x")},
			{Path: "", Data: []byte("x")},
		}
	})

	doc := model.EmptyProject("p1", "Readable")
	oid, err := repo.Commit(types.Checkpoint{ID: "c1", Name: "First", At: "2026-01-02T03:04:05Z"}, DocToSnapshot(&doc))
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if gotName != "First" {
		t.Fatalf("readable files got checkpoint %q", gotName)
	}
	want := []string{".weft/layers/" + doc.RootID + ".json", ".weft/project.json", "README.md", "assets/logo.png", "home/screen.html"}
	if got := commitFiles(t, gitdir, oid); !slices.Equal(got, want) {
		t.Fatalf("commit files = %v, want %v", got, want)
	}
	snap, err := repo.Read(oid)
	if err != nil || snap.Name != "Readable" || snap.Nodes[doc.RootID] == nil {
		t.Fatalf("Read = %+v, %v", snap, err)
	}
}

// Commits made before format 2 (weft.json and nodes/ at the top) still restore.
func TestReadAcceptsLegacyLayout(t *testing.T) {
	tmp := t.TempDir()
	gitdir := filepath.Join(tmp, "p.git")
	repo := NewRepo(gitdir, filepath.Join(tmp, "p.remote.json"))
	doc := model.EmptyProject("p1", "Old one")
	if _, err := repo.Commit(types.Checkpoint{ID: "c0", Name: "Init"}, DocToSnapshot(&doc)); err != nil {
		t.Fatal(err)
	}

	repo.mu.Lock()
	g, err := repo.openLocked()
	if err != nil {
		t.Fatal(err)
	}
	layerBytes, _ := marshalJSONPretty(doc.Nodes[doc.RootID])
	docBytes, _ := marshalJSONPretty(weftJSONDoc{Format: 1, ID: doc.ID, Name: doc.Name, Pages: doc.Pages, RootID: doc.RootID})
	oids, err := repo.blobsLocked([]string{string(layerBytes), string(docBytes)})
	if err != nil {
		t.Fatal(err)
	}
	nodesTree, err := writeTreeLocked(g, []object.TreeEntry{{Name: doc.RootID + ".json", Mode: filemode.Regular, Hash: plumbing.NewHash(oids[0])}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := writeTreeLocked(g, []object.TreeEntry{
		{Name: "nodes", Mode: filemode.Dir, Hash: nodesTree},
		{Name: "weft.json", Mode: filemode.Regular, Hash: plumbing.NewHash(oids[1])},
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := writeCommitLocked(g, root, nil, commitMessage(types.Checkpoint{ID: "old", Name: "Old"}), parseTimeSecondsFallback(""))
	repo.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	snap, err := repo.Read(legacy.String())
	if err != nil || snap.Name != "Old one" || snap.Nodes[doc.RootID] == nil {
		t.Fatalf("Read legacy = %+v, %v", snap, err)
	}
}
