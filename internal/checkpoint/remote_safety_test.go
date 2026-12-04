package checkpoint

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func stubDNS(t *testing.T, answers map[string]string) {
	t.Helper()
	prev := lookupHost
	lookupHost = func(host string) ([]netip.Addr, error) {
		if ip, ok := answers[host]; ok {
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		}
		return nil, &netError{}
	}
	t.Cleanup(func() { lookupHost = prev })
}

type netError struct{}

func (*netError) Error() string { return "no such host" }

func TestRemoteURLRefusesInternalAddresses(t *testing.T) {
	stubDNS(t, map[string]string{
		"git.example.com":      "140.82.112.3",
		"metadata.example.com": "169.254.169.254",
		"intranet.example.com": "10.1.2.3",
	})
	t.Setenv(AllowPrivateRemotesEnv, "")

	refused := []string{
		"https://169.254.169.254/latest/meta-data.git", // cloud metadata
		"https://[fe80::1]/x.git",                      // link-local v6
		"https://10.0.0.5/team/design.git",             // RFC 1918
		"https://192.168.1.20/design.git",
		"https://100.64.0.1/design.git", // CGNAT
		"https://[fd00::1]/design.git",  // unique local
		"https://metadata.example.com/x.git",
		"https://intranet.example.com/x.git",
	}
	for _, u := range refused {
		if _, err := ValidateRemoteURL(u); err == nil {
			t.Errorf("ValidateRemoteURL(%q) accepted an internal address", u)
		}
	}
	allowed := []string{
		"https://git.example.com/me/design.git",
		"https://unresolvable.example.com/x.git", // fails later, at push time
		"http://127.0.0.1:8080/local.git",
		"https://localhost/x.git",
	}
	for _, u := range allowed {
		if _, err := ValidateRemoteURL(u); err != nil {
			t.Errorf("ValidateRemoteURL(%q): %v", u, err)
		}
	}

	t.Setenv(AllowPrivateRemotesEnv, "1")
	if _, err := ValidateRemoteURL("https://intranet.example.com/x.git"); err != nil {
		t.Errorf("private remote refused with %s=1: %v", AllowPrivateRemotesEnv, err)
	}
	if _, err := ValidateRemoteURL("https://169.254.169.254/x.git"); err == nil {
		t.Errorf("link-local remote accepted with %s=1", AllowPrivateRemotesEnv)
	}
}

// A remote that accepts the connection and never answers must not hold the repo lock (and so every later
// checkpoint commit) forever.
func TestPushToHangingRemoteTimesOutAndReleasesLock(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(block)

	prev := RemoteTimeout
	RemoteTimeout = 300 * time.Millisecond
	defer func() { RemoteTimeout = prev }()

	tmp := t.TempDir()
	repo := NewRepo(filepath.Join(tmp, "p.git"), filepath.Join(tmp, "p.remote.json"))
	doc := model.EmptyProject("p", "P")
	if _, err := repo.Commit(types.Checkpoint{ID: "init", Name: "Project created", Auto: true, Kind: "init", At: "2026-02-01T00:00:00.000Z"}, DocToSnapshot(&doc)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SetRemote(SetRemoteParams{URL: strPtr(srv.URL + "/x.git"), Token: strPtr("t")}); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { _, err := repo.Push(context.Background()); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("push to a hanging remote reported success")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("push to a hanging remote never returned")
	}

	commitDone := make(chan error, 1)
	go func() {
		_, err := repo.Commit(types.Checkpoint{ID: "cp2", Name: "After", Kind: "manual", At: "2026-02-01T00:01:00.000Z"}, DocToSnapshot(&doc))
		commitDone <- err
	}()
	select {
	case err := <-commitDone:
		if err != nil {
			t.Fatalf("commit after timed-out push: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("checkpoint commit still blocked after the push timed out")
	}
}
