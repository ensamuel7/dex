package parser

import (
	"strings"
	"testing"

	"github.com/ensamuel7/dex/ast"
)

// Parentheses group a function type so a trailing [] or ? applies to the
// function rather than to what it returns.
func TestParseGroupedFunctionType(t *testing.T) {
	prog := parse(t, `
	struct S {
		hooks: (fn(): void)[]
		format: (fn(int): string)?
	}
	fn returnsArray(): fn(): int[] {
		return fn(): int[] { return [1] }
	}
	fn takes(work: (fn(): int)[], plain: (fn(): int)): (fn(): string)[] {
		return []
	}
	fn main(): void {
		let ws: (fn(): int)[] = []
	}`)

	fnInt := ast.FuncTypeOf(nil, ast.TypeInt)
	var takes, returnsArray *ast.Function
	for i := range prog.Functions {
		switch prog.Functions[i].Name {
		case "takes":
			takes = &prog.Functions[i]
		case "returnsArray":
			returnsArray = &prog.Functions[i]
		}
	}
	if takes == nil || returnsArray == nil {
		t.Fatal("functions not parsed")
	}
	if got := takes.Params[0].Type; got != ast.ArrayTypeOf(fnInt) {
		t.Errorf("(fn(): int)[] = %s, want an array of fn(): int", ast.DisplayType(got))
	}
	if got := takes.Params[1].Type; got != fnInt {
		t.Errorf("(fn(): int) = %s, want fn(): int", ast.DisplayType(got))
	}
	if got := ast.DisplayType(takes.ReturnType); got != "(fn(): string)[]" {
		t.Errorf("return type displays as %q", got)
	}
	if got := returnsArray.ReturnType; got != ast.FuncTypeOf(nil, ast.TypeArrayInt) {
		t.Errorf("fn(): int[] = %s, want a function returning int[]", ast.DisplayType(got))
	}

	def := prog.Structs[0]
	if got := ast.DisplayType(def.Fields[0].Type); got != "(fn(): void)[]" {
		t.Errorf("field hooks = %q", got)
	}
	if got := ast.DisplayType(def.Fields[1].Type); got != "(fn(int): string)?" {
		t.Errorf("field format = %q", got)
	}
}

func TestParseGroupedFunctionTypeInGeneric(t *testing.T) {
	prog := parse(t, `
	fn all<T>(work: (fn(): T)[]): T[] {
		return []
	}
	fn main(): void {}`)

	if len(prog.GenericFuncs) != 1 {
		t.Fatalf("GenericFuncs = %d, want 1", len(prog.GenericFuncs))
	}
	if got := ast.DisplayType(prog.GenericFuncs[0].Params[0].Type); got != "(fn(): T)[]" {
		t.Errorf("generic param = %q, want (fn(): T)[]", got)
	}
}

// Only a function type needs grouping, so nothing else may be grouped: (int)
// would be a second spelling of int.
func TestParseGroupedTypeOnlyFunctions(t *testing.T) {
	for _, src := range []string{
		"fn main(): void {\n let x: (int)[] = []\n}",
		"fn f(x: (string)?): void {}\nfn main(): void {}",
		"fn main(): void {\n let x: ((fn(): int))[] = []\n}",
	} {
		err := parseError(t, src)
		if err == nil || !strings.Contains(err.Error(), "only group a function type") {
			t.Errorf("%q: error = %v, want one about grouping a function type", src, err)
		}
	}

	err := parseError(t, "fn main(): void {\n let x: (fn(): int[] = []\n}")
	if err == nil || !strings.Contains(err.Error(), "expected ')'") {
		t.Errorf("unclosed group: error = %v", err)
	}
}
