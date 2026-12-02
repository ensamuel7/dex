package lsp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModuleCompletionOffersGenericsAndAliases(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "route.dx")
	src := `type Handler = fn(string): string

struct Guarded<C> {
    value: C
}

fn guard<C>(c: C): Guarded<C> {
    return Guarded<C> { value: c }
}

private fn hidden<T>(x: T): T {
    return x
}

fn plain(): int {
    return 1
}
`
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	got := map[string]bool{}
	for _, item := range moduleMemberCompletions(file, nil) {
		got[item.Label] = true
	}
	for _, want := range []string{"Handler", "Guarded", "guard", "plain"} {
		if !got[want] {
			t.Errorf("completion after route. is missing %s; got %v", want, got)
		}
	}
	if got["hidden"] {
		t.Errorf("a private generic was offered")
	}
}
