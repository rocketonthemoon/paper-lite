package checkpoint

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func strPtr(s string) *string { return &s }

func TestValidateRemoteURLAndDefaultUsername(t *testing.T) {
	if got := DefaultUsername("https://github.com/org/repo.git"); got != "x-access-token" {
		t.Fatalf("github username = %q", got)
	}
	if got := DefaultUsername("https://gitlab.example.com/org/repo.git"); got != "oauth2" {
		t.Fatalf("gitlab username = %q", got)
	}
	if got := DefaultUsername("https://bitbucket.org/org/repo.git"); got != "x-token-auth" {
		t.Fatalf("bitbucket username = %q", got)
	}
	if got := DefaultUsername("http://127.0.0.1:8080/repo.git"); got != "git" {
		t.Fatalf("generic username = %q", got)
	}

	if _, err := ValidateRemoteURL("ftp://example.com/x.git"); err == nil {
		t.Fatal("expected ftp error")
	}
	if _, err := ValidateRemoteURL("http://example.com/x.git"); err == nil {
		t.Fatal("expected http non-local error")
	}
	if _, err := ValidateRemoteURL("https://me:secret@github.com/x.git"); err == nil {
		t.Fatal("expected embedded credentials error")
	}
	if got, err := ValidateRemoteURL("http://127.0.0.1:9999/design.git"); err != nil || got != "http://127.0.0.1:9999/design.git" {
		t.Fatalf("localhost http url unexpected: %q, %v", got, err)
	}
}

func TestCommitListReadAndGitFsck(t *testing.T) {
	tmp := t.TempDir()
	gitdir := filepath.Join(tmp, "proj.git")
	remoteFile := filepath.Join(tmp, "proj.remote.json")
	repo := NewRepo(gitdir, remoteFile)

	doc := model.EmptyProject("p1", "Test Proj")
	pageID := doc.RootID
	boardID := "b001"
	doc.Nodes[boardID] = &types.Layer{
		ID:       boardID,
		Name:     "Board & Main",
		Tag:      "div",
		ParentID: &pageID,
		Children: []string{},
		Styles:   types.StyleMap{"width": "400px"},
		Attrs:    types.StyleMap{},
	}
	doc.Nodes[pageID].Children = append(doc.Nodes[pageID].Children, boardID)
	for i := 0; i < 30; i++ {
		rid := "row" + strconv.Itoa(i)
		doc.Nodes[rid] = &types.Layer{
			ID:       rid,
			Name:     "Row " + strconv.Itoa(i),
			Tag:      "p",
			ParentID: &boardID,
			Children: []string{},
			Text:     "Row " + strconv.Itoa(i),
			Styles:   types.StyleMap{},
			Attrs:    types.StyleMap{},
		}
		doc.Nodes[boardID].Children = append(doc.Nodes[boardID].Children, rid)
	}
	doc.RootCss = types.RootCss{
		Vars:  map[string]string{"--brand": "#2f5bd3"},
		Rules: []types.RootCssRule{{Selector: ".muted", Styles: map[string]string{"color": "#777"}}},
	}

	cp1 := types.Checkpoint{
		ID:         "cp01",
		Name:       "Thirty rows",
		Auto:       false,
		Kind:       "manual",
		At:         "2026-02-01T10:00:00.000Z",
		HistoryID:  strPtr("h1"),
		LayerCount: 31,
	}
	oid1, err := repo.Commit(cp1, DocToSnapshot(&doc))
	if err != nil {
		t.Fatalf("commit 1: %v", err)
	}
	if matched, _ := regexp.MatchString(`^[0-9a-f]{40}$`, oid1); !matched {
		t.Fatalf("invalid oid1 %q", oid1)
	}

	doc.Nodes[boardID].Name = "Renamed board"
	cp2 := types.Checkpoint{
		ID:         "cp02",
		Name:       "Renamed",
		Auto:       true,
		Kind:       "auto",
		At:         "2026-02-01T10:05:00.000Z",
		LayerCount: 31,
	}
	oid2, err := repo.Commit(cp2, DocToSnapshot(&doc))
	if err != nil {
		t.Fatalf("commit 2: %v", err)
	}

	list, err := repo.List()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 || list[0].ID != "cp01" || list[1].ID != "cp02" {
		t.Fatalf("unexpected list: %+v", list)
	}
	if list[0].HistoryID == nil || *list[0].HistoryID != "h1" {
		t.Fatalf("expected historyId h1, got %+v", list[0].HistoryID)
	}
	if list[1].HistoryID != nil || !list[1].Auto {
		t.Fatalf("unexpected cp2 flags: %+v", list[1])
	}

	snap1, err := repo.Read(oid1)
	if err != nil {
		t.Fatalf("read 1: %v", err)
	}
	if snap1.Nodes[boardID].Name != "Board & Main" || len(snap1.Nodes) != 32 {
		t.Fatalf("restored board mismatch: %+v (len=%d)", snap1.Nodes[boardID], len(snap1.Nodes))
	}
	if snap1.RootCss.Vars["--brand"] != "#2f5bd3" || len(snap1.RootCss.Rules) != 1 {
		t.Fatalf("restored rootCss mismatch: %+v", snap1.RootCss)
	}

	if _, err := exec.LookPath("git"); err == nil {
		if out, err := exec.Command("git", "--git-dir", gitdir, "fsck", "--strict").CombinedOutput(); err != nil {
			t.Fatalf("git fsck --strict failed: %v\n%s", err, string(out))
		}
		cntOut, err := exec.Command("git", "--git-dir", gitdir, "rev-list", "--count", "main").CombinedOutput()
		if err != nil || strings.TrimSpace(string(cntOut)) != "2" {
			t.Fatalf("rev-list count = %q, %v", string(cntOut), err)
		}
		diffOut, err := exec.Command("git", "--git-dir", gitdir, "diff", "--name-only", oid1, oid2).CombinedOutput()
		if err != nil {
			t.Fatalf("git diff failed: %v", err)
		}
		if got := strings.TrimSpace(string(diffOut)); got != ".weft/layers/"+boardID+".json" {
			t.Fatalf("expected only board json changed, got %q", got)
		}
	}
}

