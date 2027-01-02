package codegen

import (
	"math"
	"strings"
	"testing"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/checker"
	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/parser"
	"github.com/ensamuel7/dex/stdlib"
	"github.com/ensamuel7/dex/token"
)

// generate runs the full pipeline (lex -> parse -> check -> codegen) and returns the C code.
func generate(t *testing.T, source string) string {
	t.Helper()
	return generateWith(t, source, nil)
}

// generateWith is generate with a hook to configure the generator first, for
// the modes that are off by default.
func generateWith(t *testing.T, source string, configure func(*Generator)) string {
	t.Helper()
	ast.ResetStructTypes()
	ast.ResetDbFillKeys()
	ast.ResetChanTypes()
	ast.ResetTaskTypes()
	ast.ResetWeakTypes()
	ast.ResetStructArrayTypes()
	ast.ResetOptionalTypes()
	ast.ResetRefTypes()
	ast.ResetFuncTypes()
	ast.ResetMapTypes()
	ast.ResetEnumTypes()
	stdlib.RegisterAllModuleTypes()
	ast.RegisterExceptionType() // built-in, registered the same way main.go does

	tokens, err := lexer.New(source).Tokenize()
	if err != nil {
		t.Fatalf("lexer error: %v", err)
	}

	importPaths := extractCodegenImportPaths(tokens)
	typeNames := stdlib.ModuleTypesForImports(importPaths)

	p := parser.New(tokens)
	for _, name := range typeNames {
		p.AddStructName(name)
	}
	p.AddStructName("Exception") // built-in, registered the same way main.go does
	prog, parseErrs := p.Parse()
	if len(parseErrs) > 0 {
		t.Fatalf("parser error: %v", parseErrs[0])
	}
	if checkErrs := checker.New().Check(prog); len(checkErrs) > 0 {
		t.Fatalf("checker error: %v", checkErrs[0])
	}
	g := New()
	if configure != nil {
		configure(g)
	}
	return g.Generate(prog)
}

func extractCodegenImportPaths(tokens []token.Token) []string {
	var paths []string
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i].Kind == token.TokenImport && tokens[i+1].Kind == token.TokenString {
			paths = append(paths, tokens[i+1].Value)
		}
	}
	return paths
}

// assertContains checks that the output contains the expected substring.
func assertContains(t *testing.T, output, substr string) {
	t.Helper()
	if !strings.Contains(output, substr) {
		t.Errorf("output does not contain %q.\nOutput:\n%s", substr, output)
	}
}

// assertNotContains checks that the output does NOT contain the given substring.
func assertNotContains(t *testing.T, output, substr string) {
	t.Helper()
	if strings.Contains(output, substr) {
		t.Errorf("output should not contain %q.\nOutput:\n%s", substr, output)
	}
}

// --- Literal codegen ---

func TestCodegenIntLit(t *testing.T) {
	out := generate(t, "fn main(): int { return 42 }")
	assertContains(t, out, "return 42;")
}

func TestCodegenFloatLit(t *testing.T) {
	out := generate(t, "fn main(): double { return 3.14 }")
	assertContains(t, out, "return 3.14;")
}

func TestCodegenBoolLit(t *testing.T) {
	out := generate(t, "fn main(): bool { return true }")
	assertContains(t, out, "return true;")
	assertContains(t, out, "stdbool.h")

	out2 := generate(t, "fn main(): bool { return false }")
	assertContains(t, out2, "return false;")
}

func TestCodegenStringLit(t *testing.T) {
	out := generate(t, `fn main(): string { return "hello" }`)
	assertContains(t, out, `"hello"`)
}

func TestCodegenStringEscaping(t *testing.T) {
	out := generate(t, `fn main(): string { return "a\nb" }`)
	assertContains(t, out, `"a\nb"`)
}

// --- Binary ops ---

func TestCodegenBinaryArithmetic(t *testing.T) {
	tests := []struct {
		source   string
		expected string
	}{
		{"fn main(): int { return 1 + 2 }", "(1 + 2)"},
		{"fn main(): int { return 3 - 1 }", "(3 - 1)"},
		{"fn main(): int { return 2 * 3 }", "(2 * 3)"},
		{"fn main(): int { return 6 / 2 }", "dex_div_int(6, 2)"},
		{"fn main(): int { return 7 % 3 }", "dex_mod_int(7, 3)"},
	}
	for _, tt := range tests {
		out := generate(t, tt.source)
		assertContains(t, out, tt.expected)
	}
}

func TestCodegenStringConcat(t *testing.T) {
	out := generate(t, `fn main(): string { return "a" + "b" }`)
	assertContains(t, out, "dex_str_concat(")
}

func TestCodegenStringComparison(t *testing.T) {
	out := generate(t, `fn main(): bool { return "a" == "b" }`)
	assertContains(t, out, `(sizeof("a") == sizeof("b") && memcmp("a", "b", sizeof("a")) == 0)`)
}

func TestCodegenStringNeq(t *testing.T) {
	out := generate(t, `fn main(): bool { return "a" != "b" }`)
	assertContains(t, out, `(!(sizeof("a") == sizeof("b")`)
}

func TestCodegenStrictEq(t *testing.T) {
	out := generate(t, `fn main(): bool { return 1 === 2 }`)
	assertContains(t, out, "(1 == 2)")
}

func TestCodegenStrictNeq(t *testing.T) {
	out := generate(t, `fn main(): bool { return 1 !== 2 }`)
	assertContains(t, out, "(1 != 2)")
}

func TestCodegenStrictEqString(t *testing.T) {
	out := generate(t, `fn main(): bool { return "a" === "b" }`)
	assertContains(t, out, `memcmp("a", "b", sizeof("a")) == 0`)
}

func TestCodegenCrossNumericEqIntLong(t *testing.T) {
	out := generate(t, `fn main(): bool {
		let x: int = 42
		let y: long = 42
		return x == y
	}`)
	assertContains(t, out, "(long)")
}

func TestCodegenCrossNumericEqIntDouble(t *testing.T) {
	out := generate(t, `fn main(): bool {
		let x: int = 42
		let y: double = 42.0
		return x == y
	}`)
	assertContains(t, out, "(double)")
}

func TestCodegenCrossNumericEqLongDouble(t *testing.T) {
	out := generate(t, `fn main(): bool {
		let x: long = 100
		let y: double = 100.0
		return x == y
	}`)
	assertContains(t, out, "(double)")
}

func TestCodegenAssert(t *testing.T) {
	out := generate(t, `fn main(): void {
		assert(true)
	}`)
	assertContains(t, out, "if (!(true))")
	assertContains(t, out, "fprintf(stderr,")
	assertContains(t, out, "exit(1)")
	assertContains(t, out, "stdio.h")
	assertContains(t, out, "stdlib.h")
}

// --- Unary ops ---

func TestCodegenUnaryNeg(t *testing.T) {
	out := generate(t, "fn main(): int { return -42 }")
	assertContains(t, out, "(-42)")
}

func TestCodegenUnaryNot(t *testing.T) {
	out := generate(t, "fn main(): bool { return !true }")
	assertContains(t, out, "(!true)")
}

// --- Variables ---

func TestCodegenLetInt(t *testing.T) {
	out := generate(t, "fn main(): int { let x: int = 42 return x }")
	assertContains(t, out, "int x = 42;")
}

