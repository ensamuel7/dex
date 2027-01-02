package format

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ensamuel7/dex/lexer"
)

func format(t *testing.T, src string) string {
	t.Helper()
	out, err := Source(src, "test.dx")
	if err != nil {
		t.Fatalf("Source(%q): %v", src, err)
	}
	return out
}

func TestCanonicalShape(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "indent and spacing are normalised",
			in:   "fn add(a:int,b:int):int{\n  return a+b\n}\n",
			want: "fn add(a: int, b: int): int {\n    return a + b\n}\n",
		},
		{
			// After fn or a dot a word keyword is a method's name, laid out as
			// one: not `fn default (` or `t.if ()`, and its body not run together.
			name: "a keyword-named method is spaced as a name",
			in: "struct T {\n    fn default(v: string): &T {\n        return self\n    }\n\n" +
				"    fn if(): bool {\n        return true\n    }\n}\n\n" +
				"fn main(): void {\n    let t = T {}\n    t.string(\"a\").default(\"x\")\n    let b = t.if()\n}\n",
			want: "struct T {\n    fn default(v: string): &T {\n        return self\n    }\n\n" +
				"    fn if(): bool {\n        return true\n    }\n}\n\n" +
				"fn main(): void {\n    let t = T {}\n    t.string(\"a\").default(\"x\")\n    let b = t.if()\n}\n",
		},
		{
			// Only the raw string's first line shares the line with the const, so
			// it is not pushed to the next one for the width of the whole query.
			name: "a multi-line raw string stays after its =",
			in: "const Q: string = `\n    SELECT aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n    FROM t`\n\n" +
				"fn f(): string {\n    return `\n        SELECT 1` + \" AS one\"\n}\n",
			want: "const Q: string = `\n    SELECT aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n    FROM t`\n\n" +
				"fn f(): string {\n    return `\n        SELECT 1` + \" AS one\"\n}\n",
		},
		{
			name: "a query joined to its fragments stays as written",
			in:   "const Q: string = `\n    SELECT count(*) FROM chargers c WHERE c.org_id = :org AND c.deleted_at IS NULL AND ` + ANSWERING + ` AND ` + PRICED + `\n    ORDER BY 1`\n",
			want: "const Q: string = `\n    SELECT count(*) FROM chargers c WHERE c.org_id = :org AND c.deleted_at IS NULL AND ` + ANSWERING + ` AND ` + PRICED + `\n    ORDER BY 1`\n",
		},
		{
			name: "a statement broken for no reason is joined",
			in:   "fn f(): int {\n    return 1 +\n        2 +\n        3\n}\n",
			want: "fn f(): int {\n    return 1 + 2 + 3\n}\n",
		},
		{
			name: "a call too wide for the line breaks one argument per line",
			in: "fn f() {\n    send(aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa, bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb, " +
				"cccccccccccccccccccccccccccccccc, dddddddddddddddddddddddd)\n}\n",
			want: "fn f() {\n" +
				"    send(\n" +
				"        aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa,\n" +
				"        bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb,\n" +
				"        cccccccccccccccccccccccccccccccc,\n" +
				"        dddddddddddddddddddddddd\n" +
				"    )\n}\n",
		},
		{
			// The comment used to end the statement's segment, so each half was
			// printed flat on its own: `P { a: 1,` / comment / `b: 2 }`.
			name: "a comment inside a literal keeps the literal expanded around it",
			in:   "fn f(): P {\n    return P {\n        a: 1, // first\n        // why b\n        b: 2\n    }\n}\n",
			want: "fn f(): P {\n    return P {\n        a: 1, // first\n        // why b\n        b: 2\n    }\n}\n",
		},
		{
			name: "a comment between call arguments keeps one argument per line",
			in:   "fn f() {\n    g(1, // one\n    2)\n}\n",
			want: "fn f() {\n    g(\n        1, // one\n        2\n    )\n}\n",
		},
		{
			name: "a comment in a lambda body inside a call is still a statement's",
			in:   "fn f() {\n    g(fn(): void {\n        // note\n        h()\n    })\n}\n",
			want: "fn f() {\n    g(fn(): void {\n        // note\n        h()\n    })\n}\n",
		},
		{
			name: "a struct literal is spaced, and expands when it has to",
			in:   "fn f(): Point {\n    return Point{x:1,y:2}\n}\n",
			want: "fn f(): Point {\n    return Point { x: 1, y: 2 }\n}\n",
		},
		{
			name: "runs of blank lines collapse to one",
			in:   "fn f() {\n    let a: int = 1\n\n\n\n    let b: int = 2\n}\n",
			want: "fn f() {\n    let a: int = 1\n\n    let b: int = 2\n}\n",
		},
		{
			name: "a blank line is added between declarations",
			in:   "fn a() {\n}\nfn b() {\n}\n",
			want: "fn a() {}\n\nfn b() {}\n",
		},
		{
			name: "a blank line is added after the imports",
			in:   "import \"str\"\nimport \"math\"\nfn f() {}\n",
			want: "import \"str\"\nimport \"math\"\n\nfn f() {}\n",
		},
		{
			name: "else and catch stay with the brace they follow",
			in:   "fn f() {\n    if (a) {\n        g()\n    }\n    else {\n        h()\n    }\n}\n",
			want: "fn f() {\n    if (a) {\n        g()\n    } else {\n        h()\n    }\n}\n",
		},
		{
			name: "a trailing comment stays on its line and an own-line comment keeps its indent",
			in:   "fn f() {\n        // why\n    let a: int = 1   // how many\n}\n",
			want: "fn f() {\n    // why\n    let a: int = 1 // how many\n}\n",
		},
		{
			name: "a type argument list is not a comparison",
			in:   "fn f() {\n    let b: Box<int> = Box<int>{value:1}\n}\n",
			want: "fn f() {\n    let b: Box<int> = Box<int> { value: 1 }\n}\n",
		},
		{
			name: "a type argument list before throws is not a comparison",
			in:   "fn f(): relation.Many<Post> throws Exception {\n    return x\n}\n",
			want: "fn f(): relation.Many<Post> throws Exception {\n    return x\n}\n",
		},
		{
			name: "a comparison is not a type argument list",
			in:   "fn f(): bool {\n    return a<b\n}\n",
			want: "fn f(): bool {\n    return a < b\n}\n",
		},
		{
			name: "a lambda body is a block, not a literal",
			in:   "fn f() {\n    let g: fn = fn(x: int): int { return x * 2 }\n}\n",
			want: "fn f() {\n    let g: fn = fn(x: int): int {\n        return x * 2\n    }\n}\n",
		},
		{
			name: "a prefix operator binds to its operand",
			in:   "fn f(): int {\n    return - x + ! flag\n}\n",
			want: "fn f(): int {\n    return -x + !flag\n}\n",
		},
		{
			name: "an interpolated string is rebuilt as written",
			in:   "fn f(): string {\n    return \"a ${ x.name } b ${ n } c\"\n}\n",
			want: "fn f(): string {\n    return \"a ${x.name} b ${n} c\"\n}\n",
		},
		{
			name: "an assignment keeps its right-hand side on the line when a group can open",
			in: "fn f() {\n    let encoded: string = json.encode({alpha: 1, beta: 2, gamma: 3, " +
				"delta: 4, epsilon: 5, zeta: 6, eta: 7, theta: 8, iota: 9})\n}\n",
			want: "fn f() {\n" +
				"    let encoded: string = json.encode({\n" +
				"        alpha: 1,\n" +
				"        beta: 2,\n" +
				"        gamma: 3,\n" +
				"        delta: 4,\n" +
				"        epsilon: 5,\n" +
				"        zeta: 6,\n" +
				"        eta: 7,\n" +
				"        theta: 8,\n" +
				"        iota: 9\n" +
				"    })\n}\n",
		},
		{
			name: "a condition too wide opens its brackets",
			in: "fn f() {\n    if (someLongConditionName == 1 && anotherLongConditionName == 2 && " +
				"aThirdLongConditionNameWithExtraPaddingHere == 3) {\n        g()\n    }\n}\n",
			want: "fn f() {\n" +
				"    if (\n" +
				"        someLongConditionName == 1 && anotherLongConditionName == 2 && aThirdLongConditionNameWithExtraPaddingHere == 3\n" +
				"    ) {\n" +
				"        g()\n" +
				"    }\n}\n",
		},
		{
			name: "operands line up with each other when even that is too wide",
			in: "fn f() {\n    if (someLongConditionName == 1 && anotherLongConditionName == 2 && " +
				"aThirdLongConditionNameWithExtraPaddingHere == 3 && fourthConditionName == 4) {\n        g()\n    }\n}\n",
			want: "fn f() {\n" +
				"    if (\n" +
				"        someLongConditionName == 1 &&\n" +
				"        anotherLongConditionName == 2 &&\n" +
				"        aThirdLongConditionNameWithExtraPaddingHere == 3 &&\n" +
				"        fourthConditionName == 4\n" +
				"    ) {\n" +
				"        g()\n" +
				"    }\n}\n",
		},
		{
			name: "an assignment with no group to open breaks after the operator",
			in: "fn f() {\n    let value: int = someName * otherName + thirdName * fourthName - " +
				"fifthName * sixthName + seventhNameWithEvenMorePaddingX\n}\n",
			want: "fn f() {\n" +
				"    let value: int =\n" +
				"        someName * otherName + thirdName * fourthName - fifthName * sixthName + seventhNameWithEvenMorePaddingX\n" +
				"}\n",
		},
		{
			name: "a field tag survives untouched",
			in:   "struct Row {\n    name: string `db:\"COALESCE(f.name, '')\"`\n}\n",
			want: "struct Row {\n    name: string `db:\"COALESCE(f.name, '')\"`\n}\n",
		},
		{
			name: "an annotation keeps the declaration under it",
			in:   "#[allow(unused)]\nfn f() {}\n",
			want: "#[allow(unused)]\nfn f() {}\n",
		},
		{
			name: "trailing whitespace and a missing final newline are fixed",
			in:   "fn f() {   \n    g()\t\n}",
			want: "fn f() {\n    g()\n}\n",
		},
		{
			name: "a slice's colon binds tight",
			in:   "let a: int[] = n[1 : 4]\nlet b: int[] = n[ : 3]\nlet c: int[] = n[i + 1 :]\n",
			want: "let a: int[] = n[1:4]\nlet b: int[] = n[:3]\nlet c: int[] = n[i + 1:]\n",
		},
		{
			name: "a literal's colon inside an index keeps its space",
			in:   "let v: int = m[{a:1}.len()]\n",
			want: "let v: int = m[{ a: 1 }.len()]\n",
		},
		{
			name: "struct fields on one line get a line each",
			in:   "struct P { x: int  y: int? }\n",
			want: "struct P {\n    x: int\n    y: int?\n}\n",
		},
		{
			name: "enum variants and interface methods on one line get a line each",
			in:   "enum E { A B(v: long) C }\n\ninterface I { fn a(): int fn b(): int }\n",
			want: "enum E {\n    A\n    B(v: long)\n    C\n}\n\ninterface I {\n    fn a(): int\n    fn b(): int\n}\n",
		},
		{
			name: "a comment after an opening brace keeps the block indented",
			in:   "fn f(): int {   // returned\nlet p = 1\nif (p > 0) { // c\ny()\n}\nreturn p\n}\n",
			want: "fn f(): int { // returned\n    let p = 1\n    if (p > 0) { // c\n        y()\n    }\n\n    return p\n}\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := format(t, tc.in)
			if got != tc.want {
				t.Errorf("formatting\n%s\ngave\n%s\nwant\n%s", tc.in, got, tc.want)
			}
			if again := format(t, got); again != got {
				t.Errorf("not idempotent: second pass gave\n%s", again)
			}
		})
	}
}

