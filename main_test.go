package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
