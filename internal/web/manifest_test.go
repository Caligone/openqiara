package web

import (
	"encoding/json"
	"io/fs"
	"testing"

	"github.com/caligone/openqiara/web"
)

// TestManifest: the PWA manifest parses and its icons are embedded.
func TestManifest(t *testing.T) {
	data, err := fs.ReadFile(web.StaticFiles, "static/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name  string `json:"name"`
		Icons []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m.Name == "" || len(m.Icons) == 0 {
		t.Fatalf("manifest incomplet : %+v", m)
	}
	for _, ic := range m.Icons {
		if _, err := fs.Stat(web.StaticFiles, "static"+ic.Src); err != nil {
			t.Errorf("icône %s : %v", ic.Src, err)
		}
	}
}
