package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ensamuel7/dex/docgen"
)

const maxOutput = 100_000

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func schema(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

var fileOrCode = map[string]any{
	"file": str("Path to a .dx file, relative to the project directory. Give this or code."),
	"code": str("Dex source to use instead of a file, as a complete program. Give this or file."),
}

var toolList = []tool{
	{
		Name:        "check",
		Description: "Type-check and lint a Dex file or snippet without building it. Reports every compile error and lint finding with its line. Needs no C compiler, so use it after every edit.",
		InputSchema: schema(nil, fileOrCode),
	},
	{
		Name:        "run",
		Description: "Compile a Dex program to a native binary and run it, returning its output and exit status. Needs cc or clang. A program still running after timeout_seconds is stopped, so a server can be started to see that it comes up.",
		InputSchema: schema(nil, map[string]any{
			"file":            fileOrCode["file"],
			"code":            fileOrCode["code"],
			"timeout_seconds": map[string]any{"type": "integer", "description": "Stop the program after this many seconds (default 60)."},
		}),
	},
	{
		Name:        "test",
		Description: "Run Dex tests: every *_test.dx file under a directory, or one file. Needs cc or clang.",
		InputSchema: schema(nil, map[string]any{
			"path": str("A *_test.dx file or a directory, relative to the project directory (default: the whole project)."),
		}),
	},
	{
		Name:        "format",
		Description: "Lay Dex code out the one canonical way. With file, rewrites the file in place; with code, returns the formatted code.",
		InputSchema: schema(nil, fileOrCode),
	},
	{
		Name:        "docs",
		Description: "Search the Dex language reference (syntax, types, memory, modules, concurrency, every language feature). With no query, lists its sections. Read it before writing Dex: the language is not TypeScript or Go.",
		InputSchema: schema(nil, map[string]any{
			"query": str("Words to look for, such as \"optional struct\", \"spawn channel\" or \"external module\"."),
		}),
	},
	{
		Name:        "stdlib",
		Description: "List the standard library modules, or every function in one module with its exact signature and a one-line description.",
		InputSchema: schema(nil, map[string]any{
			"module": str("A module name such as http, json, db or str. Leave out to list modules."),
		}),
	},
	{
		Name:        "mod",
		Description: "Manage the project's dex.mod: init starts one, get adds a library (module[@version]) and downloads it, download fetches everything required, verify checks the cache against dex.sum, tidy drops dex.sum entries no longer required.",
		InputSchema: schema([]string{"action"}, map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"init", "get", "download", "verify", "tidy"}},
			"arg":    str("For init, the module path (github.com/acme/app); for get, the module and optional @version."),
		}),
	},
}

type args struct {
	File    string `json:"file"`
	Code    string `json:"code"`
	Path    string `json:"path"`
	Query   string `json:"query"`
	Module  string `json:"module"`
	Action  string `json:"action"`
	Arg     string `json:"arg"`
	Timeout int    `json:"timeout_seconds"`
}

// call runs one tool. A failure of the program being checked or run comes back
// as failed text for the agent to read; err is for a call that could not be made.
func (s *Server) call(name string, raw json.RawMessage) (string, bool, error) {
	var a args
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return "", false, err
		}
	}

	switch name {
	case "check":
		return s.withSource(a, "main.dx", func(path, dir string) (string, bool) {
			out, failed := s.dex(dir, time.Minute, "lint", path)
			if !failed && strings.TrimSpace(out) == "" {
				out = "no errors"
			}
			return out, failed
		})
	case "run":
		timeout := 60 * time.Second
		if a.Timeout > 0 {
			timeout = time.Duration(a.Timeout) * time.Second
		}
		return s.withSource(a, "main.dx", func(path, dir string) (string, bool) {
			if a.Code != "" {
				return s.dex(dir, timeout, "run", "--no-format", path)
			}
			return s.dex(dir, timeout, "run", path)
		})
	case "test":
		cmd := []string{"test"}
		if a.Path != "" {
			cmd = append(cmd, a.Path)
		}
		out, failed := s.dex(s.Dir, 10*time.Minute, cmd...)
		return out, failed, nil
	case "format":
		return s.format(a)
	case "docs":
		if a.Query == "" {
			return sectionList(s.Language), false, nil
		}
		return search(s.Language, a.Query), false, nil
	case "stdlib":
		text, ok := stdlibText(a.Module)
		return text, !ok, nil
	case "mod":
		return s.mod(a)
	}
	return "", false, fmt.Errorf("unknown tool %q", name)
}