func TestCodegenLetBool(t *testing.T) {
	out := generate(t, "fn main(): void { let b: bool = true }")
	assertContains(t, out, "_Bool b = true;")
}

func TestCodegenLetString(t *testing.T) {
	out := generate(t, `fn main(): void { let s: string = "hi" }`)
	assertContains(t, out, "DexString* s = DEX_LIT(")
}

// A literal is emitted once as an immortal static instead of being allocated at
// every evaluation. Three properties hold that together, and each is a bug if
// it goes: the count is the sentinel retain and release test for, the object is
// const so a write would fault rather than corrupt a shared string, and the
// same value appearing twice resolves to one definition.
func TestCodegenStringLiteralPool(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: string = "dup"
		let b: string = "dup"
		let c: string = "other"
	}`)
	assertContains(t, out, `DEX_LIT_DEF(_dex_lit_0, "dup");`)
	assertContains(t, out, `DEX_LIT_DEF(_dex_lit_1, "other");`)
	assertNotContains(t, out, `DEX_LIT_DEF(_dex_lit_2`)
	// Both names reach the one definition.
	assertContains(t, out, "DexString* a = DEX_LIT(_dex_lit_0)")
	assertContains(t, out, "DexString* b = DEX_LIT(_dex_lit_0)")
	// No literal is allocated any more.
	assertNotContains(t, out, `dex_string_from_lit("dup")`)
	// The two halves of immortality, in the runtime the pool depends on.
	assertContains(t, out, "static const struct { DexObjHeader hdr;")
	assertContains(t, out, ".rc = DEX_RC_IMMORTAL")
	assertContains(t, out, "if (DEX_IS_IMMORTAL(obj)) return;")
}

// Ownership is deliberately unchanged: a literal still counts as a new
// allocation, so every retain and release codegen emitted before is still
// emitted. They are no-ops at runtime rather than absent, which is what makes
// the pool safe to add without revisiting an ownership decision.
func TestCodegenStringLiteralKeepsOwnershipShape(t *testing.T) {
	out := generate(t, `fn take(s: string): int { return s.len() }
fn main(): void {
	let n: int = take("needle")
}`)
	assertContains(t, out, "DEX_LIT(")
	assertContains(t, out, "dex_release(_dex_tmp_")
}

func TestCodegenStringLiteralWithNulIsPooledWhole(t *testing.T) {
	out := generate(t, "fn main(): void { let s: string = \"a\\0b\" }")
	assertContains(t, out, `DEX_LIT_DEF(_dex_lit_0, "a\000b");`)
}

func TestCodegenStringLiteralEscapesAreExact(t *testing.T) {
	out := generate(t, "fn main(): void { let s: string = \"\\x1fabc \\xe9 \\u{e9}\" }")
	assertContains(t, out, `"\037abc \351 é"`)
}

func TestCodegenCharEscapesAreOneByte(t *testing.T) {
	out := generate(t, "fn main(): void {\n let a: char = '\\x1f'\n let b: char = '\\xff'\n let c: char = '\\0'\n}")
	assertContains(t, out, `'\037'`)
	assertContains(t, out, `'\377'`)
	assertContains(t, out, `'\000'`)
}

func TestCodegenLetLong(t *testing.T) {
	out := generate(t, `fn f(l: long): long { return l }
		fn main(): void {}`)
	assertContains(t, out, "long f(long l)")
}

func TestCodegenLetDouble(t *testing.T) {
	out := generate(t, "fn main(): double { let d: double = 3.14 return d }")
	assertContains(t, out, "double d = 3.14;")
}

func TestCodegenLetArrayInt(t *testing.T) {
	out := generate(t, "fn main(): int { let a: int[] = [1, 2] return a[0] }")
	assertContains(t, out, "DexArrayInt* a = dex_array_int_new();")
	assertContains(t, out, "dex_array_int_push(a, 1);")
	assertContains(t, out, "dex_array_int_push(a, 2);")
}

// A literal longer than an array's initial capacity of eight. Written slot by
// slot into `->data[i]`, as this used to be, the ninth element wrote past the
// allocation; push grows it.
func TestCodegenLetArrayBeyondInitialCapacity(t *testing.T) {
	out := generate(t, "fn main(): int { let a: int[] = [1,2,3,4,5,6,7,8,9,10] return a[9] }")
	assertContains(t, out, "dex_array_int_push(a, 10);")
	assertNotContains(t, out, "a->data[9] =")
}

// An array literal that borrows a variable must retain it: the array releases
// every slot when it dies, and the variable is still owned by its scope.
// `["find", dir]` freed the caller's `dir` before this was fixed.
func TestCodegenArrayLitRetainsBorrowedString(t *testing.T) {
	out := generate(t, `fn main(): void {
		let dir: string = "/tmp/x"
		let argv: string[] = ["find", dir]
	}`)
	// push retains, so a borrowed element is pushed and *not* released...
	assertContains(t, out, "dex_array_string_push(argv,")
	// ...while a literal is a pooled immortal static, so push's retain and the
	// release that follows it are both no-ops on it.
	assertContains(t, out, "DEX_LIT(")
	assertNotContains(t, out, "argv->data[1] = dir;")
}

// The same array literal in expression position — passed straight to a call
// rather than bound to a name — takes the identical path.
func TestCodegenArrayLitExprReleasesOwnedElements(t *testing.T) {
	out := generate(t, `fn take(items: string[]): int { return items.len() }
fn main(): void {
	let n: int = take(["a", "b"])
}`)
	assertContains(t, out, "dex_array_string_push(")
	assertContains(t, out, "dex_release(")
}

// A string array's slot owns its reference. Overwriting one releases what was
// there and takes a reference to what replaces it.
func TestCodegenStringIndexAssignOwnership(t *testing.T) {
	out := generate(t, `fn main(): void {
		let names: string[] = ["a", "b"]
		let other: string = "c"
		names[0] = other
	}`)
	assertContains(t, out, "dex_retain(")
	assertContains(t, out, "dex_release(*")
}

// --- Control flow ---

func TestCodegenIfElse(t *testing.T) {
	out := generate(t, `fn main(): int {
		if (true) { return 1 } else { return 0 }
	}`)
	assertContains(t, out, "if (true)")
	assertContains(t, out, "} else {")
}

func TestCodegenWhile(t *testing.T) {
	out := generate(t, `fn main(): int {
		let x: int = 0
		while (x < 10) { x = x + 1 }
		return x
	}`)
	assertContains(t, out, "while (x < 10)")
}

// --- Functions ---

func TestCodegenFunctionNoParams(t *testing.T) {
	out := generate(t, "fn main(): int { return 0 }")
	assertContains(t, out, "int main(")
	assertContains(t, out, "return 0;")
}

func TestCodegenVoidMainImplicitReturn(t *testing.T) {
	out := generate(t, "fn main(): void {}")
	assertContains(t, out, "int main(")
	assertContains(t, out, "return 0;")
}

func TestCodegenFunctionWithParams(t *testing.T) {
	out := generate(t, `
		fn add(a: int, b: int): int { return a + b }
		fn main(): int { return add(1, 2) }
	`)
	assertContains(t, out, "int add(int a, int b)")
	assertContains(t, out, "add(1, 2)")
}

func TestCodegenMultipleFunctions(t *testing.T) {
	out := generate(t, `
		fn foo(): int { return 1 }
		fn bar(): int { return 2 }
		fn main(): int { return foo() + bar() }
	`)
	assertContains(t, out, "int foo(")
	assertContains(t, out, "int bar(")
	assertContains(t, out, "int main(")
}

func TestCodegenVoidStringFunc(t *testing.T) {
	out := generate(t, `fn handler(): string { return "ok" }
		fn main(): void {}`)
	assertContains(t, out, "DexString* handler(void)")
}

// --- Arrays ---

func TestCodegenArrayPush(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1]
		a.push(2)
	}`)
	assertContains(t, out, "dex_array_int_push(a, 2)")
}

