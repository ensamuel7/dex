package checker

import (
	"testing"

	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/parser"
)

func TestNeverNarrowsAfterGuard(t *testing.T) {
	mustCheck(t, `
fn fail(m: string): never throws {
    throw Exception(m)
}
fn find(): string? {
    return null
}
fn name(): string throws {
    let s: string? = find()
    if (s == null) {
        fail("none")
    }
    return s
}
fn main(): void {}
`)
}

func TestNeverEndsNonVoidBody(t *testing.T) {
	mustCheck(t, `
fn fail(m: string): never throws {
    throw Exception(m)
}
fn pick(n: int): int throws {
    if (n > 0) {
        return n
    }
    fail("negative")
}
fn spin(): never {
    while (true) {
    }
}
fn chained(): never throws {
    fail("again")
}
fn main(): void {}
`)
}

func TestNeverThatCanReturn(t *testing.T) {
	cases := map[string]string{
		"falls off the end": `
fn abort(n: int): never throws {
    if (n > 0) {
        throw Exception("x")
    }
}`,
		"plain statement": `
fn abort(n: int): never {
    let x = n
}`,
		"loop with a break": `
fn abort(n: int): never {
    while (true) {
        if (n > 0) {
            break
        }
    }
}`,
		"loop that ends": `
fn abort(n: int): never {
    while (n > 0) {
    }
}`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			mustFail(t, src+"\nfn main(): void {}\n", "'abort' is declared never but can return at line")
		})
	}
}

func TestNeverWithReturn(t *testing.T) {
	mustFail(t, `
fn abort(n: int): never {
    if (n > 0) {
        return
    }
    while (true) {
    }
}
fn main(): void {}
`, "'abort' is declared never but can return at line 4")
}

func TestNeverCallHasNoValue(t *testing.T) {
	const decl = `
fn abort(): never throws {
    throw Exception("x")
}
`
	mustFail(t, decl+`fn main(): void {
    let x = abort()
}`, "abort() never returns, so it has no value")
	mustFail(t, decl+`fn f(): int {
    return abort()
}
fn main(): void {}`, "abort() never returns, so it has no value")
	mustFail(t, decl+`fn g(n: int): void {}
fn main(): void {
    g(abort())
}`, "abort() never returns, so it has no value")
}

func TestNeverIsNotAFunctionValue(t *testing.T) {
	mustFail(t, `
fn abort(): never throws {
    throw Exception("x")
}
fn main(): void {
    let f = abort
}`, "'abort' never returns and cannot be used as a function value")
}

func TestNeverOnlyAsReturnType(t *testing.T) {
	for _, src := range []string{
		"fn f(x: never): void {}\nfn main(): void {}",
		"fn main(): void {\n    let x: never = 1\n}",
		"fn main(): void {\n    let f = fn(): never { }\n}",
	} {
		if err := checkSourceOrParseErr(t, src); err == nil {
			t.Errorf("expected an error for %q", src)
		}
	}
}

// checkSourceOrParseErr is checkSource, but a parse error is returned rather
// than failing the test: `never` outside a return type is refused by either.
func checkSourceOrParseErr(t *testing.T, source string) error {
	t.Helper()
	tokens, err := lexer.New(source).Tokenize()
	if err != nil {
		return err
	}
	_, parseErrs := parser.New(tokens).Parse()
	if len(parseErrs) > 0 {
		return parseErrs[0]
	}
	return checkSource(t, source)
}