func startGitHTTPHost(t *testing.T, hostRoot, token string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Basic ")
		decoded, err := base64.StdEncoding.DecodeString(auth)
		user := ""
		pass := ""
		if err == nil {
			if idx := strings.IndexByte(string(decoded), ':'); idx >= 0 {
				user = string(decoded[:idx])
				pass = string(decoded[idx+1:])
			}
		}
		if pass != token {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(401)
			_, _ = w.Write([]byte("bad credentials"))
			return
		}

		cmd := exec.Command("git", "http-backend")
		env := append(os.Environ(),
			"GIT_PROJECT_ROOT="+hostRoot,
			"GIT_HTTP_EXPORT_ALL=1",
			"REMOTE_USER="+user,
			"REMOTE_ADDR=127.0.0.1",
			"PATH_INFO="+r.URL.Path,
			"QUERY_STRING="+r.URL.RawQuery,
			"REQUEST_METHOD="+r.Method,
			"CONTENT_TYPE="+r.Header.Get("Content-Type"),
		)
		if ce := r.Header.Get("Content-Encoding"); ce != "" {
			env = append(env, "HTTP_CONTENT_ENCODING="+ce)
		}
		cmd.Env = env
		cmd.Stdin = r.Body
		out, err := cmd.Output()
		if err != nil {
			w.WriteHeader(500)
			return
		}
		sep := strings.Index(string(out), "\r\n\r\n")
		if sep == -1 {
			w.WriteHeader(500)
			return
		}
		head := string(out[:sep])
		body := out[sep+4:]
		status := 200
		for _, line := range strings.Split(head, "\r\n") {
			if colon := strings.IndexByte(line, ':'); colon >= 0 {
				k := strings.TrimSpace(line[:colon])
				v := strings.TrimSpace(line[colon+1:])
				if strings.EqualFold(k, "Status") {
					if sp := strings.IndexByte(v, ' '); sp >= 0 {
						v = v[:sp]
					}
					if code, err := strconv.Atoi(v); err == nil {
						status = code
					}
				} else {
					w.Header().Set(k, v)
				}
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
}

func TestRemotePushPullMergeAndAuth(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not installed")
	}

	tmp := t.TempDir()
	hostRoot := filepath.Join(tmp, "host")
	if err := os.MkdirAll(hostRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	hostGitDir := filepath.Join(hostRoot, "design.git")
	if out, err := exec.Command("git", "init", "--bare", "-q", "-b", "main", hostGitDir).CombinedOutput(); err != nil {
		t.Fatalf("git init remote: %v\n%s", err, string(out))
	}
	if out, err := exec.Command("git", "--git-dir", hostGitDir, "config", "http.receivepack", "true").CombinedOutput(); err != nil {
		t.Fatalf("git config remote: %v\n%s", err, string(out))
	}

	const token = "test-token-123"
	srv := startGitHTTPHost(t, hostRoot, token)
	defer srv.Close()
	remoteURL := srv.URL + "/design.git"

	repoA := NewRepo(filepath.Join(tmp, "a.git"), filepath.Join(tmp, "a.remote.json"))
	repoB := NewRepo(filepath.Join(tmp, "b.git"), filepath.Join(tmp, "b.remote.json"))
	ctx := context.Background()

	// Empty repo pull on empty remote
	if _, err := repoA.SetRemote(SetRemoteParams{URL: strPtr(remoteURL), Token: strPtr("wrong")}); err != nil {
		t.Fatal(err)
	}
	docA := model.EmptyProject("a", "A")
	if _, err := repoA.Commit(types.Checkpoint{ID: "initA", Name: "Project created", Auto: true, Kind: "init", At: "2026-02-01T00:00:00.000Z"}, DocToSnapshot(&docA)); err != nil {
		t.Fatal(err)
	}
	if _, err := repoA.Push(ctx); err == nil || !strings.Contains(err.Error(), "refused the token") {
		t.Fatalf("expected 401 token refusal, got %v", err)
	}
	if pub, err := repoA.PublicRemote(); err != nil || pub.LastError == nil || !strings.Contains(*pub.LastError, "refused the token") {
		t.Fatalf("expected lastError recorded, got %+v, %v", pub, err)
	}

	pubA, err := repoA.SetRemote(SetRemoteParams{URL: strPtr(remoteURL), Token: strPtr(token)})
	if err != nil {
		t.Fatal(err)
	}
	if !pubA.Connected || !pubA.HasToken || pubA.Username != "git" {
		t.Fatalf("unexpected public remote: %+v", pubA)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(tmp, "a.remote.json"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 permissions on remote file, got %o", fi.Mode().Perm())
		}
	}

	// Preserve token when omitted for same URL
	autoFalse := false
	pubA2, err := repoA.SetRemote(SetRemoteParams{URL: strPtr(remoteURL), AutoPush: &autoFalse})
	if err != nil || !pubA2.HasToken {
		t.Fatalf("expected token preserved, got %+v, %v", pubA2, err)
	}

	// Empty remote pull before push
	if emptyPull, err := repoB.SetRemote(SetRemoteParams{URL: strPtr(remoteURL), Token: strPtr(token)}); err != nil || !emptyPull.Connected {
		t.Fatalf("repoB setRemote: %v", err)
	}
	emptyRes, err := repoB.Pull(ctx)
	if err != nil || emptyRes.Pulled || emptyRes.Mode != "empty-remote" {
		t.Fatalf("expected empty-remote pull, got %+v, %v", emptyRes, err)
	}

	// Push A
	pID := docA.RootID
	docA.Nodes["shared"] = &types.Layer{ID: "shared", Name: "Hello", Tag: "p", ParentID: &pID, Children: []string{}, Text: "Hello from A", Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
	docA.Nodes[pID].Children = append(docA.Nodes[pID].Children, "shared")
	if _, err := repoA.Commit(types.Checkpoint{ID: "cpA1", Name: "From A", Kind: "manual", At: "2026-02-01T00:01:00.000Z", LayerCount: 1}, DocToSnapshot(&docA)); err != nil {
		t.Fatal(err)
	}
	pushRes, err := repoA.Push(ctx)
	if err != nil || !pushRes.Pushed {
		t.Fatalf("push A failed: %+v, %v", pushRes, err)
	}

	// B already has its own commit; pull should merge and make A's checkpoints readable + listed
	docB := model.EmptyProject("b", "B")
	if _, err := repoB.Commit(types.Checkpoint{ID: "initB", Name: "B init", Auto: true, Kind: "init", At: "2026-02-01T00:00:30.000Z"}, DocToSnapshot(&docB)); err != nil {
		t.Fatal(err)
	}
	pullB, err := repoB.Pull(ctx)
	if err != nil || !pullB.Pulled || pullB.Mode != "merged" {
		t.Fatalf("expected merged pull on B, got %+v, %v", pullB, err)
	}
	listB, err := repoB.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var cpACommit string
	for _, c := range listB {
		names = append(names, c.Name)
		if c.ID == "cpA1" && c.Commit != nil {
			cpACommit = *c.Commit
		}
	}
	if !slices.Contains(names, "From A") || !slices.Contains(names, "Project created") || cpACommit == "" {
		t.Fatalf("expected A checkpoints in B list: %+v", listB)
	}
	// Read packed object fetched via go-git (tests packfile fallback!)
	restoredOnB, err := repoB.Read(cpACommit)
	if err != nil || restoredOnB.Nodes["shared"] == nil || restoredOnB.Nodes["shared"].Text != "Hello from A" {
		t.Fatalf("read pulled commit on B failed: %+v, %v", restoredOnB, err)
	}

	// B pushes, then A commits offline and gets 409 conflict on Push until Pull
	if _, err := repoB.Commit(types.Checkpoint{ID: "cpB1", Name: "From B", Kind: "manual", At: "2026-02-01T00:02:00.000Z"}, DocToSnapshot(&docB)); err != nil {
		t.Fatal(err)
	}
	if _, err := repoB.Push(ctx); err != nil {
		t.Fatalf("push B failed: %v", err)
	}
	if _, err := repoA.Commit(types.Checkpoint{ID: "cpA2", Name: "A again", Kind: "manual", At: "2026-02-01T00:03:00.000Z"}, DocToSnapshot(&docA)); err != nil {
		t.Fatal(err)
	}
	if _, err := repoA.Push(ctx); err == nil {
		t.Fatal("expected push rejected conflict")
	} else if ge, ok := err.(*GitError); !ok || ge.Status != 409 {
		t.Fatalf("expected 409 GitError, got %T %v", err, err)
	}
	pullA, err := repoA.Pull(ctx)
	if err != nil || pullA.Mode != "merged" {
		t.Fatalf("pull A merge failed: %+v, %v", pullA, err)
	}
	if _, err := repoA.Push(ctx); err != nil {
		t.Fatalf("push A after merge failed: %v", err)
	}
	if out, err := exec.Command("git", "--git-dir", hostGitDir, "fsck", "--strict").CombinedOutput(); err != nil {
		t.Fatalf("remote fsck failed: %v\n%s", err, string(out))
	}
}