func TestCodegenArrayLen(t *testing.T) {
	out := generate(t, `fn main(): int {
		let a: int[] = [1, 2, 3]
		return a.len()
	}`)
	assertContains(t, out, "a->len")
}

func TestCodegenArrayIndexing(t *testing.T) {
	out := generate(t, `fn main(): int {
		let a: int[] = [10, 20]
		return a[0]
	}`)
	assertContains(t, out, "a->data[dex_checked_index(0, a->len)]")
}

func TestCodegenEmptyArray(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = []
	}`)
	assertContains(t, out, "DexArrayInt* a = dex_array_int_new();")
}

func TestCodegenIndexAssign(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2]
		a[0] = 99
	}`)
	assertContains(t, out, "int _assign_tmp = 99;")
	assertContains(t, out, "a->len)] = _assign_tmp;")
}

// --- Stdlib codegen ---

func TestCodegenFmtPrint(t *testing.T) {
	out := generate(t, `import "fmt" fn main(): void { fmt.print(42) }`)
	assertContains(t, out, `printf("%d", 42)`)
}

func TestCodegenFmtPrintln(t *testing.T) {
	out := generate(t, `import "fmt" fn main(): void { fmt.println(42) }`)
	assertContains(t, out, `printf("%d\n", 42)`)
}

func TestCodegenFmtPrintStr(t *testing.T) {
	out := generate(t, `import "fmt" fn main(): void { fmt.println("hi") }`)
	assertContains(t, out, `printf("%s\n"`)
}

func TestCodegenFmtPrintLong(t *testing.T) {
	out := generate(t, `import "fmt" fn f(l: long): void {
		fmt.println(l)
	}
	fn main(): void {}`)
	assertContains(t, out, `printf("%ld\n"`)
}

func TestCodegenFmtPrintDouble(t *testing.T) {
	out := generate(t, `import "fmt" fn main(): void { fmt.println(3.14) }`)
	assertContains(t, out, `dex_print_double(3.14, 1)`)
}

func TestCodegenFmtPrintBool(t *testing.T) {
	out := generate(t, `import "fmt" fn main(): void { fmt.println(true) }`)
	assertContains(t, out, `printf("%s\n"`)
	assertContains(t, out, `"true" : "false"`)
}

func TestCodegenJsonStringify(t *testing.T) {
	out := generate(t, `import "json" fn main(): string {
		let a: int[] = [1, 2]
		return json.encode(a)
	}`)
	// The array is bound to a temporary first, so that encoding the result of a
	// call works the same way as encoding a named local.
	assertContains(t, out, "dex_json_stringify_int(")
	assertContains(t, out, "dex_string_from_cstr(")
}

func TestCodegenHttpRoute(t *testing.T) {
	out := generate(t, `import "http" fn handler(): string { return "ok" }
		fn main(): void {
			http.route("GET", "/", "handler")
		}
	`)
	assertContains(t, out, "dex_route(")
	assertContains(t, out, "handler)")
}

func TestCodegenHttpListen(t *testing.T) {
	out := generate(t, `import "http" fn handler(): string { return "ok" }
		fn main(): void {
			http.listen(8080)
		}
	`)
	assertContains(t, out, "dex_listen(8080)")
}

// --- Feature detection ---

func TestFeatureDetectBool(t *testing.T) {
	out := generate(t, "fn main(): bool { return true }")
	assertContains(t, out, "stdbool.h")
}

func TestFeatureDetectNoBool(t *testing.T) {
	out := generate(t, "fn main(): int { return 42 }")
	assertNotContains(t, out, "stdbool.h")
}

func TestFeatureDetectString(t *testing.T) {
	out := generate(t, `fn main(): string { return "hi" }`)
	assertContains(t, out, "dex_str_concat")
}

func TestFeatureDetectNoString(t *testing.T) {
	out := generate(t, "fn main(): int { return 42 }")
	assertNotContains(t, out, "dex_str_concat")
}

func TestFeatureDetectArray(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2]
	}`)
	assertContains(t, out, "DexArrayInt")
}

func TestFeatureDetectNoArray(t *testing.T) {
	out := generate(t, "fn main(): int { return 42 }")
	assertNotContains(t, out, "DexArrayInt")
}

// --- Assign statement ---

func TestCodegenAssign(t *testing.T) {
	out := generate(t, `fn main(): int {
		let x: int = 1
		x = 2
		return x
	}`)
	assertContains(t, out, "x = 2;")
}

// --- Block statement ---

func TestCodegenBlock(t *testing.T) {
	out := generate(t, `fn main(): void {
		{ let x: int = 1 }
	}`)
	assertContains(t, out, "{\n")
}

// --- Type mappings ---

func TestCTypeMapping(t *testing.T) {
	g := New()
	tests := []struct {
		typ  ast.Type
		want string
	}{
		{ast.TypeInt, "int"},
		{ast.TypeBool, "_Bool"},
		{ast.TypeString, "DexString*"},
		{ast.TypeLong, "long"},
		{ast.TypeDouble, "double"},
		{ast.TypeVoid, "void"},
		{ast.TypeArrayInt, "DexArrayInt*"},
		{ast.TypeArrayBool, "DexArrayBool*"},
		{ast.TypeArrayString, "DexArrayString*"},
		{ast.TypeArrayLong, "DexArrayLong*"},
		{ast.TypeArrayDouble, "DexArrayDouble*"},
	}
	for _, tt := range tests {
		got := g.cType(tt.typ)
		if got != tt.want {
			t.Errorf("cType(%d) = %q, want %q", tt.typ, got, tt.want)
		}
	}
}

func TestCBinOpMapping(t *testing.T) {
	g := New()
	tests := []struct {
		op   ast.BinOp
		want string
	}{
		{ast.BinAdd, "+"},
		{ast.BinSub, "-"},
		{ast.BinMul, "*"},
		{ast.BinDiv, "/"},
		{ast.BinMod, "%"},
		{ast.BinEq, "=="},
		{ast.BinNeq, "!="},
		{ast.BinStrictEq, "=="},
		{ast.BinStrictNeq, "!="},
		{ast.BinLt, "<"},
		{ast.BinGt, ">"},
		{ast.BinLte, "<="},
		{ast.BinGte, ">="},
		{ast.BinAnd, "&&"},
		{ast.BinOr, "||"},
	}
	for _, tt := range tests {
		got := g.cBinOp(tt.op)
		if got != tt.want {
			t.Errorf("cBinOp(%d) = %q, want %q", tt.op, got, tt.want)
		}
	}
}

// --- Array type codegen variants ---

func TestCodegenArrayBool(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: bool[] = [true, false]
	}`)
	assertContains(t, out, "DexArrayBool* a = dex_array_bool_new();")
}