// TestEmptyAndCommentOnly covers the two files that have no declarations in them
// at all, which is where an off-by-one in the trailing newline would show up.
func TestEmptyAndCommentOnly(t *testing.T) {
	if got := format(t, ""); got != "" {
		t.Errorf("empty file became %q", got)
	}
	if got := format(t, "// just a note\n"); got != "// just a note\n" {
		t.Errorf("comment-only file became %q", got)
	}
	if got := format(t, "\n\n\n"); got != "" {
		t.Errorf("blank file became %q", got)
	}
}

// TestKeepsEveryEscape writes back each escape the lexer accepts. A raw
// carriage return lexes to the same value, so Source's own check passes without
// this, and the file is left holding a byte line-ending conversion strips.
func TestKeepsEveryEscape(t *testing.T) {
	src := "fn f(): void {\n    let s: string = \"q\\\" b\\\\ n\\n t\\t r\\r\"\n    let c: char = '\\r'\n}\n"
	if got := format(t, src); got != src {
		t.Errorf("escapes changed:\n got %q\nwant %q", got, src)
	}
}

func TestKeepsHowAnEscapeIsSpelled(t *testing.T) {
	src := "fn f(n: int): void {\n" +
		"    let a: string = \"\\u{e9} \\u{1F600} \\x1f \\0 \\xE9\"\n" +
		"    let b: string = \"\\u{e9}${n}\\x1b[0m${n}\\0\"\n" +
		"    let c: char = '\\x1f'\n" +
		"    let d: char = '\\0'\n" +
		"}\n"
	if got := format(t, src); got != src {
		t.Errorf("escapes changed:\n got %q\nwant %q", got, src)
	}
	raw := "fn f(): void {\n    let s: string = \"a\tb\rc \\u{e9}\"\n}\n"
	want := "fn f(): void {\n    let s: string = \"a\\tb\\rc \\u{e9}\"\n}\n"
	if got := format(t, raw); got != want {
		t.Errorf("raw controls:\n got %q\nwant %q", got, want)
	}
}

