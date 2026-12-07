package checker

import (
	"testing"

	"github.com/ensamuel7/dex/ast"
)

func TestReceiveTimeoutGivesOptional(t *testing.T) {
	mustCheckGeneric(t, `
	struct Outcome {
		value: string
	}
	fn work(): string {
		return "x"
	}
	fn main(): void {
		let ch = channel(int)
		let n: int? = receive(ch, 10)
		let os = channel(Outcome)
		let o: Outcome? = receive(os, 0)
		let task = spawn work()
		let s: string? = receive(task, 5)
	}`)

	mustFailGeneric(t, `
	fn main(): void {
		let ch = channel(int)
		let n: int = receive(ch, 10)
	}`, "int?")
}

func TestReceiveTimeoutRefusals(t *testing.T) {
	mustFailGeneric(t, `
	fn main(): void {
		let ch = channel(int)
		let n = receive(ch, "soon")
	}`, "receive()'s timeout is a number of milliseconds, an int, got string")

	mustFailGeneric(t, `
	fn idle(): void {}
	fn main(): void {
		let t = spawn idle()
		let x = receive(t, 10)
	}`, "cannot give one for nothing (the task returns nothing)")
}

func TestTimedReceiveElemSupported(t *testing.T) {
	ast.ResetOptionalTypes()
	for _, tc := range []struct {
		t    ast.Type
		want bool
	}{
		{ast.TypeInt, true},
		{ast.TypeString, true},
		{ast.TypeArrayInt, true},
		{ast.TypeVoid, false},
		{ast.OptionalTypeOf(ast.TypeInt), false},
	} {
		if got := timedReceiveElemSupported(tc.t); got != tc.want {
			t.Errorf("%s: got %v, want %v", ast.DisplayType(tc.t), got, tc.want)
		}
	}
}
