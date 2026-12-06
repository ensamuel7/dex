package lsp

import (
	"path/filepath"
	"strings"
	"testing"
)

var forwardProject = map[string]string{
	"main.dx": `import "models/user" as "User"

fn main(): void {
    let n: int = User.where("a").count()
}
`,
	"models/user.dx": `import "builder"

struct User {
    id: int
}

fn query(): builder.Query<User> {
    return builder.of("users", [User { id: 1 }])
}

forward query()
`,
	"models/builder.dx": `struct Query<T> {
    table: string
    rows: T[]

    fn where(column: string): Query<T> {
        return Query<T> { table: table, rows: rows }
    }

    fn count(): int {
        return rows.len()
    }
}

fn of<T>(table: string, rows: T[]): Query<T> {
    return Query<T> { table: table, rows: rows }
}
`,
}

func TestDefinitionFollowsForwardedCall(t *testing.T) {
	dir := writeProject(t, forwardProject)
	// Cursor on `where` in `User.where("a")`.
	file, line := defineAt(t, dir, "main.dx", 3, 22)
	if file != filepath.Join(dir, "models/builder.dx") || line != 4 {
		t.Fatalf("definition = %s:%d, want models/builder.dx:4", file, line)
	}
}

func TestHoverForwardedCall(t *testing.T) {
	dir := writeProject(t, forwardProject)
	mainPath := filepath.Join(dir, "main.dx")
	s := &Server{documents: map[string]string{}}
	got := s.hoverAt(pathToURI(mainPath), forwardProject["main.dx"], Position{Line: 3, Character: 22})
	if !strings.Contains(got, "where(column: string)") {
		t.Fatalf("hover on a forwarded call = %q, want the Query method", got)
	}
}

func TestCompletionListsForwardedMethods(t *testing.T) {
	dir := writeProject(t, forwardProject)
	got := map[string]bool{}
	for _, item := range moduleMemberCompletions(filepath.Join(dir, "models/user.dx"), nil) {
		got[item.Label] = true
	}
	for _, want := range []string{"query", "where", "count"} {
		if !got[want] {
			t.Errorf("completion after User. is missing %s; got %v", want, got)
		}
	}
}
