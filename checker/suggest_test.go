package checker

import (
	"fmt"
	"strings"
	"testing"
)

const suggestTask = `
struct Task {
	title: string
	done: bool

	fn complete(): void {}
}
interface Doer {
	fn complete(): void
}
fn make(): Task { return Task { title: "a", done: false } }
`

func TestUnknownMemberSuggestion(t *testing.T) {
	tests := []struct {
		name, body, want string
	}{
		{"field read", `let x: string = t.titel`, "struct 'Task' has no field or method 'titel'; did you mean 'title'?"},
		{"field write", `t.titel = "x"`, "struct 'Task' has no field 'titel'; did you mean 'title'?"},
		{"struct literal", `let u = Task { titel: "a", done: false }`, "struct 'Task' has no field 'titel'; did you mean 'title'?"},
		{"destructuring", `let { titel } = t`, "struct 'Task' has no field 'titel'; did you mean 'title'?"},
		{"method on a variable", `t.complet()`, "Task has no method 'complet'; did you mean 'complete'?"},
		{"method on a call", `make().complet()`, "Task has no method 'complet'; did you mean 'complete'?"},
		{"method value", `let f = t.complet`, "struct 'Task' has no field or method 'complet'; did you mean 'complete'?"},
		{"interface method", `let d: Doer = t
	d.complet()`, "interface Doer has no method 'complet'; did you mean 'complete'?"},
		{"swapped letters", `let x: bool = t.dnoe`, "did you mean 'done'?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mustFail(t, suggestTask+`
fn main(): void {
	let t: Task = make()
	`+tt.body+`
}`, tt.want)
		})
	}
}

func TestUnknownMemberNoSuggestion(t *testing.T) {
	err := checkSource(t, suggestTask+`
fn main(): void {
	let t: Task = make()
	let x: string = t.zzz
}`)
	if err == nil || strings.Contains(err.Error(), "did you mean") {
		t.Fatalf("want an error with no suggestion, got %v", err)
	}
}

func TestDidYouMean(t *testing.T) {
	cands := []string{"id", "title", "createdAt", "boardId"}
	tests := map[string]string{
		"titel":     "title",
		"tilte":     "title",
		"createdat": "createdAt",
		"boardID":   "boardId",
		"ix":        "id",
		"at":        "",
		"nothing":   "",
	}
	for name, want := range tests {
		got := didYouMean(name, cands)
		if want == "" && got != "" || want != "" && got != "; did you mean '"+want+"'?" {
			t.Errorf("didYouMean(%q) = %q, want %q", name, got, want)
		}
	}
}

// A call through a field path, `self.vlas.push(v)`, is held as a call on the
// "module" `self.vlas`, so a misspelt field read as a module nobody imported.
func TestMisspeltFieldInACallPath(t *testing.T) {
	const src = `
struct Inner {
	vals: int[]
}
struct Outer {
	vals: int[]
	inner: Inner

	fn add(v: int): void {
		%s
	}
}
fn main(): void {
	let none: int[] = []
	let o: Outer = Outer { vals: none, inner: Inner { vals: none } }
	%s
}`
	tests := []struct {
		name, method, main, want string
	}{
		{"self", `self.vlas.push(v)`, ``, "struct 'Outer' has no field 'vlas'; did you mean 'vals'?"},
		{"local", ``, `o.vlas.push(1)`, "struct 'Outer' has no field 'vlas'; did you mean 'vals'?"},
		{"nested", ``, `o.inner.vlas.push(1)`, "struct 'Inner' has no field 'vlas'; did you mean 'vals'?"},
		{"method missing on a real field", `self.vals.pushh(v)`, ``, "pushh"},
		{"nothing close", ``, `o.zzz.push(1)`, "struct 'Outer' has no field 'zzz'"},
		{"head is not a value", ``, `nope.vals.push(1)`, "module 'nope.vals' is not imported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// checkProject flattens methods as the build does, which is what
			// turns self.vlas into a path on a value.
			err := checkProject(t, map[string]string{"main.dx": fmt.Sprintf(src, tt.method, tt.main)})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want an error containing %q, got %v", tt.want, err)
			}
		})
	}
}