// withSource hands fn a file to work on: the one named, or the code written to
// a fresh directory so its build output lands there and not in the project.
func (s *Server) withSource(a args, name string, fn func(path, dir string) (string, bool)) (string, bool, error) {
	if (a.File == "") == (a.Code == "") {
		return "", false, errors.New("give exactly one of file or code")
	}

	if a.File != "" {
		out, failed := fn(a.File, s.Dir)
		return out, failed, nil
	}

	dir, err := os.MkdirTemp("", "dex-mcp-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(dir)

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(a.Code), 0o644); err != nil {
		return "", false, err
	}
	out, failed := fn(name, dir)
	return strings.ReplaceAll(out, dir+string(filepath.Separator), ""), failed, nil
}

func (s *Server) format(a args) (string, bool, error) {
	if a.File != "" {
		return s.withSource(a, "", func(path, dir string) (string, bool) {
			out, failed := s.dex(dir, time.Minute, "format", path)
			if !failed {
				out = "formatted " + path
			}
			return out, failed
		})
	}

	var formatted []byte
	text, failed, err := s.withSource(a, "main.dx", func(path, dir string) (string, bool) {
		out, failed := s.dex(dir, time.Minute, "format", path)
		if !failed {
			formatted, _ = os.ReadFile(filepath.Join(dir, path))
		}
		return out, failed
	})
	if err != nil || failed {
		return text, failed, err
	}
	return string(formatted), false, nil
}

func (s *Server) mod(a args) (string, bool, error) {
	var cmd []string
	switch a.Action {
	case "get":
		if a.Arg == "" {
			return "", false, errors.New("get needs arg: the module, as in github.com/acme/greet@v1.2.0")
		}
		cmd = []string{"get", a.Arg}
	case "init":
		if a.Arg == "" {
			return "", false, errors.New("init needs arg: the module path, as in github.com/acme/app")
		}
		cmd = []string{"mod", "init", a.Arg}
	case "download", "verify", "tidy":
		cmd = []string{"mod", a.Action}
	default:
		return "", false, fmt.Errorf("unknown mod action %q", a.Action)
	}

	out, failed := s.dex(s.Dir, 5*time.Minute, cmd...)
	if !failed && strings.TrimSpace(out) == "" {
		out = "done"
	}
	return out, failed, nil
}

// dex runs the compiler and returns its combined output and whether it failed.
// The process gets a group of its own so a timeout also stops the program it ran.
func (s *Server) dex(dir string, timeout time.Duration, cmdArgs ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, s.Exe, cmdArgs...)
	cmd.Dir = dir
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	err := cmd.Run()
	out := buf.String()
	if len(out) > maxOutput {
		out = out[:maxOutput] + "\n… output cut at 100 KB"
	}

	if ctx.Err() == context.DeadlineExceeded {
		return out + fmt.Sprintf("\n[stopped after %s]", timeout), true
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return out + fmt.Sprintf("\n[exit status %d]", exitErr.ExitCode()), true
	}

	if err != nil {
		return out + "\n" + err.Error(), true
	}
	return out, false
}

func stdlibText(module string) (string, bool) {
	modules := docgen.Modules()
	var b strings.Builder
	if module == "" {
		for _, m := range modules {
			fmt.Fprintf(&b, "%s (%d functions) — %s\n", m.Name, len(m.Funcs), m.Summary)
		}
		return b.String(), true
	}

	for _, m := range modules {
		if m.Name != module {
			continue
		}
		fmt.Fprintf(&b, "import \"%s\" — %s\n\n", m.Name, m.Summary)
		for _, f := range m.Funcs {
			fmt.Fprintf(&b, "%s.%s(%s): %s", m.Name, f.Name, f.Params, f.Return)
			if f.Doc != "" {
				fmt.Fprintf(&b, "  // %s", f.Doc)
			}
			b.WriteString("\n")
		}
		return b.String(), true
	}

	names := make([]string, len(modules))
	for i, m := range modules {
		names[i] = m.Name
	}
	return fmt.Sprintf("no stdlib module %q; the modules are %s", module, strings.Join(names, ", ")), false
}