func TestCodegenArrayString(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: string[] = ["a", "b"]
	}`)
	assertContains(t, out, "DexArrayString* a = dex_array_string_new();")
}

func TestCodegenArrayLong(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: long[] = []
	}`)
	assertContains(t, out, "DexArrayLong* a = dex_array_long_new();")
}

func TestCodegenArrayDouble(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: double[] = []
	}`)
	assertContains(t, out, "DexArrayDouble* a = dex_array_double_new();")
}

func TestCodegenArraySort(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [3, 1, 2]
		a.sort("asc")
	}`)
	assertContains(t, out, "dex_array_int_sort_asc(a)")

	out2 := generate(t, `fn main(): void {
		let a: string[] = ["c", "a"]
		a.sort("desc")
	}`)
	assertContains(t, out2, "dex_array_string_sort_desc(a)")
}

func TestCodegenArrayPop(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2, 3]
		let x: int = a.pop()
	}`)
	assertContains(t, out, "dex_array_int_pop(a)")
}

func TestCodegenArrayRemove(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2, 3]
		a.remove(0)
	}`)
	assertContains(t, out, "dex_array_int_remove(a, 0)")
}

func TestCodegenArrayContains(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2, 3]
		let b: bool = a.contains(2)
	}`)
	assertContains(t, out, "dex_array_int_contains(a, 2)")
}

func TestCodegenArrayIndexOf(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: string[] = ["a", "b"]
		let i: int = a.indexOf("b")
	}`)
	// The needle is hoisted rather than inlined. indexOf only reads it, so a
	// literal argument minted a reference nobody owned; this assertion used to
	// require that leaking shape. The hoist is still what matters — the literal
	// being a pooled static is what makes the release below free rather than
	// necessary.
	assertContains(t, out, `dex_array_string_indexOf(a, _dex_tmp_`)
	assertContains(t, out, `_dex_tmp_2 = DEX_LIT(`)
	assertContains(t, out, `dex_release(_dex_tmp_2)`)
}

func TestCodegenLiteralAdaptsAdd(t *testing.T) {
	out := generate(t, `fn main(): void {
		let b: double = 2.0
		let c: double = b + 1
	}`)
	assertContains(t, out, "(double)")
}

func TestCodegenLiteralAdaptsDiv(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: double = 10.0
		let c: double = a / 3
	}`)
	assertContains(t, out, "(double)")
	assertNotContains(t, out, "dex_check_nonzero_double")
}

func TestCodegenLiteralAdaptsMul(t *testing.T) {
	out := generate(t, `fn main(): void {
		let b: long = 3
		let c: long = b * 2
	}`)
	assertContains(t, out, "(long)")
}

func TestCodegenArrayReverse(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2, 3]
		a.reverse()
	}`)
	assertContains(t, out, "dex_array_int_reverse(a)")
}

// --- Break and Continue ---

func TestCodegenBreak(t *testing.T) {
	out := generate(t, `fn main(): void {
		while (true) {
			break
		}
	}`)
	assertContains(t, out, "break;")
}

func TestCodegenContinue(t *testing.T) {
	out := generate(t, `fn main(): void {
		while (true) {
			continue
		}
	}`)
	assertContains(t, out, "continue;")
}

// --- For loop ---

func TestCodegenForLoop(t *testing.T) {
	out := generate(t, `fn main(): void {
		for(let i: int = 0; i < 10; i++) { }
	}`)
	assertContains(t, out, "for (int i = 0; i < 10; i++)")
}

func TestCodegenForLoopDecrement(t *testing.T) {
	out := generate(t, `fn main(): void {
		for(let i: int = 10; i > 0; i--) { }
	}`)
	assertContains(t, out, "for (int i = 10; i > 0; i--)")
}

func TestCodegenForLoopCompoundAssign(t *testing.T) {
	out := generate(t, `fn main(): void {
		for(let i: int = 0; i < 100; i += 2) { }
	}`)
	assertContains(t, out, "for (int i = 0; i < 100; i += 2)")
}

func TestCodegenForLoopBody(t *testing.T) {
	out := generate(t, `fn main(): void {
		let sum: int = 0
		for(let i: int = 0; i < 5; i++) {
			sum += i
		}
	}`)
	assertContains(t, out, "for (int i = 0; i < 5; i++)")
	assertContains(t, out, "sum += i;")
}

// --- Foreach ---

func TestCodegenForeachValueOnly(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2, 3]
		foreach(a as n) {
			let x: int = n
		}
	}`)
	assertContains(t, out, "for (int _foreach_idx_0 = 0; _foreach_idx_0 < (a ? a->len : 0); _foreach_idx_0++)")
	assertContains(t, out, "int n = a->data[_foreach_idx_0];")
}

func TestCodegenForeachWithIndex(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [10, 20, 30]
		foreach(a as i, n) {
			let x: int = i + n
		}
	}`)
	assertContains(t, out, "int n = a->data[_foreach_idx_0];")
	assertContains(t, out, "int i = _foreach_idx_0;")
}

func TestCodegenForeachUniqueCounters(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2]
		let b: int[] = [3, 4]
		foreach(a as x) { }
		foreach(b as y) { }
	}`)
	assertContains(t, out, "_foreach_idx_0")
	assertContains(t, out, "_foreach_idx_1")
}

// --- Increment/Decrement/CompoundAssign ---

func TestCodegenIncrement(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x: int = 0
		x++
	}`)
	assertContains(t, out, "x++;")
}

func TestCodegenDecrement(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x: int = 10
		x--
	}`)
	assertContains(t, out, "x--;")
}

func TestCodegenCompoundAssignAdd(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x: int = 0
		x += 5
	}`)
	assertContains(t, out, "x += 5;")
}

func TestCodegenCompoundAssignSub(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x: int = 10
		x -= 3
	}`)
	assertContains(t, out, "x -= 3;")
}

// --- Type Inference ---

func TestCodegenTypeInferenceInt(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x = 42
	}`)
	assertContains(t, out, "int x = 42;")
}

func TestCodegenTypeInferenceDouble(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x = 3.14
	}`)
	assertContains(t, out, "double x = 3.14;")
}

func TestCodegenTypeInferenceString(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x = "hello"
	}`)
	assertContains(t, out, "DexString* x = DEX_LIT(")
}

func TestCodegenTypeInferenceBool(t *testing.T) {
	out := generate(t, `fn main(): void {
		let x = true
	}`)
	assertContains(t, out, "_Bool x = true;")
}

func TestCodegenTypeInferenceArray(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a = [1, 2, 3]
	}`)
	assertContains(t, out, "DexArrayInt* a = dex_array_int_new();")
	assertContains(t, out, "dex_array_int_push(a, 1);")
	assertContains(t, out, "dex_array_int_push(a, 3);")
}

// --- Runtime safety checks ---

func TestCodegenBoundsCheckRead(t *testing.T) {
	out := generate(t, `fn main(): int {
		let a: int[] = [1, 2, 3]
		return a[1]
	}`)
	assertContains(t, out, "(a->data[dex_checked_index(1, a->len)])")
}

func TestCodegenBoundsCheckReadVariable(t *testing.T) {
	out := generate(t, `fn main(): int {
		let a: int[] = [1, 2, 3]
		let i: int = 0
		return a[i]
	}`)
	assertContains(t, out, "(a->data[dex_checked_index(i, a->len)])")
}

func TestCodegenBoundsCheckWrite(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: int[] = [1, 2, 3]
		a[1] = 42
	}`)
	assertContains(t, out, "long _dex_tmp_0 = 1;")
	assertContains(t, out, "a->data[dex_checked_index(_dex_tmp_0, a->len)] = _assign_tmp;")
}

