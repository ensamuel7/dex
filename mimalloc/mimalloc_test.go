package mimalloc

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestObjectReplacesMalloc(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("HOME", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	link, err := Link("cc")
	if err != nil {
		t.Fatal(err)
	}
	again, err := Link("cc")
	if err != nil || strings.Join(again, " ") != strings.Join(link, " ") {
		t.Fatalf("second call: %q, %v; first was %q", again, err, link)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "p.c")
	body := "#include <stdlib.h>\n#include <string.h>\n#include <stdio.h>\nint main(void) {\n    char* s = strdup(\"x\");\n    void* p = malloc(100);\n    p = realloc(p, 100000);\n    free(p);\n    free(s);\n    puts(\"ok\");\n    return 0;\n}\n"
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "p")
	args := append([]string{"-O2", src}, link...)
	args = append(args, "-o", bin, "-lpthread")
	if out, err := exec.Command("cc", args...).CombinedOutput(); err != nil {
		t.Fatalf("link: %v\n%s", err, out)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "MIMALLOC_VERBOSE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "mimalloc: process init") || !strings.Contains(string(out), "ok") {
		t.Fatalf("mimalloc did not take over malloc:\n%s", out)
	}
	if runtime.GOOS != "linux" {
		return
	}
	syms, err := exec.Command("nm", "-D", "--defined-only", bin).Output()
	if err != nil {
		t.Skip("no nm")
	}
	for _, name := range []string{"malloc", "calloc", "realloc", "free", "posix_memalign", "aligned_alloc", "malloc_usable_size"} {
		if !strings.Contains(string(syms), " "+name+"\n") {
			t.Errorf("%s is not exported, so a library loaded later would get glibc's", name)
		}
	}
}
