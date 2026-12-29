package web

import (
    "io/fs"
    "strings"
    "testing"
)

func TestEmbeddedAssets(t *testing.T) {
    for _, name := range []string{"index.html", "styles.css", "app.js"} {
        data, err := fs.ReadFile(Assets, name)
        if err != nil {
            t.Fatalf("missing embedded asset %q: %v", name, err)
        }
        if len(data) == 0 {
            t.Fatalf("embedded asset %q is empty", name)
        }
    }
    html, _ := fs.ReadFile(Assets, "index.html")
    if !strings.Contains(string(html), "barta-relay") {
        t.Fatal("expected index.html to contain barta-relay")
    }
}