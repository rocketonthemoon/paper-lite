package types

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRemoteStatusJSON(t *testing.T) {
	disconnected := RemoteStatus{Connected: false}
	b, err := json.Marshal(disconnected)
	if err != nil {
		t.Fatalf("marshal disconnected: %v", err)
	}
	if string(b) != `{"connected":false}` {
		t.Fatalf("unexpected disconnected JSON: %s", string(b))
	}

	ts := "2026-01-01T00:00:00.000Z"
	connected := RemoteStatus{
		Connected:  true,
		URL:        "https://github.com/org/repo.git",
		HasToken:   false,
		AutoPush:   false,
		LastPushAt: &ts,
		LastPullAt: nil,
		LastError:  nil,
	}
	b2, err := json.Marshal(connected)
	if err != nil {
		t.Fatalf("marshal connected: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b2, &m); err != nil {
		t.Fatalf("unmarshal connected: %v", err)
	}
	for _, key := range []string{"connected", "url", "hasToken", "autoPush", "lastPushAt", "lastPullAt", "lastError"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing key %q in connected RemoteStatus JSON: %s", key, string(b2))
		}
	}
	if _, hasUser := m["username"]; hasUser {
		t.Fatalf("expected empty username to be omitted")
	}
}

func TestDocRoundTrip(t *testing.T) {
	pageID := "p1"
	doc := Doc{
		Version: 1,
		ID:      "abcd1234",
		Name:    "Demo",
		Pages:   []string{pageID},
		RootID:  pageID,
		Nodes: map[string]*Layer{
			pageID: {
				ID:       pageID,
				Name:     "Page 1",
				Tag:      "div",
				ParentID: nil,
				Children: []string{},
				Text:     "",
				Styles:   StyleMap{},
				Attrs:    StyleMap{},
			},
		},
		RootCss: RootCss{
			Vars:  map[string]string{"--bg": "#fff"},
			Rules: []RootCssRule{{Selector: ".card", Styles: map[string]string{"padding": "16px"}}},
		},
		Icons:      map[string]Icon{},
		Components: map[string]Component{},
		Comments:   []Comment{},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal doc: %v", err)
	}
	var decoded Doc
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal doc: %v", err)
	}
	if !reflect.DeepEqual(decoded, doc) {
		t.Fatalf("doc round-trip mismatch:\ngot:  %+v\nwant: %+v", decoded, doc)
	}
}