func TestCodegenDivByZeroCheckInt(t *testing.T) {
	out := generate(t, `fn main(): int {
		let a: int = 10
		let b: int = 2
		return a / b
	}`)
	assertContains(t, out, "dex_div_int(a, b)")
}

func TestCodegenModByZeroCheckInt(t *testing.T) {
	out := generate(t, `fn main(): int {
		let a: int = 10
		let b: int = 3
		return a % b
	}`)
	assertContains(t, out, "dex_mod_int(a, b)")
}

func TestCodegenDivByZeroCheckAdaptedLiteral(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: long = 10
		let c: long = a / 3
	}`)
	assertContains(t, out, "dex_div_long(")
}

func TestCodegenNoDivCheckForOtherOps(t *testing.T) {
	out := generate(t, `fn main(): int {
		let a: int = 10
		let b: int = 2
		return a + b
	}`)
	assertNotContains(t, out, "dex_check_nonzero")
}

// --- HTTP Client Codegen ---

func TestCodegenHttpGet(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let resp: HttpResponse = http.get("https://example.com")
}`)
	assertContains(t, out, "dex_http_get(")
	assertContains(t, out, "Dex_HttpResponse")
}

func TestCodegenHttpPost(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let resp: HttpResponse = http.post("https://example.com", "{}")
}`)
	assertContains(t, out, "dex_http_post(")
}

func TestCodegenHttpPut(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let resp: HttpResponse = http.put("https://example.com/1", "{}")
}`)
	assertContains(t, out, "dex_http_put(")
}

func TestCodegenHttpPatch(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let resp: HttpResponse = http.patch("https://example.com/1", "{}")
}`)
	assertContains(t, out, "dex_http_patch(")
}

func TestCodegenHttpDelete(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let resp: HttpResponse = http.delete("https://example.com/1")
}`)
	assertContains(t, out, "dex_http_delete(")
}

func TestCodegenHttpRequest(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let resp: HttpResponse = http.request("POST", "https://example.com", "{}", "Authorization: Bearer token")
}`)
	assertContains(t, out, "dex_http_request(")
}

func TestCodegenHttpFormFunctions(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let form: string = http.formNew()
	form = http.formField(form, "name", "Alice")
	form = http.formFile(form, "avatar", "/path/to/file.jpg")
	let resp: HttpResponse = http.postForm("https://example.com/upload", form)
}`)
	assertContains(t, out, "dex_http_form_new()")
	assertContains(t, out, "dex_http_form_field(")
	assertContains(t, out, "dex_http_form_file(")
	assertContains(t, out, "dex_http_post_form(")
}

func TestCodegenHttpStructTypedefBeforeRuntime(t *testing.T) {
	out := generate(t, `import "http"
fn main(): void {
	let resp: HttpResponse = http.get("https://example.com")
}`)
	// Struct typedef must appear before the C runtime that uses it
	typedefIdx := strings.Index(out, "struct Dex_HttpResponse {")
	runtimeIdx := strings.Index(out, "dex_route_entry")
	if typedefIdx < 0 || runtimeIdx < 0 {
		t.Fatal("expected both typedef and runtime in output")
	}
	if typedefIdx > runtimeIdx {
		t.Error("struct typedef should appear before module C runtime")
	}
}

// --- Route parameters codegen ---

func TestCodegenHttpRouteParamsMapRuntime(t *testing.T) {
	// Importing http should emit map runtime (needed for HttpRequest.params)
	out := generate(t, `import "http"
fn handler(): string { return "ok" }
fn main(): void {
	http.route("GET", "/", handler)
}`)
	assertContains(t, out, "DexMap_str_str")
	assertContains(t, out, "dex_map_str_str_new")
}

func TestCodegenHttpRequestParamsField(t *testing.T) {
	// HttpRequest struct typedef should contain a params field of type DexMap_str_str*
	out := generate(t, `import "http"
fn handler(req: http.HttpRequest): http.HttpResponse {
	return http.response(200, "ok", "text/plain")
}
fn main(): void {
	http.route("GET", "/test", handler)
}`)
	assertContains(t, out, "DexMap_str_str* params")
}

func TestCodegenHttpParamsGet(t *testing.T) {
	// req.params.get("id") should generate a dex_map_str_str_get() call
	out := generate(t, `import "http"
fn handler(req: http.HttpRequest): http.HttpResponse {
	let id: string = req.params.get("id")
	return http.response(200, id, "text/plain")
}
fn main(): void {
	http.route("GET", "/users/:id", handler)
}`)
	assertContains(t, out, "dex_map_str_str_get(")
	assertContains(t, out, "req.params")
}

func TestCodegenHttpParamsHas(t *testing.T) {
	out := generate(t, `import "http"
fn handler(req: http.HttpRequest): http.HttpResponse {
	let exists: bool = req.params.has("id")
	return http.response(200, "ok", "text/plain")
}
fn main(): void {
	http.route("GET", "/users/:id", handler)
}`)
	assertContains(t, out, "dex_map_str_str_has(")
}

func TestCodegenHttpParamsSet(t *testing.T) {
	out := generate(t, `import "http"
fn handler(req: http.HttpRequest): http.HttpResponse {
	req.params.set("key", "value")
	return http.response(200, "ok", "text/plain")
}
fn main(): void {
	http.route("GET", "/test", handler)
}`)
	assertContains(t, out, "dex_map_str_str_set(")
}

func TestCodegenHttpMapRuntimeBeforeStructTypedef(t *testing.T) {
	// Map runtime (DEX_MAP_DEFINE macro) must be emitted before Dex_HttpRequest struct typedef.
	// The map runtime contains DEX_MAP_DEFINE(..., str_str, ...) which defines DexMap_str_str.
	out := generate(t, `import "http"
fn handler(req: http.HttpRequest): http.HttpResponse {
	let id: string = req.params.get("id")
	return http.response(200, id, "text/plain")
}
fn main(): void {
	http.route("GET", "/users/:id", handler)
}`)
	// The map macro instantiation defines the DexMap_str_str type
	mapRuntimeIdx := strings.Index(out, "DEX_MAP_DEFINE(DexString*, DexString*, str_str,")
	httpRequestIdx := strings.Index(out, "struct Dex_HttpRequest {")
	if mapRuntimeIdx < 0 || httpRequestIdx < 0 {
		t.Fatal("expected both DEX_MAP_DEFINE for str_str and Dex_HttpRequest in output")
	}
	if mapRuntimeIdx > httpRequestIdx {
		t.Error("map runtime (DEX_MAP_DEFINE) should appear before Dex_HttpRequest struct typedef")
	}
}

func TestCodegenHttpRouteParamPattern(t *testing.T) {
	// Route with :param should still generate dex_route() call
	out := generate(t, `import "http"
fn handler(req: http.HttpRequest): http.HttpResponse {
	return http.response(200, "ok", "text/plain")
}
fn main(): void {
	http.route("GET", "/posts/:id", handler)
}`)
	assertContains(t, out, "dex_route(")
	assertContains(t, out, "/posts/:id")
}

