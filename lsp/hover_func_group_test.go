package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A grouped function type is shown as written, so the hover does not read as
// a function returning an array.
func TestHoverGroupedFunctionType(t *testing.T) {
	src := `fn run(work: (fn(): int)[], hook: (fn(int): string)?): int {
    return 0
}

fn main(): void {
    let ws: (fn(): int)[] = []
    let n = run(ws, null)
}
`
	path := filepath.Join(t.TempDir(), "g.dx")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)
	s := &Server{documents: map[string]string{uri: src}}

	got := s.hoverAt(uri, src, Position{Line: 6, Character: 13})
	if !strings.Contains(got, "fn run(work: (fn(): int)[], hook: (fn(int): string)?): int") {
		t.Errorf("hover over run should show grouped parameter types:\n%s", got)
	}
	got = s.hoverAt(uri, src, Position{Line: 6, Character: 17})
	if !strings.Contains(got, "(fn(): int)[]") {
		t.Errorf("hover over ws should show (fn(): int)[]:\n%s", got)
	}
}

// An expression lambda's return type is inferred, and the hover shows it.
func TestHoverArrowLambdaType(t *testing.T) {
	src := `fn main(): void {
    let twice = fn(x: int) => x * 2
    let n = twice(3)
}
`
	path := filepath.Join(t.TempDir(), "a.dx")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)
	s := &Server{documents: map[string]string{uri: src}}
	got := s.hoverAt(uri, src, Position{Line: 2, Character: 13})
	if !strings.Contains(got, "fn(int): int") {
		t.Errorf("hover over twice should show fn(int): int:\n%s", got)
	}
}
