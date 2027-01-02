package parser

import (
	"strings"
	"testing"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/token"
)

// A struct method may take a word keyword's name, and the name after a dot may
// be one, so a schema builder can have t.string("email").default("x"). Nowhere
// else is the word anything but the keyword.

func TestKeywordNamedMethodsParse(t *testing.T) {
	src := `struct Blueprint {
    cols: string[]
    fn string(name: string): &Blueprint { return self }
    fn int(name: string): &Blueprint { return self }
    fn default(value: string): &Blueprint { return self }
    fn delete(): int { return 0 }
    function if(): bool { return true }
    fn email(): &Blueprint { return self.string("email").default("x") }
}

fn main(): void {
    let t = Blueprint { cols: [] }
    t.string("a").default("x")
    t.int("age").default("0")
    let n = t.delete()
    let ts = [t]
    let b = ts[0].if()
}
`
	tokens, err := lexer.New(src).Tokenize()
	if err != nil {
		t.Fatalf("lex: %v", err)
	}
	prog, errs := New(tokens).Parse()
	if len(errs) > 0 {
		t.Fatalf("parse: %v", errs)
	}
	var names []string
	for _, s := range prog.Structs {
		if s.Name == "Blueprint" {
			for _, m := range s.Methods {
				names = append(names, m.Name)
			}
		}
	}
	if got, want := strings.Join(names, ","), "string,int,default,delete,if,email"; got != want {
		t.Errorf("methods = %s, want %s", got, want)
	}
	// t.string("a").default("x"): the outer call is default on the result of string.
	var mainFn *ast.Function
	for i := range prog.Functions {
		if prog.Functions[i].Name == "main" {
			mainFn = &prog.Functions[i]
		}
	}
	es, ok := mainFn.Body[1].(*ast.ExprStmt)
	if !ok {
		t.Fatalf("statement 2 is %T", mainFn.Body[1])
	}
	outer, ok := es.Expr.(*ast.CallExpr)
	if !ok || outer.Name != "default" {
		t.Fatalf("outer call = %#v", es.Expr)
	}
	inner, ok := outer.Recv.(*ast.CallExpr)
	if !ok || inner.Name != "string" || inner.Module != "t" {
		t.Fatalf("receiver = %#v", outer.Recv)
	}
}

func TestKeywordNamesRefusedOutsideMembers(t *testing.T) {
	for name, src := range map[string]string{
		"top-level function": "fn default(): int { return 1 }",
		"variable":           "fn main(): void {\n\tlet string = 1\n}",
		"field":              "struct S {\n\tdefault: int\n}",
		"parameter":          "fn f(int: int): int { return 1 }",
	} {
		t.Run(name, func(t *testing.T) {
			errs := parseErrs(t, src)
			if len(errs) == 0 {
				t.Fatal("expected an error, got none")
			}
			if !strings.Contains(errs[0].Error(), "expected identifier") {
				t.Errorf("error = %v", errs[0])
			}
		})
	}
}

func TestIsWordKeyword(t *testing.T) {
	for word, kind := range token.Keywords {
		if !token.IsWordKeyword(kind) {
			t.Errorf("%s is a keyword but not a word keyword", word)
		}
	}
	for _, kind := range []token.TokenKind{token.TokenIdent, token.TokenDot, token.TokenLParen, token.TokenString, token.TokenEOF} {
		if token.IsWordKeyword(kind) {
			t.Errorf("%v is not a word keyword", kind)
		}
	}
}

// A primitive type's keyword may name a function, as it may a method, since
// int(...) has no other meaning: a module's chain can start with log.int(...)
// and continue with the method of the same name.
func TestTypeKeywordNamesAFunction(t *testing.T) {
	prog := parse(t, "fn int(k: string, v: int): string { return k }\n"+
		"fn double(): double { return 0.5 }\n"+
		"fn main(): void {\n\tlet s = int(\"k\", 1)\n\tlet d = double()\n}")
	if prog.Functions[0].Name != "int" || prog.Functions[1].Name != "double" {
		t.Fatalf("names = %q, %q", prog.Functions[0].Name, prog.Functions[1].Name)
	}
	for i, want := range []string{"int", "double"} {
		let, ok := prog.Functions[2].Body[i].(*ast.LetStmt)
		if !ok {
			t.Fatalf("statement %d is %T", i, prog.Functions[2].Body[i])
		}
		call, ok := let.Value.(*ast.CallExpr)
		if !ok || call.Name != want || call.Module != "" {
			t.Errorf("statement %d value = %#v", i, let.Value)
		}
	}
}

// Only a type keyword directly before '(' reads as a name: a keyword that
// already means something there, or a type keyword used as a type, does not.
func TestTypeKeywordIsStillAType(t *testing.T) {
	prog := parse(t, "fn f(x: int): int[] {\n\tlet a: int[] = [x]\n\treturn a\n}")
	if len(prog.Functions) != 1 {
		t.Fatalf("functions = %d", len(prog.Functions))
	}
	for _, src := range []string{"fn if(): int { return 1 }", "fn int: int { return 1 }"} {
		if errs := parseErrs(t, src); len(errs) == 0 {
			t.Errorf("%s: expected an error", src)
		}
	}
}

func TestFloatLiteralOutOfRange(t *testing.T) {
	for _, lit := range []string{"1e400", "1e-400", "2.5e-999"} {
		errs := parseErrs(t, "fn main(): void {\n\tlet d: double = "+lit+"\n}")
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "out of range for a double") {
			t.Errorf("%s: errors = %v", lit, errs)
		}
	}
	for _, lit := range []string{"0e-400", "0.0e5", "5e-324", "1.7976931348623157e308"} {
		if errs := parseErrs(t, "fn main(): void {\n\tlet d: double = "+lit+"\n}"); len(errs) > 0 {
			t.Errorf("%s: %v", lit, errs[0])
		}
	}
}