func TestKeepsHowANumberIsSpelled(t *testing.T) {
	src := "fn f(): void {\n" +
		"    let a: int = 1_000_000\n" +
		"    let b: double = 2.5E-3 + 1e21 + 6.02e+2_3\n" +
		"}\n"
	if got := format(t, src); got != src {
		t.Errorf("numbers changed:\n got %q\nwant %q", got, src)
	}
}

// TestRefusesWhatItCannotLex is the contract the CLI depends on: an error means
// the caller leaves the file alone.
func TestRefusesWhatItCannotLex(t *testing.T) {
	if _, err := Source("fn f() { let s: string = \"unterminated }\n", "bad.dx"); err == nil {
		t.Fatal("expected an error for a file that does not lex")
	}
}

// TestCorpus formats every example in the repository and checks the two
// properties that matter for running this over a codebase unattended: the token
// stream is unchanged — Source itself verifies that — and formatting twice is
// the same as formatting once.
func TestCorpus(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "examples", "*.dx"))
	if err != nil || len(files) == 0 {
		t.Skipf("no examples to format (%v)", err)
	}

	for _, file := range files {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		once, err := Source(string(src), file)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(file), err)
			continue
		}
		twice, err := Source(once, file)
		if err != nil {
			t.Errorf("%s: second pass: %v", filepath.Base(file), err)
			continue
		}
		if once != twice {
			t.Errorf("%s: formatting is not idempotent", filepath.Base(file))
		}
		for i, line := range strings.Split(once, "\n") {
			if strings.TrimRight(line, " \t") != line {
				t.Errorf("%s:%d: trailing whitespace", filepath.Base(file), i+1)
			}
		}
	}
}

