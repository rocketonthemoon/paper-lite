package export

import (
	"strings"
	"testing"
)

func TestRepoReadmeEscapesNamesAndListsScreens(t *testing.T) {
	md := repoReadme("Shop | <b>App</b>", []manifestPage{
		{name: "Home", dir: "home", items: []manifestItem{{name: "Main [v2]", fileBase: "home/main-v2", width: "390px", height: "844px"}}},
		{name: "Empty", dir: "empty"},
	}, false)
	for _, want := range []string{
		"# Shop \\| &lt;b&gt;App&lt;/b&gt;\n",
		"| Main \\[v2\\] | 390px × 844px | [home/main-v2.html](home/main-v2.html) |",
		"### Empty\n\nNo artboards on this page.",
		"**`.weft/`**",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("README missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Latest checkpoint") || strings.Contains(md, "UTC") {
		t.Fatal("README names a checkpoint or time, so it would change on every commit")
	}
	if strings.Contains(md, "icons.svg") {
		t.Fatal("README mentions icons.svg without icons")
	}
}
