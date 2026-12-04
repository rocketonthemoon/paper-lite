package rootcss

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/rocketonthemoon/weft/internal/types"
)

type goldenFile struct {
	Valid  []goldenValidCase `json:"valid"`
	Errors []goldenErrorCase `json:"errors"`
}

type goldenValidCase struct {
	Name        string        `json:"name"`
	CSS         string        `json:"css"`
	Parsed      types.RootCss `json:"parsed"`
	ToText      string        `json:"toText"`
	FlatCSS     string        `json:"flatCss"`
	CanvasParts struct {
		Head string `json:"head"`
		Tail string `json:"tail"`
	} `json:"canvasParts"`
	CanvasCSS      string   `json:"canvasCss"`
	DefinedClasses []string `json:"definedClasses"`
}

type goldenErrorCase struct {
	Name    string `json:"name"`
	CSS     string `json:"css"`
	Message string `json:"message"`
	Status  int    `json:"status"`
}

func TestGoldenParityWithSharedRootCSS(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "golden.json"))
	if err != nil {
		t.Fatalf("read golden.json: %v", err)
	}
	var golden goldenFile
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("unmarshal golden.json: %v", err)
	}

	for _, tc := range golden.Valid {
		t.Run("valid/"+tc.Name, func(t *testing.T) {
			got, err := Parse(tc.CSS)
			if err != nil {
				t.Fatalf("Parse failed: %v", err)
			}
			if !reflect.DeepEqual(got, tc.Parsed) {
				t.Fatalf("Parse mismatch:\ngot:  %+v\nwant: %+v", got, tc.Parsed)
			}
			if gotText := ToText(&got); gotText != tc.ToText {
				t.Fatalf("ToText mismatch:\ngot:\n%s\nwant:\n%s", gotText, tc.ToText)
			}
			// Round-trip ToText -> Parse.
			reparsed, err := Parse(ToText(&got))
			if err != nil {
				t.Fatalf("re-parse ToText failed: %v", err)
			}
			if !reflect.DeepEqual(reparsed, got) {
				// Note: SortWidthMedia may reorder base rules relative to @media, so compare via SortWidthMedia.
				expectedSorted := types.RootCss{Vars: got.Vars, VarOrder: got.VarOrder, Rules: SortWidthMedia(got.Rules)}
				if !reflect.DeepEqual(reparsed, expectedSorted) {
					t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", reparsed, expectedSorted)
				}
			}
			if gotFlat := FlatCSS(got.Rules, FlatCSSOptions{}); gotFlat != tc.FlatCSS {
				t.Fatalf("FlatCSS mismatch:\ngot:\n%s\nwant:\n%s", gotFlat, tc.FlatCSS)
			}
			head, tail := CanvasCSSParts(&got, "#world")
			if head != tc.CanvasParts.Head {
				t.Fatalf("CanvasCSSParts.Head mismatch:\ngot:\n%s\nwant:\n%s", head, tc.CanvasParts.Head)
			}
			if tail != tc.CanvasParts.Tail {
				t.Fatalf("CanvasCSSParts.Tail mismatch:\ngot:\n%s\nwant:\n%s", tail, tc.CanvasParts.Tail)
			}
			gotCanvas := CanvasCSS(&got, []LayerStyleEntry{{ID: "n1", Styles: map[string]string{"color": "red"}}}, "#world")
			if gotCanvas != tc.CanvasCSS {
				t.Fatalf("CanvasCSS mismatch:\ngot:\n%s\nwant:\n%s", gotCanvas, tc.CanvasCSS)
			}
			gotClasses := DefinedClasses(&got)
			if !reflect.DeepEqual(gotClasses, tc.DefinedClasses) {
				t.Fatalf("DefinedClasses mismatch: got %v want %v", gotClasses, tc.DefinedClasses)
			}
		})
	}

	for _, tc := range golden.Errors {
		t.Run("error/"+tc.Name, func(t *testing.T) {
			_, err := Parse(tc.CSS)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("expected *ValidationError, got %T", err)
			}
			if verr.Status != tc.Status {
				t.Fatalf("status mismatch: got %d want %d", verr.Status, tc.Status)
			}
			if verr.Message != tc.Message {
				t.Fatalf("message mismatch:\ngot:  %q\nwant: %q", verr.Message, tc.Message)
			}
		})
	}
}

func TestCamelAndKebab(t *testing.T) {
	cases := []struct {
		css   string
		camel string
	}{
		{"background-color", "backgroundColor"},
		{"-webkit-line-clamp", "WebkitLineClamp"},
		{"-moz-osx-font-smoothing", "MozOsxFontSmoothing"},
		{"-ms-overflow-style", "msOverflowStyle"},
		{"--custom-var", "--custom-var"},
	}
	for _, c := range cases {
		if got := Camel(c.css); got != c.camel {
			t.Errorf("Camel(%q) = %q, want %q", c.css, got, c.camel)
		}
		if got := Kebab(c.camel); got != c.css {
			t.Errorf("Kebab(%q) = %q, want %q", c.camel, got, c.css)
		}
	}
}

func TestMaxAndMinWidthOf(t *testing.T) {
	if v, ok := MaxWidthOf("(max-width: 640px)"); !ok || v != 640 {
		t.Fatalf("MaxWidthOf failed: %v %v", v, ok)
	}
	if v, ok := MinWidthOf("(min-width: 768)"); !ok || v != 768 {
		t.Fatalf("MinWidthOf failed: %v %v", v, ok)
	}
	if _, ok := MaxWidthOf("(max-width: 640px) and (orientation: landscape)"); ok {
		t.Fatalf("expected false for multi-feature query")
	}
	if _, ok := MaxWidthOf("(prefers-color-scheme: dark)"); ok {
		t.Fatalf("expected false for non-width query")
	}
}
