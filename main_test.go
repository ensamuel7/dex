package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestKeepLastOccurrence(t *testing.T) {
	got := keepLastOccurrence([]string{"-lssl", "-lcrypto", "-lz", "-L/opt/lib", "-lssl", "-lcrypto"})
	want := []string{"-lz", "-L/opt/lib", "-lssl", "-lcrypto"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := keepLastOccurrence(nil); len(got) != 0 {
		t.Errorf("got %v for nil", got)
	}
}

func TestLintOnByDefault(t *testing.T) {
	reset := func() { lintAsked, noLint = false, false }
	cases := []struct {
		asked, off bool
		command    string
		want       bool
	}{
		{false, false, "build", true},
		{false, false, "run", true},
		{false, false, "dev", true},
		{false, false, "test", false},
		{true, false, "test", true},
		{false, true, "build", false},
	}
	for _, c := range cases {
		reset()
		lintAsked, noLint = c.asked, c.off
		if got := lintOnByDefault(c.command); got != c.want {
			t.Errorf("%s with --lint=%v --no-lint=%v: got %v, want %v", c.command, c.asked, c.off, got, c.want)
		}
	}
	reset()
}

func TestFormatOnByDefault(t *testing.T) {
	cases := []struct {
		off     bool
		command string
		want    bool
	}{
		{false, "build", true},
		{false, "run", true},
		{false, "dev", true},
		{false, "profile", true},
		{false, "test", false},
		{false, "lint", false},
		{false, "check", false},
		{true, "build", false},
	}
	for _, c := range cases {
		noFormat = c.off
		if got := formatOnByDefault(c.command); got != c.want {
			t.Errorf("%s with --no-format=%v: got %v, want %v", c.command, c.off, got, c.want)
		}
	}
	noFormat = false
}

func TestAModulesPrivateGenericIsRefusedOutsideIt(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"lib/m.dx": "private fn pick<T>(x: T): T {\n    return x\n}\n\nfn open<T>(x: T): T {\n    return pick(x)\n}\n",
		"main.dx":  "import \"lib/m\"\n\nfn main(): void {\n    assert(m.open(1) == 1)\n    assert(m.pick(2) == 2)\n}\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	_, err := frontend(filepath.Join(dir, "main.dx"))
	if err == nil || !strings.Contains(err.Error(), "function 'pick' in module 'm' is private") || !strings.Contains(err.Error(), ":5:") {
		t.Fatalf("calling a module's private generic from outside: %v", err)
	}
}

// A generic struct from one module instantiated with a struct from a second,
// named in a signature by that second module and instantiated again through a
// generic function of the first, is one type: one definition, one set of
// methods. Built twice, its cleanup and methods were emitted twice in the C.
func TestAGenericStructInstantiatedFromTwoModulesIsDefinedOnce(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"lib/box.dx":    "struct Box<T> {\n    item: T\n    names: string[]\n\n    fn get(): T {\n        return item\n    }\n}\n\nfn wrap<T>(item: T): Box<T> {\n    let none: string[] = []\n    return Box<T> { item: item, names: none }\n}\n",
		"model/user.dx": "import \"../lib/box\"\n\nstruct User {\n    name: string\n}\n\nfn boxed(): box.Box<User> {\n    return box.wrap(User { name: \"Ada\" })\n}\n",
		"main.dx":       "import \"model/user\"\n\nfn main(): void {\n    assert(user.boxed().get().name == \"Ada\")\n}\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	program, err := frontend(filepath.Join(dir, "main.dx"))
	if err != nil {
		t.Fatal(err)
	}
	structs := map[string]int{}
	for _, sd := range program.Structs {
		structs[sd.Name]++
	}
	for name, n := range structs {
		if n > 1 {
			t.Errorf("struct %s is defined %d times", name, n)
		}
	}
	funcs := map[string]int{}
	for _, fn := range program.Functions {
		funcs[fn.Name]++
	}
	for name, n := range funcs {
		if n > 1 {
			t.Errorf("function %s is defined %d times", name, n)
		}
	}
}

func TestAllocatorObject(t *testing.T) {
	cases := []struct {
		malloc, sanitize string
		memCheck         bool
		want             string
	}{
		{"", "", false, ""},
		{"system", "", true, ""},
		{"jemalloc", "", false, "unknown allocator \"jemalloc\""},
		{"mimalloc", "", true, "cannot be combined with DEX_MEM_CHECK"},
		{"mimalloc", "address", false, "cannot be combined with DEX_SANITIZE"},
	}
	for _, c := range cases {
		t.Setenv("DEX_MALLOC", c.malloc)
		t.Setenv("DEX_SANITIZE", c.sanitize)
		flags, err := allocatorFlags("cc", c.memCheck)
		if c.want == "" {
			if err != nil || flags != nil {
				t.Errorf("DEX_MALLOC=%q: got %q, %v", c.malloc, flags, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("DEX_MALLOC=%q DEX_SANITIZE=%q memCheck=%v: got %v, want %q", c.malloc, c.sanitize, c.memCheck, err, c.want)
		}
	}
	t.Setenv("DEX_MALLOC", "mimalloc")
	t.Setenv("DEX_SANITIZE", "")
	if flags, err := allocatorFlags("cc", false); err != nil || len(flags) == 0 || filepath.Base(flags[0]) != "mimalloc.o" {
		t.Errorf("DEX_MALLOC=mimalloc: got %q, %v", flags, err)
	}
}

func TestGreenSleepersLeaveTheCPUIdle(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "nap.dx")
	body := "import \"time\"\n\nfn nap(ms: int): int {\n    time.sleep(ms)\n    return ms\n}\n\nfn main(): void {\n    let a = spawn nap(800)\n    let b = spawn nap(1000)\n    assert(receive(a) + receive(b) == 1800)\n}\n"
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("DEX_GREEN", "1")
	bin, err := build(src)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if cpu := cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime(); cpu > 300*time.Millisecond {
		t.Errorf("two tasks asleep for a second used %v of CPU", cpu)
	}
}

// An imported module the build cannot read is reported as itself. Pre-scanning
// such a module skipped it silently, so it declared no types and the importer
// failed first, on an unknown type, with the module's own error never shown.
func TestAnImportedModulesOwnErrorIsReported(t *testing.T) {
	const mainSrc = "import \"lib/%s\"\n\nfn main(): void {\n    let t: %s.Thing = %s.Thing { name: \"x\" }\n}\n"
	tests := []struct {
		name, module, body, want string
	}{
		{"lex error", "badlex", "struct Thing {\n    name: string\n}\n\nfn sep(): string {\n    return \"\\q\"\n}\n", "badlex.dx:6:"},
		{"parse error", "badparse", "struct Thing {\n    name: string\n}\n\nfn broken(): int {\n    return (1 +\n}\n", "badparse.dx:7:"},
		{"missing file", "missing", "", "main.dx:1:1: cannot open user module"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "lib"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tt.body != "" {
				if err := os.WriteFile(filepath.Join(dir, "lib", tt.module+".dx"), []byte(tt.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			src := strings.ReplaceAll(mainSrc, "%s", tt.module)
			if err := os.WriteFile(filepath.Join(dir, "main.dx"), []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := frontend(filepath.Join(dir, "main.dx"))
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "unknown type") {
				t.Fatalf("want an error containing %q, got %v", tt.want, err)
			}
		})
	}
}
