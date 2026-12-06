package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHoverNeverFunction(t *testing.T) {
	src := `fn fail(m: string): never throws {
    throw Exception(m)
}

fn main(): void {
    try {
        fail("x")
    } catch (e: Exception) {
        let m = e.message
    }
}
`
	path := filepath.Join(t.TempDir(), "n.dx")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)
	s := &Server{documents: map[string]string{uri: src}}
	got := s.hoverAt(uri, src, Position{Line: 6, Character: 9})
	if !strings.Contains(got, "fn fail(m: string): never throws") {
		t.Errorf("hover over a never function's call should show its signature:\n%s", got)
	}
}
