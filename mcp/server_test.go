package mcp

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type client struct {
	t   *testing.T
	in  *io.PipeWriter
	out *bufio.Reader
	id  int
}

func start(t *testing.T, s *Server) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		s.Serve(inR, outW)
		outW.Close()
	}()
	t.Cleanup(func() { inW.Close() })
	return &client{t: t, in: inW, out: bufio.NewReader(outR)}
}

func (c *client) rpc(method string, params any) map[string]any {
	c.t.Helper()
	c.id++
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	c.in.Write(append(data, '\n'))
	line, err := c.out.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}

	var resp map[string]any
	if err := json.Unmarshal(line, &resp); err != nil {
		c.t.Fatalf("%s: %v in %s", method, err, line)
	}
	return resp
}

func (c *client) call(name string, args map[string]any) (string, bool) {
	c.t.Helper()
	resp := c.rpc("tools/call", map[string]any{"name": name, "arguments": args})
	result, ok := resp["result"].(map[string]any)
	if !ok {
		c.t.Fatalf("%s: %v", name, resp)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	return text, result["isError"].(bool)
}

const reference = "# Dex\n\n## Types\n\nIntro.\n\n### Optional types\n\nA `T?` may be absent.\n\n```dex\n# not a heading\n```\n\n## Concurrency\n\nspawn and channel.\n"

func TestHandshakeAndToolList(t *testing.T) {
	c := start(t, &Server{Version: "1.2.3", Language: reference})
	init := c.rpc("initialize", map[string]any{"protocolVersion": "2024-11-05"})["result"].(map[string]any)
	if init["protocolVersion"] != "2024-11-05" || init["serverInfo"].(map[string]any)["version"] != "1.2.3" {
		t.Fatalf("initialize = %v", init)
	}

	if v := c.rpc("initialize", map[string]any{"protocolVersion": "1999-01-01"})["result"].(map[string]any)["protocolVersion"]; v != latestProtocol {
		t.Fatalf("an unknown protocol should get %s, got %v", latestProtocol, v)
	}

	tools := c.rpc("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	if len(tools) != len(toolList) || tools[0].(map[string]any)["name"] != "check" {
		t.Fatalf("tools = %v", tools)
	}

	if _, ok := c.rpc("nope/nothing", nil)["error"]; !ok {
		t.Fatal("an unknown method should be an error")
	}

	if errResp := c.rpc("tools/call", map[string]any{"name": "check", "arguments": map[string]any{}}); errResp["error"] == nil {
		t.Fatalf("check with neither file nor code should be an error, got %v", errResp)
	}
}

func TestDocsSearch(t *testing.T) {
	c := start(t, &Server{Language: reference})
	list, _ := c.call("docs", nil)
	if !strings.Contains(list, "  Optional types\n") || strings.Contains(list, "not a heading") {
		t.Fatalf("section list:\n%s", list)
	}

	found, _ := c.call("docs", map[string]any{"query": "optional"})
	if !strings.HasPrefix(found, "## Types › Optional types\n\nA `T?` may be absent.") {
		t.Fatalf("search:\n%s", found)
	}

	if missing, _ := c.call("docs", map[string]any{"query": "zeppelin"}); !strings.Contains(missing, "nothing in the reference") {
		t.Fatalf("search for nothing:\n%s", missing)
	}
}

func TestStdlib(t *testing.T) {
	c := start(t, &Server{})
	list, failed := c.call("stdlib", nil)
	if failed || !strings.Contains(list, "\njson (") {
		t.Fatalf("modules:\n%s", list)
	}

	str, _ := c.call("stdlib", map[string]any{"module": "str"})
	if !strings.Contains(str, "str.fromInt(n: int): string") {
		t.Fatalf("str:\n%s", str)
	}

	if text, failed := c.call("stdlib", map[string]any{"module": "nope"}); !failed || !strings.Contains(text, "the modules are") {
		t.Fatalf("unknown module: %v %s", failed, text)
	}
}

// TestCheckAndFormatThroughTheCompiler runs the tools that shell out, against a
// freshly built compiler. Neither needs a C compiler.
func TestCheckAndFormatThroughTheCompiler(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the compiler")
	}

	dir := t.TempDir()
	exe := filepath.Join(dir, "dex")
	build := exec.Command("go", "build", "-o", exe, ".")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building dex: %v\n%s", err, out)
	}

	project := t.TempDir()
	c := start(t, &Server{Exe: exe, Dir: project})
	good := "import \"fmt\"\n\nfn main(): void {\n    fmt.println(\"hi\")\n}\n"
	if text, failed := c.call("check", map[string]any{"code": good}); failed || text != "no errors" {
		t.Fatalf("check good: %v %s", failed, text)
	}

	text, failed := c.call("check", map[string]any{"code": "fn main(): void {\n    let x: int = \"no\"\n}\n"})
	if !failed || !strings.Contains(text, "main.dx:2:5: type mismatch") || strings.Contains(text, os.TempDir()) {
		t.Fatalf("check bad: %v %s", failed, text)
	}

	if text, _ := c.call("format", map[string]any{"code": "import \"fmt\"\nfn main(): void {fmt.println(\"hi\")}"}); text != good {
		t.Fatalf("format = %q", text)
	}

	os.WriteFile(filepath.Join(project, "app.dx"), []byte("fn main(): void {\n}\n"), 0o644)
	if text, failed := c.call("check", map[string]any{"file": "app.dx"}); failed {
		t.Fatalf("check file: %s", text)
	}
}
