package checker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/parser"
	"github.com/ensamuel7/dex/resolve"
	"github.com/ensamuel7/dex/stdlib"
)

// checkProject writes files to a temporary directory and checks main.dx with
// the modules it imports merged the way a build merges them.
func checkProject(t *testing.T, files map[string]string) error {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ast.ResetStructTypes()
	ast.ResetFuncTypes()
	ast.ResetStructArrayTypes()
	parser.ResetModuleTemplates()
	stdlib.RegisterAllModuleTypes()
	ast.RegisterExceptionType()

	tokens, err := lexer.NewWithFile(files["main.dx"], filepath.Join(dir, "main.dx")).Tokenize()
	if err != nil {
		t.Fatal(err)
	}
	p := parser.New(tokens)
	for _, mt := range resolve.PreRegisterUserStructs(resolve.ExtractImports(tokens), dir) {
		p.AddModuleType(mt.Module, mt.Name, mt.Kind)
	}
	p.AddStructName("Exception")
	program, errs := p.Parse()
	if len(errs) > 0 {
		return errs[0]
	}
	resolve.FlattenStructMethods(program)
	if err := resolve.ResolveUserModules(program, dir); err != nil {
		return err
	}
	if errs := New().Check(program); len(errs) > 0 {
		return errs[0]
	}
	return nil
}

const forwardBuilder = `struct Query {
    table: string

    fn where(column: string): Query {
        return Query { table: table + " " + column }
    }
}
`

func forwardModule(decl string) string {
	return `import "builder"

fn query(): builder.Query {
    return builder.Query { table: "users" }
}

fn named(n: string): builder.Query {
    return builder.Query { table: n }
}

fn nothing(): void {
}

` + decl + "\n"
}

func TestForwardedCall(t *testing.T) {
	err := checkProject(t, map[string]string{
		"builder.dx": forwardBuilder,
		"user.dx":    forwardModule("forward query()"),
		"main.dx": `import "user" as "User"

fn main(): void {
    let q = User.where("a").where("b")
    assert(q.table == "users a b")
}
`,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestForwardErrors(t *testing.T) {
	cases := []struct {
		name, decl, call, want string
	}{
		{"none declared", "", `User.where("a")`, "undefined function 'where' in module 'User'"},
		{"no such method", "forward query()", `User.limit(1)`,
			"module 'User' has no function 'limit', and query() returns builder.Query, which has no method 'limit'"},
		{"unknown function", "forward missing()", `User.query()`, "forward names 'missing', which is not a function of this module"},
		{"parameters", "forward named()", `User.query()`, "cannot forward to named(): it takes 1 parameter(s)"},
		{"void", "forward nothing()", `User.query()`, "cannot forward to nothing(): it returns void, which has no methods"},
		{"twice", "forward query()\nforward named()", `User.query()`, "a module forwards to one function, and this one already forwards to query()"},
		{"arguments", "forward query(1)", `User.query()`, "forward names a function with no arguments"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkProject(t, map[string]string{
				"builder.dx": forwardBuilder,
				"user.dx":    forwardModule(tc.decl),
				"main.dx":    "import \"user\" as \"User\"\n\nfn main(): void {\n    " + tc.call + "\n}\n",
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestForwardIsAnOrdinaryNameElsewhere(t *testing.T) {
	mustCheck(t, `
	fn forward(x: int): int {
		return x
	}
	fn main(): void {
		let forward: int = 2
		assert(forward == 2)
	}
	`)
}
