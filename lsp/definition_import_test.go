package lsp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ensamuel7/dex/resolve"
)

// writeWorkspace lays out an app and the framework it replaces in, side by
// side as savy-app and Savy are: the app's dex.mod names the framework `as
// savy` and replaces it with ../framework, and the framework's own files
// import each other through `@/`.
func writeWorkspace(t *testing.T) (app, framework string) {
	t.Helper()
	root := writeProject(t, map[string]string{
		"app/dex.mod": `module example.com/app

require (
    example.com/savy v0.0.0 as savy
)
replace example.com/savy => ../framework
`,
		"app/routes/web.dx": `import "http"
import "savy/routing/route"
import "@/app/models/user" as "User"
import "@/app/http/controllers/userController" as "UserController"

fn register(): void {
    route.get("/users", UserController.index)
    let q: int = User.query()
}
`,
		"app/app/models/user.dx": `struct User {
    id: int
}

fn query(): int {
    return 1
}
`,
		"app/app/http/controllers/userController.dx": `fn index(): void {
}
`,
		"framework/dex.mod": "module example.com/savy\n",
		"framework/routing/route.dx": `import "@/database/connection"

fn get(path: string, handler: fn(): void): void {
}
`,
		"framework/database/connection.dx": "fn open(): void {\n}\n",
	})
	return filepath.Join(root, "app"), filepath.Join(root, "framework")
}

func expectFile(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

// A click anywhere in the string of an `@/` import, quotes included, opens the
// file under the root of the importing file's own module.
func TestDefinitionOnRootImportPath(t *testing.T) {
	app, _ := writeWorkspace(t)
	want := filepath.Join(app, "app/models/user.dx")
	start := columnOf(t, app, "routes/web.dx", 2, `"@/app`)
	end := start + len(`"@/app/models/user"`) - 1
	for _, col := range []int{start, start + 3, end - 1, end} {
		got, line := defineAt(t, app, "routes/web.dx", 2, col)
		expectFile(t, got, want)
		if line != 0 {
			t.Errorf("col %d: line = %d, want 0", col, line)
		}
	}
}

// `savy/...` goes through the require's `as savy` and then its replace; inside
// the framework, `@/` is the framework's root, not the app's.
func TestDefinitionOnNamedModuleImportPath(t *testing.T) {
	app, framework := writeWorkspace(t)
	got, _ := defineAt(t, app, "routes/web.dx", 1, columnOf(t, app, "routes/web.dx", 1, "routing"))
	expectFile(t, got, filepath.Join(framework, "routing/route.dx"))

	got, _ = defineAt(t, framework, "routing/route.dx", 0, columnOf(t, framework, "routing/route.dx", 0, "database"))
	expectFile(t, got, filepath.Join(framework, "database/connection.dx"))
}

// A full module path with no replace reads from the module cache, and a path
// naming the module itself opens the file named after its last segment.
func TestDefinitionOnFullModuleImportPath(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("DEX_MODCACHE", cache)
	modDir := resolve.ModuleDir(cache, "example.com/mods/livething", "v0.2.0")
	if err := os.MkdirAll(modDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "livething.dx"), []byte("fn start(): void {\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	app := writeProject(t, map[string]string{
		"dex.mod": "module example.com/app\n\nrequire example.com/mods/livething v0.2.0\n",
		"main.dx": `import "example.com/mods/livething"

fn main(): void {
    livething.start()
}
`,
	})

	got, _ := defineAt(t, app, "main.dx", 0, columnOf(t, app, "main.dx", 0, "livething"))
	expectFile(t, got, filepath.Join(modDir, "livething.dx"))

	got, line := defineAt(t, app, "main.dx", 3, columnOf(t, app, "main.dx", 3, "start"))
	expectFile(t, got, filepath.Join(modDir, "livething.dx"))
	if line != 0 {
		t.Errorf("line = %d, want 0", line)
	}
}

// A standard library import has no file to open.
func TestDefinitionOnStdlibImportPathIsEmpty(t *testing.T) {
	app, _ := writeWorkspace(t)
	if got, _ := defineAt(t, app, "routes/web.dx", 0, columnOf(t, app, "routes/web.dx", 0, "http")); got != "" {
		t.Fatalf("file = %q, want nothing", got)
	}
}

// A qualified use through an `as` alias resolves in the aliased file: the
// qualifier is the alias, not the path's last segment.
func TestDefinitionFollowsAliasedQualifier(t *testing.T) {
	app, _ := writeWorkspace(t)

	got, line := defineAt(t, app, "routes/web.dx", 7, columnOf(t, app, "routes/web.dx", 7, "query"))
	expectFile(t, got, filepath.Join(app, "app/models/user.dx"))
	if line != 4 {
		t.Errorf("query: line = %d, want 4", line)
	}

	got, line = defineAt(t, app, "routes/web.dx", 6, columnOf(t, app, "routes/web.dx", 6, "index"))
	expectFile(t, got, filepath.Join(app, "app/http/controllers/userController.dx"))
	if line != 0 {
		t.Errorf("index: line = %d, want 0", line)
	}

	got, _ = defineAt(t, app, "routes/web.dx", 6, columnOf(t, app, "routes/web.dx", 6, "UserController"))
	expectFile(t, got, filepath.Join(app, "app/http/controllers/userController.dx"))
}