// generateWithGen runs the full pipeline and returns both the C code and the generator
// so that post-generation state (e.g. CompilerFlags()) can be inspected.
func generateWithGen(t *testing.T, source string) (string, *Generator) {
	t.Helper()
	ast.ResetStructTypes()
	ast.ResetDbFillKeys()
	ast.ResetChanTypes()
	ast.ResetTaskTypes()
	ast.ResetWeakTypes()
	ast.ResetStructArrayTypes()
	ast.ResetOptionalTypes()
	ast.ResetRefTypes()
	ast.ResetFuncTypes()
	ast.ResetMapTypes()
	ast.ResetEnumTypes()
	stdlib.RegisterAllModuleTypes()

	tokens, err := lexer.New(source).Tokenize()
	if err != nil {
		t.Fatalf("lexer error: %v", err)
	}

	importPaths := extractCodegenImportPaths(tokens)
	typeNames := stdlib.ModuleTypesForImports(importPaths)

	p := parser.New(tokens)
	for _, name := range typeNames {
		p.AddStructName(name)
	}
	prog, parseErrs := p.Parse()
	if len(parseErrs) > 0 {
		t.Fatalf("parser error: %v", parseErrs[0])
	}
	if checkErrs := checker.New().Check(prog); len(checkErrs) > 0 {
		t.Fatalf("checker error: %v", checkErrs[0])
	}
	gen := New()
	code := gen.Generate(prog)
	return code, gen
}

// --- Struct definition codegen ---

func TestCodegenStructDefinition(t *testing.T) {
	out := generate(t, `struct Point {
    x: int
    y: int
}
fn main(): void {
    let p = Point { x: 1, y: 2 }
}`)
	assertContains(t, out, "typedef struct Dex_Point Dex_Point;")
	assertContains(t, out, "struct Dex_Point {")
	assertContains(t, out, "int x;")
	assertContains(t, out, "int y;")
}

func TestCodegenStructWithStringFields(t *testing.T) {
	out := generate(t, `struct User {
    name: string
    age: int
}
fn main(): void {
    let u = User { name: "Alice", age: 30 }
}`)
	assertContains(t, out, "typedef struct Dex_User Dex_User;")
	assertContains(t, out, "struct Dex_User {")
	assertContains(t, out, "DexString* name;")
	assertContains(t, out, "int age;")
}

// --- Enum definition codegen ---

func TestCodegenEnumDefinition(t *testing.T) {
	out := generate(t, `enum Color {
    Red
    Green
    Blue
}
fn main(): void {
    let c: Color = Color.Red
}`)
	assertContains(t, out, "typedef enum")
	assertContains(t, out, "Dex_Color_Red")
	assertContains(t, out, "Dex_Color_Green")
	assertContains(t, out, "Dex_Color_Blue")
	assertContains(t, out, "} Dex_Color;")
}

func TestCodegenEnumValues(t *testing.T) {
	out := generate(t, `enum Direction {
    North
    South
    East
    West
}
fn main(): void {
    let d: Direction = Direction.South
}`)
	assertContains(t, out, "Dex_Direction_North = 0")
	assertContains(t, out, "Dex_Direction_South = 1")
	assertContains(t, out, "Dex_Direction_East = 2")
	assertContains(t, out, "Dex_Direction_West = 3")
}

func TestCodegenEnumAccess(t *testing.T) {
	out := generate(t, `enum Color {
    Red
    Green
    Blue
}
fn main(): void {
    let c: Color = Color.Green
}`)
	assertContains(t, out, "Dex_Color c = Dex_Color_Green;")
}

// --- For loop codegen ---

func TestCodegenForLoopInitCondPost(t *testing.T) {
	out := generate(t, `fn main(): void {
    for (let i: int = 0; i < 10; i += 1) {
        let x: int = i
    }
}`)
	assertContains(t, out, "for (")
	assertContains(t, out, "int i = 0")
	assertContains(t, out, "i < 10")
	assertContains(t, out, "i += 1")
}

// --- Foreach codegen ---

func TestCodegenForeachValueOnlyCodegen(t *testing.T) {
	out := generate(t, `fn main(): void {
    let a: int[] = [1, 2, 3]
    foreach (a as val) {
        let x: int = val
    }
}`)
	assertContains(t, out, "for (")
	assertContains(t, out, "a->len")
	assertContains(t, out, "a->data[")
}

func TestCodegenForeachIndexValue(t *testing.T) {
	out := generate(t, `fn main(): void {
    let a: int[] = [10, 20, 30]
    foreach (a as i, val) {
        let x: int = i + val
    }
}`)
	assertContains(t, out, "for (")
	assertContains(t, out, "a->data[")
	// Index variable should be declared
	assertContains(t, out, "int i = _foreach_idx_0;")
}

func TestCodegenForeachStringArray(t *testing.T) {
	out := generate(t, `fn main(): void {
    let names: string[] = ["a", "b"]
    foreach (names as name) {
        let x: string = name
    }
}`)
	assertContains(t, out, "for (")
	assertContains(t, out, "names->len")
	assertContains(t, out, "DexString* name = names->data[")
}

// --- Map operations codegen ---

func TestCodegenMapNew(t *testing.T) {
	out := generate(t, `fn main(): void {
    let m: map[string, int] = {}
}`)
	assertContains(t, out, "dex_map_str_int_new()")
}

func TestCodegenMapSetGet(t *testing.T) {
	out := generate(t, `fn main(): void {
    let m: map[string, int] = {}
    m.set("a", 1)
    let v: int = m.get("a")
}`)
	assertContains(t, out, "dex_map_str_int_new()")
	assertContains(t, out, "dex_map_str_int_set(")
	assertContains(t, out, "dex_map_str_int_get(")
}

func TestCodegenMapHasRemove(t *testing.T) {
	out := generate(t, `fn main(): void {
    let m: map[string, int] = {}
    m.set("a", 1)
    let exists: bool = m.has("a")
    m.remove("a")
}`)
	assertContains(t, out, "dex_map_str_int_has(")
	assertContains(t, out, "dex_map_str_int_remove(")
}

func TestCodegenMapClearKeysValues(t *testing.T) {
	out := generate(t, `fn main(): void {
    let m: map[string, int] = {}
    m.set("x", 10)
    let k: string[] = m.keys()
    let v: int[] = m.values()
    m.clear()
}`)
	assertContains(t, out, "dex_map_str_int_keys(")
	assertContains(t, out, "dex_map_str_int_values(")
	assertContains(t, out, "dex_map_str_int_clear(")
}

func TestCodegenMapIntKey(t *testing.T) {
	out := generate(t, `fn main(): void {
    let m: map[int, string] = {}
    m.set(1, "one")
    let v: string = m.get(1)
}`)
	assertContains(t, out, "dex_map_int_str_new()")
	assertContains(t, out, "dex_map_int_str_set(")
	assertContains(t, out, "dex_map_int_str_get(")
}

// --- String concatenation codegen ---

func TestCodegenStringConcatTwo(t *testing.T) {
	out := generate(t, `fn main(): void {
    let s: string = "hello" + " world"
}`)
	assertContains(t, out, "dex_str_concat(")
}

func TestCodegenStringConcatThree(t *testing.T) {
	out := generate(t, `fn main(): void {
    let s: string = "a" + "b" + "c"
}`)
	// For 3+ operands, codegen may use StringBuilder or chained dex_str_concat
	// Either way, it should produce valid string concatenation code
	if !strings.Contains(out, "dex_str_concat(") && !strings.Contains(out, "DexStringBuilder") {
		t.Errorf("expected string concat code (dex_str_concat or DexStringBuilder) in output.\nOutput:\n%s", out)
	}
}

