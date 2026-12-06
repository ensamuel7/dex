package lsp

import (
	"bytes"
	"io"
	"log"
	"path/filepath"
	"testing"
)

var folderProject = map[string]string{
	"main.dx": `import "steps/*" as "steps"

fn main(): void {
    foreach (steps as m) {
        let n: string = m.name
        m.up()
    }
}
`,
	"steps/2026_01_02_b.dx": "fn up(): void {}\nfn extra(): int { return 1 }\n",
	"steps/2026_01_01_a.dx": "fn up(): void {}\n",
}

func TestFolderImportHasNoFalseDiagnostics(t *testing.T) {
	dir := writeProject(t, folderProject)
	path := filepath.Join(dir, "main.dx")
	uri := pathToURI(path)
	src := folderProject["main.dx"]
	s := &Server{
		documents:    map[string]string{uri: src},
		writer:       &bytes.Buffer{},
		logger:       log.New(io.Discard, "", 0),
		importedURIs: map[string][]string{},
	}
	s.diagnose(uri, src)
	for file, diags := range s.lastDiags {
		for _, d := range diags {
			if d.Severity == 1 {
				t.Errorf("%s: unexpected error %v", file, d)
			}
		}
	}
	// Hovering the field call must not crash, whatever it shows.
	_ = s.hoverAt(uri, src, Position{Line: 5, Character: 11})
	_ = s.hoverAt(uri, src, Position{Line: 3, Character: 15})
}

func TestDefinitionOnFolderImportOpensFirstFile(t *testing.T) {
	dir := writeProject(t, folderProject)
	file, _ := defineAt(t, dir, "main.dx", 0, 10)
	want := filepath.Join(dir, "steps", "2026_01_01_a.dx")
	if got, _ := filepath.EvalSymlinks(file); got != want {
		if w, _ := filepath.EvalSymlinks(want); got != w {
			t.Fatalf("definition = %q, want %q", file, want)
		}
	}
}
