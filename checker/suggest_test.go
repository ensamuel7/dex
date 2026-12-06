package checker

import (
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
