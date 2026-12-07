package stdlib

import (
	_ "embed"

	"github.com/ensamuel7/dex/ast"
)

//go:embed cruntime/os.c
var osRuntime string

func init() {
	Register(&Module{
		Name: "os",
		Funcs: map[string]FuncDef{
			"env": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"name"},
				ReturnType: ast.TypeString,
				CName:      "dex_os_env",
				Doc:        "Read an environment variable (returns empty string if unset).",
			},
			"args": {
				Params:     []ast.Type{},
				ParamNames: []string{},
				ReturnType: ast.TypeArrayString,
				CName:      "dex_os_args",
				RawReturn:  true,
				Doc:        "The program's command-line arguments, excluding the program name.",
			},
			"exit": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"code"},
				ReturnType: ast.TypeNever,
				CName:      "dex_os_exit",
				Doc:        "Exit the process with the given status code.",
			},
			"threadId": {
				Params:     []ast.Type{},
				ParamNames: []string{},
				ReturnType: ast.TypeInt,
				CName:      "dex_os_thread_id",
				Doc:        "A number for the thread running this call, the same on every call from that thread and never shared with another while the program runs: 1 for the first thread to ask, 2 for the next. What a library keys per-thread state by, such as the database connection a request's transaction holds.",
			},
			"holdExit": {
				Params:     []ast.Type{},
				ParamNames: []string{},
				ReturnType: ast.TypeVoid,
				CName:      "dex_os_hold_exit",
				Doc:        "Hold the process open while work that should finish runs, such as a queue job; release it with os.releaseExit, in a finally so a throw cannot leave it held. A SIGTERM or SIGINT that arrives while anything holds the exit marks the process stopping (os.stopping) and lets it run until the last hold is released, then it exits; after 25 seconds, or at a second signal, it exits regardless. With no hold the signal stops the process at once, as before. Works alongside an HTTP or WebSocket server, which stop accepting connections meanwhile.",
			},
			"releaseExit": {
				Params:     []ast.Type{},
				ParamNames: []string{},
				ReturnType: ast.TypeVoid,
				CName:      "dex_os_release_exit",
				Doc:        "Release a hold os.holdExit took. Releasing the last one after a stop was asked for ends the process here.",
			},
			"stopping": {
				Params:     []ast.Type{},
				ParamNames: []string{},
				ReturnType: ast.TypeBool,
				CName:      "dex_os_stopping",
				Doc:        "Whether a SIGTERM or SIGINT has asked the process to stop while os.holdExit held it open: a loop checks it before starting more work.",
			},
			// os.exec is special-cased in checker/codegen (like http.get)
			"exec": {
				Params:     nil, // special-cased in checker/codegen
				ParamNames: []string{"command"},
				ReturnType: ast.TypeVoid, // actual return type resolved by checker
				CName:      "",
				Doc:        "Run a shell command and return an ExecResult with exitCode, output, and error.",
			},
			// os.execWith is special-cased in checker/codegen, as os.exec is
			"execWith": {
				Params:     nil,
				ParamNames: []string{"command", "options"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Run a shell command under ExecOptions: a deadline, and a file its output is appended to as it arrives.",
			},
			// os.run and os.runWith are special-cased in checker/codegen, as os.exec is
			"run": {
				Params:     nil,
				ParamNames: []string{"args"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Run a program with each array element as one argument, exactly as given, with no shell: args[0] is found on PATH. Returns an ExecResult.",
			},
			"runWith": {
				Params:     nil,
				ParamNames: []string{"args", "options"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "os.run under ExecOptions: a deadline, an output file, stdin input and a working directory.",
			},
		},
		Types: []ast.StructDef{
			{
				Name: "ExecResult",
				Doc:  "Represents the result of running a command via os.exec(), os.run() and their With forms.",
				Fields: []ast.StructField{
					{Name: "exitCode", Type: ast.TypeInt, Doc: "Exit code of the command (0 = success)."},
					{Name: "output", Type: ast.TypeString, Doc: "Standard output captured from the command."},
					{Name: "error", Type: ast.TypeString, Doc: "Standard error captured from the command."},
					{Name: "timedOut", Type: ast.TypeBool, Doc: "The command was stopped at its deadline (os.execWith and os.runWith only); exitCode is then 124."},
				},
			},
			{
				Name: "ExecOptions",
				Doc:  "Options for os.execWith(). Every field's zero value is its default, so an empty literal behaves exactly like os.exec().",
				Fields: []ast.StructField{
					{Name: "timeoutMs", Type: ast.TypeInt, Doc: "Stop the command and everything it started after this long. 0, the default, waits for ever."},
					{Name: "appendTo", Type: ast.TypeString, Doc: "Append stdout and stderr to this file as they arrive, interleaved in the order written, instead of returning them. \"\", the default, returns them in output and error."},
					{Name: "input", Type: ast.TypeString, Doc: "Written to the command's stdin, which is then closed. Binary-safe. \"\", the default, leaves stdin inherited."},
					{Name: "dir", Type: ast.TypeString, Doc: "The directory the command runs in. \"\", the default, is the caller's. A directory that does not exist makes the command exit 127."},
				},
			},
		},
		CRuntime: osRuntime,
	})
}
