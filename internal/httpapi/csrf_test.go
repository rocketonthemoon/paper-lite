package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestCrossSiteWritesAreRejected(t *testing.T) {
	_, ts := setupTestServer(t)

	do := func(method, path, body string, headers map[string]string) int {
		t.Helper()
		var rd *strings.Reader
		if body != "" {
			rd = strings.NewReader(body)
		} else {
			rd = strings.NewReader("")
		}
		req, _ := http.NewRequest(method, ts.URL+path, rd)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	cases := []struct {
		name    string
		method  string
		path    string
		body    string
		headers map[string]string
		want    int
	}{
		{"null origin write (sandboxed iframe)", "POST", "/api/projects", `{"name":"x"}`,
			map[string]string{"Origin": "null", "Content-Type": "application/json"}, http.StatusForbidden},
		{"null origin delete", "DELETE", "/api/projects/whatever", "",
			map[string]string{"Origin": "null"}, http.StatusForbidden},
		{"text/plain simple POST", "POST", "/api/undo", `{}`,
			map[string]string{"Content-Type": "text/plain;charset=UTF-8"}, http.StatusUnsupportedMediaType},
		{"form-urlencoded simple POST", "POST", "/api/undo", `a=b`,
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		{"multipart outside asset upload", "POST", "/api/projects", "--x--",
			map[string]string{"Content-Type": "multipart/form-data; boundary=x"}, http.StatusUnsupportedMediaType},
		{"cross-site without Origin", "POST", "/api/undo", "",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site but different origin without Origin", "POST", "/api/undo", "",
			map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"same-origin browser JSON write", "POST", "/api/projects", `{"name":"ok"}`,
			map[string]string{"Origin": ts.URL, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"}, http.StatusOK},
		{"CLI write with no Origin or fetch metadata", "POST", "/api/undo", "", nil, http.StatusOK},
		{"null origin GET still allowed", "GET", "/api/state", "",
			map[string]string{"Origin": "null"}, http.StatusOK},
	}
	for _, c := range cases {
		if got := do(c.method, c.path, c.body, c.headers); got != c.want {
			t.Errorf("%s: %s %s -> %d, want %d", c.name, c.method, c.path, got, c.want)
		}
	}
}
