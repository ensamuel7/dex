package parser

import (
	"strings"
	"testing"

	"github.com/ensamuel7/dex/ast"
)

func TestParseArrowLambda(t *testing.T) {
	prog := parse(t, `
	fn main(): void {
		let f = fn(x: int) => x * 2
	}`)
	let := prog.Functions[0].Body[0].(*ast.LetStmt)
	lam, ok := let.Value.(*ast.LambdaExpr)
	if !ok {
		t.Fatalf("value is %T, want a lambda", let.Value)
	}
	if !lam.InferReturn || len(lam.Params) != 1 || lam.Params[0].Type != ast.TypeInt {
		t.Fatalf("lambda = %+v", lam)
	}
	ret, ok := lam.Body[0].(*ast.ReturnStmt)
	if !ok || len(lam.Body) != 1 {
		t.Fatalf("body = %+v, want one return", lam.Body)
	}
	if _, ok := ret.Value.(*ast.BinaryExpr); !ok {
		t.Errorf("returned %T, want the whole x * 2", ret.Value)
	}
}

// Elements of an array literal end at the comma.
func TestParseArrowLambdasInArray(t *testing.T) {
	prog := parse(t, `
	fn main(): void {
		let fs = [fn() => 1, fn() => 2]
	}`)
	arr := prog.Functions[0].Body[0].(*ast.LetStmt).Value.(*ast.ArrayLitExpr)
	if len(arr.Elems) != 2 {
		t.Fatalf("elements = %d, want 2", len(arr.Elems))
	}
}

func TestParseArrowLambdaRefusesReturnType(t *testing.T) {
	err := parseError(t, "fn main(): void {\n let f = fn(): int => 1\n}")
	if err == nil || !strings.Contains(err.Error(), "takes its return type from its expression") {
		t.Fatalf("error = %v", err)
	}
}