// A declaration too wide for one line breaks after the `=` rather than
// spreading a short argument list one-per-line. preferGroup counted any
// multi-argument call as a group worth opening, which turned a two-argument
// call into five lines while the line above it was still the long one.
func TestLongDeclarationBreaksAtAssign(t *testing.T) {
	in := "fn main(): void {\n" +
		"    let certsApi: certificationController.CertificationController = certificationController.newCertificationController(conn, brand)\n" +
		"}\n"
	want := "fn main(): void {\n" +
		"    let certsApi: certificationController.CertificationController =\n" +
		"        certificationController.newCertificationController(conn, brand)\n" +
		"}\n"
	if got := format(t, in); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A sole object literal or lambda still hugs its brackets, which is the case
// preferGroup exists for.
func TestHuggedArgumentStillOpensTheGroup(t *testing.T) {
	in := "fn main(): void {\n" +
		"    let obj: string = json.encode({ message: \"a fairly long message value here to push it over\" })\n" +
		"}\n"
	got := format(t, in)
	if !strings.Contains(got, "json.encode({") {
		t.Errorf("hugged group was not kept on the line:\n%s", got)
	}
}

func TestBlankLineAfterAStatementBlock(t *testing.T) {
	in := `fn getDriver(req: Request): Response {
    let ctx: Ctx = open(req)
    if (ctx.rejected) {
        return denied(ctx)
    }
    if (withheld(ctx)) {
        return unavailable(ctx)
    }
    let home: bool = ctx.home
    let purses: int[] = []
    if (home) {
        purses = owned(ctx)
    } else {
        purses = []
    }
    switch (ctx.kind) {
        case 0: {
            return none()
        }
        default: {
            purses.push(1)
        }
    }
    let doubled: int[] = purses.map(fn(x: int): int {
        return x * 2
    })
    return okFor(ctx, doubled)
}
`
	want := `fn getDriver(req: Request): Response {
    let ctx: Ctx = open(req)
    if (ctx.rejected) {
        return denied(ctx)
    }

    if (withheld(ctx)) {
        return unavailable(ctx)
    }

    let home: bool = ctx.home
    let purses: int[] = []
    if (home) {
        purses = owned(ctx)
    } else {
        purses = []
    }

    switch (ctx.kind) {
        case 0: {
            return none()
        }
        default: {
            purses.push(1)
        }
    }

    let doubled: int[] = purses.map(fn(x: int): int {
        return x * 2
    })
    return okFor(ctx, doubled)
}
`
	if got := format(t, in); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := format(t, want); got != want {
		t.Errorf("not idempotent:\n%s", got)
	}
}

// assertFormats checks in formats to exactly want, and that want is a fixed
// point: formatting it again changes nothing.
func assertFormats(t *testing.T, in, want string) {
	t.Helper()
	if got := format(t, in); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if again := format(t, want); again != want {
		t.Errorf("not idempotent; formatting the result again gave:\n%s", again)
	}
}

// A method chain that does not fit breaks at its dots, one link per line,
// rather than inside the first call's parentheses. Written one link per line or
// all on one, it comes out the same: the layout is a function of the code.
func TestLongChainBreaksAtItsDots(t *testing.T) {
	want := `fn main(): void {
    let byAuthor: q.Query = q.from("books")
        .columns(["title"])
        .where(q.col("author_name").eq(q.param("who")))
        .build(LITE)
    let reprint: q.Insert = q.insertInto("books")
        .columns(["title", "author_name", "pages"])
        .values([q.text("Dune"), q.text("Herbert"), q.integer(896)])
        .onConflict(["title"])
        .doUpdate(["pages"])
    let short: q.Select = q.from("t").limit(1)
}
`
	asWritten := `fn main(): void {
    let byAuthor: q.Query = q.from("books")
        .columns(["title"])
        .where(q.col("author_name").eq(q.param("who")))
        .build(LITE)
    let reprint: q.Insert = q.insertInto("books")
        .columns(["title", "author_name", "pages"])
        .values([q.text("Dune"), q.text("Herbert"), q.integer(896)])
        .onConflict(["title"])
        .doUpdate(["pages"])
    let short: q.Select = q.from("t")
        .limit(1)
}
`
	oneLine := `fn main(): void {
    let byAuthor: q.Query = q.from("books").columns(["title"]).where(q.col("author_name").eq(q.param("who"))).build(LITE)
    let reprint: q.Insert = q.insertInto("books").columns(["title", "author_name", "pages"]).values([q.text("Dune"), q.text("Herbert"), q.integer(896)]).onConflict(["title"]).doUpdate(["pages"])
    let short: q.Select = q.from("t").limit(1)
}
`
	assertFormats(t, asWritten, want)
	assertFormats(t, oneLine, want)
}

// Two links are enough: a two-link builder chain reads better one per line too.
func TestTwoLinkChainBreaksAtItsDots(t *testing.T) {
	in := `fn main(): void {
    let req: Request = client.request("GET", "https://api.example.com/v1/books").header("Authorization", bearer).timeout(30000)
}
`
	want := `fn main(): void {
    let req: Request = client.request("GET", "https://api.example.com/v1/books")
        .header("Authorization", bearer)
        .timeout(30000)
}
`
	assertFormats(t, in, want)
}

// A chain starting from a bare call keeps that call as its head, and so does a
// statement that is not an assignment.
func TestBareCallHeadStaysOnTheLine(t *testing.T) {
	in := `fn main(): void {
    return build().where(q.col("author_name").eq(q.param("who"))).orderBy("title", "published_on", "pages").limit(pageSize)
}
`
	want := `fn main(): void {
    return build()
        .where(q.col("author_name").eq(q.param("who")))
        .orderBy("title", "published_on", "pages")
        .limit(pageSize)
}
`
	assertFormats(t, in, want)
}

// A link too wide for its own line opens its argument under the link, by the
// same rules as any other segment.
func TestLongLinkOpensItsOwnArgument(t *testing.T) {
	in := `fn main(): void {
    let reprint: q.Insert = q.insertInto("books").values([q.text("Dune: the original and still the best of them"), q.text("Frank Patrick Herbert"), q.integer(896)]).onConflict(["title"])
}
`
	want := `fn main(): void {
    let reprint: q.Insert = q.insertInto("books")
        .values([
            q.text("Dune: the original and still the best of them"),
            q.text("Frank Patrick Herbert"),
            q.integer(896)
        ])
        .onConflict(["title"])
}
`
	assertFormats(t, in, want)
}

// Inside an expanded argument list the links step in from their head. Indented
// at the argument's own column they would read as further arguments.
func TestChainInsideAnArgumentIndentsFromItsHead(t *testing.T) {
	in := `fn main(): void {
    run(conn, q.from("books").columns(["title", "author_name", "pages"]).where(q.col("author_name").eq(q.param("who"))).build(LITE), args)
}
`
	want := `fn main(): void {
    run(
        conn,
        q.from("books")
            .columns(["title", "author_name", "pages"])
            .where(q.col("author_name").eq(q.param("who")))
            .build(LITE),
        args
    )
}
`
	assertFormats(t, in, want)
}

// One link is not a chain: the line opens a group as before. A module
// qualifier and a field access are not links either.
func TestOneLinkIsNotAChain(t *testing.T) {
	in := `fn main(): void {
    let rows: Row[] = self.store.queryAll("SELECT title, author_name, pages FROM books WHERE pages > 300").filter(longEnough, alsoPinned)
}
`
	got := format(t, in)
	if strings.Contains(got, "\n        .filter(") {
		t.Errorf("a single link was broken at its dot:\n%s", got)
	}
	if again := format(t, got); again != got {
		t.Errorf("not idempotent:\n%s", again)
	}
}

// A comment between two links used to end the statement: the chain before it
// collapsed onto one line and the links after it lost their indent, printed as
// if `.withRouting(..)` began a statement of its own.
func TestCommentsInsideAChainKeepItsIndent(t *testing.T) {
	cases := []struct{ name, src string }{
		{"before the first link", `fn main(): void {
    let b: Builder = app.configure()
        // the config goes first
        .withConfig([one])
        .withRouting([two])
}
`},
		{"between links", `fn main(): void {
    let b: Builder = app.configure()
        .withConfig([one])
        // left off on purpose
        // .withMiddleware([timing])
        .withRouting([two])
}
`},
		{"after the last link", `fn main(): void {
    let b: Builder = app.configure()
        // config
        .withConfig([one])
        .withRouting([two]) // the last one
    // then run it
    run(b)
}
`},
		{"trailing comment on a link", `fn main(): void {
    let b: Builder = app.configure() // starts empty
        .withConfig([one]) // then config
        .withRouting([two])
}
`},
		{"a single link with a comment", `fn main(): void {
    let b: Builder = app.configure()
        // .withConfig([one])
        .withRouting([two])
}
`},
		{"a bare statement chain", `fn main(): void {
    build()
        .where(x)
        // .limit(1)
        .run()
}
`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { assertFormats(t, c.src, c.src) })
	}
}

// The comment and the links after it take the chain's indent even when the
// author wrote them at the statement's.
func TestCommentInAChainIsReindented(t *testing.T) {
	in := `fn main(): void {
    let b: Builder = app.configure().withConfig([one])
    // left off
    .withRouting([two])
}
`
	want := `fn main(): void {
    let b: Builder = app.configure()
        .withConfig([one])
        // left off
        .withRouting([two])
}
`
	assertFormats(t, in, want)
}

// A chain of three or more calls is broken one call per line even when it
// fits, whether written on one line or already broken.
func TestThreeCallChainAlwaysBreaks(t *testing.T) {
	want := `fn detach(userId: int, roleId: int, teamId: int): void {
    query.table("role_user")
        .where("user_id", userId)
        .where("role_id", roleId)
        .where("team_id", teamId)
        .delete()
    let found: Task[] = Task.inTeam(teamId)
        .where("title ilike", pattern)
        .get()
    total = rows()
        .where("done", true)
        .count()
    return build()
        .limit(5)
        .get()
}
`
	oneLine := `fn detach(userId: int, roleId: int, teamId: int): void {
    query.table("role_user").where("user_id", userId).where("role_id", roleId).where("team_id", teamId).delete()
    let found: Task[] = Task.inTeam(teamId).where("title ilike", pattern).get()
    total = rows().where("done", true).count()
    return build().limit(5).get()
}
`
	assertFormats(t, oneLine, want)
	assertFormats(t, want, want)
}

// Two calls are not enough, and a property is not a call: neither the head
// `self.rows` nor `.len` counts.
func TestTwoCallChainStaysJoined(t *testing.T) {
	src := `fn main(): void {
    let board: Board = Board.where("id", id).firstOrFail()
    let n: int = self.rows.where("done", true).get().len
    str.fromInt(x).padStart(2, "0")
}
`
	assertFormats(t, src, src)
	broken := `fn main(): void {
    let board: Board = Board.where("id", id)
        .firstOrFail()
    let n: int = self.rows.where("done", true)
        .get().len
    str.fromInt(x)
        .padStart(2, "0")
}
`
	assertFormats(t, broken, src)
}

// The exceptions: a chain that is not the whole value of its statement — an
// argument, a struct literal's field, behind a `!` or an operator — and one
// whose calls after the head take no arguments are laid out by width alone.
func TestChainExceptionsStayJoined(t *testing.T) {
	src := `fn main(): void {
    table.foreignId("team_id").constrained().cascadeOnDelete()
    let key: string = s.trim().toLower().upper()
    send(conn, DB.table("role_user").where("role_id", id).exists())
    let p: Page = Page { rows: notes().where("id", 1).orderBy("id").get(), total: 3 }
    return !value.asString().trim().isEmpty()
}

fn f(): bool {
    return rows().where("a", 1).count() == 0 && open
}
`
	assertFormats(t, src, src)
}

// The chain's arguments are left alone even when they hold chains of their
// own: only the statement's own chain is broken.
func TestNestedChainOnlyOuterBreaks(t *testing.T) {
	in := `fn main(): void {
    let read: q.Select = q.from("cache").where(q.col("key").eq(q.text(key)).and(q.col("ttl").gt(now))).limit(1)
}
`
	want := `fn main(): void {
    let read: q.Select = q.from("cache")
        .where(q.col("key").eq(q.text(key)).and(q.col("ttl").gt(now)))
        .limit(1)
}
`
	assertFormats(t, in, want)
}

// A statement whose chain carries a lambda with a body is laid out as before:
// the body's own lines are what break it.
func TestChainWithLambdaBodyIsUnchanged(t *testing.T) {
	src := `fn main(): void {
    let names: string = users.filter(fn(u: User): bool {
        return u.active
    }).map(fn(u: User): string {
        return u.name
    }).join(", ")
}
`
	assertFormats(t, src, src)
}

// A commented-out import is still one of the group: no blank line splits it off.
func TestCommentedImportStaysInTheGroup(t *testing.T) {
	src := `import "savy/foundation/app"
// import "@/app/http/middleware/serverTiming"
import "@/config/app" as "appConfig"

fn main(): void {}
`
	assertFormats(t, src, src)

	after := "import \"a\"\n// import \"b\"\n\nfn main(): void {}\n"
	assertFormats(t, after, after)

	// A comment that leads straight into the declaration belongs to it.
	assertFormats(t, "import \"a\"\n// main runs\nfn main(): void {}\n",
		"import \"a\"\n\n// main runs\nfn main(): void {}\n")
}

// BridgeBoard's bootstrap file, exactly: already formatted, so unchanged.
func TestBootstrapChainIsUnchanged(t *testing.T) {
	src := `import "savy/foundation/app"
// import "@/app/http/middleware/serverTiming"
import "@/config/app" as "appConfig"
import "@/config/database" as "databaseConfig"
import "@/config/queue" as "queueConfig"
import "@/config/cache" as "cacheConfig"
import "@/config/broadcasting" as "broadcastingConfig"
import "@/config/mail" as "mailConfig"
import "@/config/filesystems" as "filesystemsConfig"
import "@/routes/api"
import "@/routes/console"
import "@/routes/channels"
import "@/app/jobs/jobs"
import "@/app/events/events"
import "@/database/migrations"
import "@/database/seeders/databaseSeeder"

fn create(): app.Application throws Exception {
    let builder: app.Builder = app.configure()
        .withConfig([
            appConfig.load,
            databaseConfig.load,
            queueConfig.load,
            cacheConfig.load,
            broadcastingConfig.load,
            mailConfig.load,
            filesystemsConfig.load
        ])
        // Left off on purpose: it shows how a middleware is applied to every request. For a few routes, pass it to a
        // group or a guard instead: api.middleware([serverTiming.handle]).
        // .withMiddleware([serverTiming.handle])
        .withRouting([api.register])
        .withMigrations([migrations.register])
        .withSeeders([databaseSeeder.run])
        .withJobs([jobs.register])
        .withEvents([events.register])
        .withSchedule([console.register])
        .withBroadcasting([channels.register])

    return builder.create()
}
`
	assertFormats(t, src, src)
}

// The formatter must never lose a comment. verify compares comments like any
// other token, so output missing one is refused rather than written.
func TestVerifyRefusesALostComment(t *testing.T) {
	src := "fn main(): void {\n    a()\n        // keep me\n        .b()\n}\n"
	lx := lexer.NewWithFile(src, "test.dx")
	lx.KeepComments = true
	raw, err := lx.Tokenize()
	if err != nil {
		t.Fatal(err)
	}
	if err := verify(raw, "fn main(): void {\n    a().b()\n}\n", "test.dx"); err == nil {
		t.Fatal("verify accepted output that dropped a comment")
	}
}

// TestGenericAtTheEndOfAnAnnotation keeps a type argument list tight where the
// token after its `>` is the next field's name or a closing brace. Only a
// followsType token was accepted, so `outcome: chan Outcome<T>` as a struct
// field became `chan Outcome < T >`.
func TestGenericAtTheEndOfAnAnnotation(t *testing.T) {
	src := "struct Pending<T> {\n" +
		"    outcome: chan Outcome<T>\n" +
		"    nested: chan Foo<Bar<T>>\n" +
		"    qualified: concurrency.Pending<long>\n" +
		"    keyed: map[string, Foo<T>]\n" +
		"    many: Foo<T>[]\n" +
		"    maybe: Foo<T>?\n" +
		"    make: fn(): Foo<T>\n" +
		"}\n\n" +
		"struct Q<T> {\n    inner: Box<T>\n}\n\n" +
		"fn f(a: chan Foo<T>, b: Foo<T>[]): chan Foo<T> {\n" +
		"    let x: chan Foo<T> = channel()\n" +
		"    let y: chan Foo<Bar<T>>[] = []\n" +
		"    let z: Foo<T>? = null\n" +
		"    let w: concurrency.Pending<Tally>\n" +
		"    let less = f(a < b, c > d)\n" +
		"    let cmp = a < b\n" +
		"    let p = P { a: x < y, b: z > w }\n" +
		"    return x\n" +
		"}\n"
	got := format(t, src)
	if got != src {
		t.Errorf("formatted to\n%s\nwant\n%s", got, src)
	}
	if again := format(t, got); again != got {
		t.Errorf("not idempotent:\n%s", again)
	}

	// A one-line struct ends its last field's type at the `}`.
	if got := format(t, "struct Q<T> { inner: Box<T> }\n"); got != "struct Q<T> {\n    inner: Box<T>\n}\n" {
		t.Errorf("one-line struct formatted to\n%s", got)
	}

	mangled := strings.ReplaceAll(src, "chan Outcome<T>", "chan Outcome < T >")
	if got := format(t, mangled); !strings.Contains(got, "chan Outcome<T>\n") {
		t.Errorf("spaced generic was not tightened:\n%s", got)
	}
}