// --- If/else codegen ---

func TestCodegenIfElseDetailed(t *testing.T) {
	out := generate(t, `fn main(): void {
    let x: int = 1
    if (x == 1) {
        let y: int = 2
    } else {
        let y: int = 3
    }
}`)
	assertContains(t, out, "if (")
	assertContains(t, out, "} else {")
	assertContains(t, out, "int y = 2;")
	assertContains(t, out, "int y = 3;")
}

func TestCodegenIfWithoutElse(t *testing.T) {
	out := generate(t, `fn main(): void {
    let x: int = 5
    if (x > 3) {
        let y: int = 10
    }
}`)
	assertContains(t, out, "if (x > 3)")
	assertNotContains(t, out[strings.Index(out, "if (x > 3)"):], "} else {")
}

// --- While loop codegen ---

func TestCodegenWhileDetailed(t *testing.T) {
	out := generate(t, `fn main(): void {
    let i: int = 0
    while (i < 10) {
        i += 1
    }
}`)
	assertContains(t, out, "while (i < 10)")
	assertContains(t, out, "i += 1;")
}

// --- Switch codegen ---

func TestCodegenSwitchInt(t *testing.T) {
	// Switch generates if/else if chain, not C switch
	out := generate(t, `fn main(): void {
    let x: int = 1
    let result: int = 0
    switch (x) {
        case 1: {
            result = 10
        }
        case 2: {
            result = 20
        }
        default: {
            result = -1
        }
    }
}`)
	// Switch compiles to if/else if chain
	assertContains(t, out, "if (")
	assertContains(t, out, "== 1")
	assertContains(t, out, "== 2")
	assertContains(t, out, "} else {")
}

func TestCodegenSwitchString(t *testing.T) {
	out := generate(t, `fn main(): void {
    let s: string = "hello"
    switch (s) {
        case "hello": {
            let x: int = 1
        }
        case "world": {
            let x: int = 2
        }
        default: {
            let x: int = 3
        }
    }
}`)
	assertContains(t, out, `dex_str_eq_lit(_switch_`)
	assertContains(t, out, `"hello", sizeof("hello") - 1)`)
}

func TestCodegenSwitchMultipleValues(t *testing.T) {
	out := generate(t, `fn main(): void {
    let x: int = 2
    switch (x) {
        case 1, 2: {
            let r: int = 10
        }
        default: {
            let r: int = 0
        }
    }
}`)
	// Multiple values in one case use ||
	assertContains(t, out, "||")
}

func TestCodegenSwitchTagTempVar(t *testing.T) {
	out := generate(t, `fn main(): void {
    let x: int = 1
    switch (x) {
        case 1: {
            let r: int = 10
        }
    }
}`)
	// The tag is stored in a temp variable _switch_tag_N
	assertContains(t, out, "_switch_tag_")
}

// --- Match expression codegen ---

func TestCodegenMatchExpr(t *testing.T) {
	out := generate(t, `fn main(): void {
    let x: int = 2
    let result: int = match (x) {
        1 => 10
        2 => 20
        _ => 0
    }
}`)
	// Match compiles to a GCC statement expression
	assertContains(t, out, "_match_")
	assertContains(t, out, "_tag_")
}

// --- Return value codegen ---

func TestCodegenReturnInt(t *testing.T) {
	out := generate(t, `fn add(a: int, b: int): int {
    return a + b
}
fn main(): void {}`)
	assertContains(t, out, "return (a + b);")
}

func TestCodegenReturnString(t *testing.T) {
	out := generate(t, `fn greet(): string {
    return "hello"
}
fn main(): void {}`)
	assertContains(t, out, "DexString* greet(void)")
	// String return involves a retain/temp pattern or direct return
	assertContains(t, out, "return")
}

func TestCodegenReturnVoid(t *testing.T) {
	out := generate(t, `fn doNothing(): void {
    return
}
fn main(): void {}`)
	assertContains(t, out, "void doNothing(void)")
	assertContains(t, out, "return;")
}

// --- CompilerFlags ---

func TestCodegenCompilerFlags(t *testing.T) {
	// A simple program should return base compiler flags
	_, gen := generateWithGen(t, `fn main(): void {}`)
	flags := gen.CompilerFlags()

	// Check base flags are always present
	foundO3 := false
	foundFlto := false
	foundStackProtector := false
	foundFortify := false
	for _, f := range flags {
		if f == "-O3" {
			foundO3 = true
		}
		if f == "-flto" {
			foundFlto = true
		}
		if f == "-fstack-protector-strong" {
			foundStackProtector = true
		}
		if f == "-D_FORTIFY_SOURCE=2" {
			foundFortify = true
		}
	}
	if !foundO3 {
		t.Error("expected -O3 in compiler flags")
	}
	if !foundFlto {
		t.Error("expected -flto in compiler flags")
	}
	if !foundStackProtector {
		t.Error("expected -fstack-protector-strong in compiler flags")
	}
	if !foundFortify {
		t.Error("expected -D_FORTIFY_SOURCE=2 in compiler flags")
	}
}

func TestCodegenCompilerFlagsNoPthread(t *testing.T) {
	// A program without concurrency should NOT have -pthread
	_, gen := generateWithGen(t, `fn main(): void {
    let x: int = 42
}`)
	flags := gen.CompilerFlags()
	for _, f := range flags {
		if f == "-pthread" {
			t.Error("did not expect -pthread for a non-concurrent program")
		}
	}
}

func TestCodegenCompilerFlagsHttp(t *testing.T) {
	// HTTP module should add -pthread and -lcurl
	_, gen := generateWithGen(t, `import "http"
fn handler(): string { return "ok" }
fn main(): void {
    http.route("GET", "/", handler)
    http.listen(8080)
}`)
	flags := gen.CompilerFlags()
	foundPthread := false
	foundLcurl := false
	for _, f := range flags {
		if f == "-pthread" {
			foundPthread = true
		}
		if f == "-lcurl" {
			foundLcurl = true
		}
	}
	if !foundPthread {
		t.Error("expected -pthread in compiler flags for http module")
	}
	if !foundLcurl {
		t.Error("expected -lcurl in compiler flags for http module")
	}
}

func TestCodegenCompilerFlagsMath(t *testing.T) {
	// Math module should add -lm
	_, gen := generateWithGen(t, `import "math"
fn main(): void {
    let v: double = math.sqrt(4.0)
}`)
	flags := gen.CompilerFlags()
	foundLm := false
	for _, f := range flags {
		if f == "-lm" {
			foundLm = true
		}
	}
	if !foundLm {
		t.Error("expected -lm in compiler flags for math module")
	}
}

// --- Additional cType coverage ---

func TestCTypeChar(t *testing.T) {
	g := New()
	got := g.cType(ast.TypeChar)
	if got != "unsigned char" {
		t.Errorf("cType(TypeChar) = %q, want %q", got, "unsigned char")
	}
}

func TestCTypeArrayChar(t *testing.T) {
	g := New()
	got := g.cType(ast.TypeArrayChar)
	if got != "DexArrayChar*" {
		t.Errorf("cType(TypeArrayChar) = %q, want %q", got, "DexArrayChar*")
	}
}

