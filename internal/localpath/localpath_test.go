package localpath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/rocketonthemoon/weft/internal/model"
)

func status(err error) int {
	var he *model.HttpError
	if errors.As(err, &he) {
		return he.Status
	}
	return 0
}

func TestCheck(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	t.Setenv(RootsEnv, root)

	write := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := write(filepath.Join(root, "images", "logo.png"))
	hiddenDir := write(filepath.Join(root, ".ssh", "id_ed25519"))
	hiddenFile := write(filepath.Join(root, ".env"))
	secret := write(filepath.Join(outside, "credentials"))
	link := filepath.Join(root, "innocent.png")
	if err := os.Symlink(secret, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}

	if got, err := Check(ok); err != nil {
		t.Fatalf("allowed file refused: %v", err)
	} else if want, _ := filepath.EvalSymlinks(ok); got != want {
		t.Fatalf("Check returned %q, want %q", got, want)
	}
	for _, p := range []string{hiddenDir, hiddenFile, secret, link, filepath.Join(root, "images", "..", "..", filepath.Base(outside), "credentials")} {
		if _, err := Check(p); status(err) != 403 {
			t.Errorf("Check(%s) = %v, want a 403", p, err)
		}
	}
	// A missing file passes through, so the caller reports "not found" rather than "forbidden".
	if got, err := Check(filepath.Join(root, "nope.png")); err != nil || got != filepath.Join(root, "nope.png") {
		t.Errorf("missing file: %q, %v", got, err)
	}
}