func TestCTypeStringBuilder(t *testing.T) {
	g := New()
	got := g.cType(ast.TypeStringBuilder)
	if got != "DexStringBuilder*" {
		t.Errorf("cType(TypeStringBuilder) = %q, want %q", got, "DexStringBuilder*")
	}
}

func TestCTypeMutex(t *testing.T) {
	g := New()
	got := g.cType(ast.TypeMutex)
	if got != "pthread_mutex_t" {
		t.Errorf("cType(TypeMutex) = %q, want %q", got, "pthread_mutex_t")
	}
}

func TestCTypeEnum(t *testing.T) {
	ast.ResetEnumTypes()
	enumType := ast.RegisterEnumType(ast.EnumDef{Name: "Status", Variants: []string{"Active", "Inactive"}})
	g := New()
	got := g.cType(enumType)
	if got != "Dex_Status" {
		t.Errorf("cType(enum Status) = %q, want %q", got, "Dex_Status")
	}
}

func TestCTypeMap(t *testing.T) {
	ast.ResetMapTypes()
	mapType := ast.MapTypeOf(ast.TypeString, ast.TypeInt)
	g := New()
	got := g.cType(mapType)
	if got != "DexMap_str_int*" {
		t.Errorf("cType(map[string,int]) = %q, want %q", got, "DexMap_str_int*")
	}
}

// --- Struct typedef ordering ---

func TestCodegenStructTypedefBeforeFunctions(t *testing.T) {
	out := generate(t, `struct Point {
    x: int
    y: int
}
fn main(): void {
    let p = Point { x: 1, y: 2 }
}`)
	typedefIdx := strings.Index(out, "struct Dex_Point {")
	mainIdx := strings.Index(out, "int main(")
	if typedefIdx < 0 || mainIdx < 0 {
		t.Fatal("expected both struct typedef and main function in output")
	}
	if typedefIdx > mainIdx {
		t.Error("struct typedef should appear before main function")
	}
}

// --- Enum typedef ordering ---

func TestCodegenEnumTypedefBeforeFunctions(t *testing.T) {
	out := generate(t, `enum Color {
    Red
    Green
    Blue
}
fn main(): void {
    let c: Color = Color.Red
}`)
	typedefIdx := strings.Index(out, "} Dex_Color;")
	mainIdx := strings.Index(out, "int main(")
	if typedefIdx < 0 || mainIdx < 0 {
		t.Fatal("expected both enum typedef and main function in output")
	}
	if typedefIdx > mainIdx {
		t.Error("enum typedef should appear before main function")
	}
}

// --- Const let codegen ---

func TestCodegenConstLet(t *testing.T) {
	out := generate(t, `fn main(): void {
    const PI: double = 3.14159
}`)
	assertContains(t, out, "const double PI = 3.14159;")
}

// --- Map len codegen ---

func TestCodegenMapLen(t *testing.T) {
	out := generate(t, `fn main(): void {
    let m: map[string, int] = {}
    m.set("a", 1)
    let n: int = m.len()
}`)
	assertContains(t, out, "dex_map_str_int_len(")
}

// --- Map bracket syntax codegen ---

func TestCodegenMapBracketAssign(t *testing.T) {
	out := generate(t, `fn main(): void {
    let m: map[string, int] = {}
    m["key"] = 42
}`)
	assertContains(t, out, "dex_map_str_int_set(")
}

// --- Logical operators codegen ---

func TestCodegenLogicalAnd(t *testing.T) {
	out := generate(t, `fn main(): bool {
    return true && false
}`)
	assertContains(t, out, "(true && false)")
}

func TestCodegenLogicalOr(t *testing.T) {
	out := generate(t, `fn main(): bool {
    return true || false
}`)
	assertContains(t, out, "(true || false)")
}

// --- Comparison operators codegen ---

func TestCodegenLessThanEqual(t *testing.T) {
	out := generate(t, `fn main(): bool {
    return 1 <= 2
}`)
	assertContains(t, out, "(1 <= 2)")
}

func TestCodegenGreaterThanEqual(t *testing.T) {
	out := generate(t, `fn main(): bool {
    return 3 >= 2
}`)
	assertContains(t, out, "(3 >= 2)")
}

func TestCodegenNonOptionalHandleReturnRequired(t *testing.T) {
	out := generate(t, `external module cio {
    include "<stdio.h>"
    type File closed by "fclose"
    fn open(path: string, mode: string): File = "fopen"
    fn tryOpen(path: string, mode: string): File? = "fopen"
}

fn main(): void {
    let f: File = cio.open("a", "r")
    let g: File? = cio.tryOpen("b", "r")
}`)
	assertContains(t, out, `dex_handle_require(dex_handle_new(fopen(`)
	assertContains(t, out, `"cio.open")`)
	assertNotContains(t, out, `"cio.tryOpen")`)
}

func TestCodegenIntDivisionGoSemantics(t *testing.T) {
	out := generate(t, `import "num"

fn main(): void {
    let a: int = 7
    let b: long = 3
    let c = b % b
    let d: int = 9
    d %= a
    let e: double = 2.0
    let n: int = num.toInt(e)
}`)
	assertContains(t, out, "dex_mod_long(b, b)")
	assertContains(t, out, "d = dex_mod_int(d, a);")
	assertContains(t, out, "dex_double_to_int(e)")
}

// A double literal reaches C as a double: Go's %g wrote 3.0 as 3, an int in
// C, so 3.0 / 2.0 with no call around the divisor divided as ints.
func TestCDoubleIsAlwaysADouble(t *testing.T) {
	for v, want := range map[float64]string{
		3:                      "3.0",
		-0.5:                   "-0.5",
		0.1:                    "0.1",
		1e21:                   "1e+21",
		5e-324:                 "5e-324",
		0.30000000000000004:    "0.30000000000000004",
		1.7976931348623157e308: "1.7976931348623157e+308",
	} {
		if got := cDouble(v); got != want {
			t.Errorf("cDouble(%v) = %q, want %q", v, got, want)
		}
	}
	if got := cDouble(math.Inf(1)); got != "__builtin_inf()" {
		t.Errorf("+Inf = %q", got)
	}
	if got := cDouble(math.NaN()); got != `__builtin_nan("")` {
		t.Errorf("NaN = %q", got)
	}
}

// Double division follows IEEE 754: no divisor check, plain / and /=. An
// integer divisor keeps its check.
func TestDoubleDivisionIsUnchecked(t *testing.T) {
	out := generate(t, `fn main(): void {
		let a: double = 1.0
		let b: double = a / 0.0
		a /= b
		let i: int = 6
		let j: int = i / 2
	}`)
	assertNotContains(t, out, "dex_check_nonzero_double")
	assertContains(t, out, "(a / 0.0)")
	assertContains(t, out, "a /= b")
	assertContains(t, out, "dex_div_int(")
}

// Printing a double gives the text interpolation gives: the shortest that
// reads back as the same double, not %f's six places.
func TestPrintedDoubleIsItsShortestText(t *testing.T) {
	out := generate(t, `import "fmt"
	fn main(): void {
		let d: double = 0.5
		fmt.println(d)
		fmt.print(d)
		fmt.println([d])
	}`)
	assertContains(t, out, "dex_print_double(d, 1)")
	assertContains(t, out, "dex_print_double(d, 0)")
	assertNotContains(t, out, `printf("%f`)
}
