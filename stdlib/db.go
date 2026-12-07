package stdlib

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ensamuel7/dex/ast"
)

//go:embed cruntime/db.c
var dbRuntime string

var bundledSqliteOptions = []string{
	"-DSQLITE_THREADSAFE=1",
	"-DSQLITE_DEFAULT_MEMSTATUS=0",
	"-DSQLITE_USE_ALLOCA",
	"-DSQLITE_ALLOW_ROWID_IN_VIEW",
	"-DSQLITE_DEFAULT_AUTOVACUUM=1",
	"-DSQLITE_DEFAULT_RECURSIVE_TRIGGERS=1",
	"-DSQLITE_DEFAULT_SECTOR_SIZE=4096",
	"-DSQLITE_DIRECT_OVERFLOW_READ",
	"-DSQLITE_ENABLE_COLUMN_METADATA",
	"-DSQLITE_ENABLE_DBPAGE_VTAB",
	"-DSQLITE_ENABLE_DBSTAT_VTAB",
	"-DSQLITE_ENABLE_FTS3",
	"-DSQLITE_ENABLE_FTS3_PARENTHESIS",
	"-DSQLITE_ENABLE_FTS3_TOKENIZER",
	"-DSQLITE_ENABLE_FTS4",
	"-DSQLITE_ENABLE_FTS5",
	"-DSQLITE_ENABLE_MATH_FUNCTIONS",
	"-DSQLITE_ENABLE_PREUPDATE_HOOK",
	"-DSQLITE_ENABLE_RTREE",
	"-DSQLITE_ENABLE_SESSION",
	"-DSQLITE_ENABLE_STMTVTAB",
	"-DSQLITE_ENABLE_UNLOCK_NOTIFY",
	"-DSQLITE_LIKE_DOESNT_MATCH_BLOBS",
	"-DSQLITE_MAX_SCHEMA_RETRY=25",
	"-DSQLITE_MAX_VARIABLE_NUMBER=250000",
	"-DSQLITE_SECURE_DELETE",
	"-DSQLITE_SOUNDEX",
	"-DSQLITE_USE_URI=1",
}

func sqliteFlags(src string) ([]string, error) {
	if src == "" {
		return []string{"-lsqlite3"}, nil
	}
	abs, err := filepath.Abs(src)
	if err != nil || filepath.Base(abs) != "sqlite3.c" {
		return nil, fmt.Errorf("DEX_SQLITE must name an SQLite amalgamation's sqlite3.c, got %q", src)
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("DEX_SQLITE: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(abs), "sqlite3.h")); err != nil {
		return nil, fmt.Errorf("DEX_SQLITE: no sqlite3.h beside %s", abs)
	}
	flags := []string{"-I" + filepath.Dir(abs)}
	flags = append(flags, bundledSqliteOptions...)
	return append(flags, abs, "-lm"), nil
}

var mysqlSkipped sync.Once

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// mysqlFlags turns mysql_config's --include and --libs into the flags that build
// db.c's MySQL driver, or into none, with the reason, when they cannot.
//
// The header is found on disk rather than assumed. Homebrew's --include names
// .../include/mysql, holding mysql.h, so its parent is what reaches it as
// <mysql/mysql.h>; DBngin's and Oracle's name .../include, holding mysql.h
// itself. Stripping a trailing /mysql suited the first and broke the second,
// and since the probe runs for every program importing db, a SQLite-only
// program stopped building on a machine that merely had MySQL on PATH. A flat
// layout builds with -DDEX_MYSQL_FLAT_HEADER, and a layout with no mysql.h at
// all leaves the driver out, so an optional driver never breaks the build:
// db.open("mysql", ...) then fails at runtime as it does with no MySQL at all.
//
// Each library directory is also an rpath. A client library whose install name
// is @rpath/libmysqlclient.dylib, as DBngin's is, links without one and then
// fails to load at startup, in every program that imports db.
func mysqlFlags(includeOut, libsOut string, exists func(string) bool) ([]string, string) {
	var flags []string
	header := ""
	for _, f := range strings.Fields(includeOut) {
		dir, ok := strings.CutPrefix(f, "-I")
		if !ok || dir == "" {
			continue
		}
		switch {
		case exists(filepath.Join(dir, "mysql", "mysql.h")):
			flags = append(flags, "-I"+dir)
			header = "nested"
		case filepath.Base(dir) == "mysql" && exists(filepath.Join(dir, "mysql.h")):
			flags = append(flags, "-I"+filepath.Dir(dir))
			header = "nested"
		case exists(filepath.Join(dir, "mysql.h")):
			flags = append(flags, "-I"+dir)
			if header == "" {
				header = "flat"
			}
		}
	}
	if header == "" {
		return nil, "mysql_config is on PATH but no mysql.h is where it says (" +
			strings.TrimSpace(includeOut) + "), so db is built without MySQL support"
	}
	flags = append(flags, "-DDEX_HAS_MYSQL")
	if header == "flat" {
		flags = append(flags, "-DDEX_MYSQL_FLAT_HEADER")
	}
	for _, f := range strings.Fields(libsOut) {
		if dir, ok := strings.CutPrefix(f, "-L"); ok && dir != "" {
			flags = append(flags, f, "-Wl,-rpath,"+dir)
		}
	}
	return append(flags, "-lmysqlclient"), ""
}

func detectDbFlags() []string {
	flags, err := sqliteFlags(os.Getenv("DEX_SQLITE"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// Check for PostgreSQL
	if out, err := exec.Command("pg_config", "--includedir").Output(); err == nil {
		incDir := strings.TrimSpace(string(out))
		flags = append(flags, "-DDEX_HAS_POSTGRES", "-I"+incDir)
		if libOut, libErr := exec.Command("pg_config", "--libdir").Output(); libErr == nil {
			libDir := strings.TrimSpace(string(libOut))
			flags = append(flags, "-L"+libDir)
		}
		flags = append(flags, "-lpq")
	}

	// Check for MySQL
	if incOut, err := exec.Command("mysql_config", "--include").Output(); err == nil {
		libOut, _ := exec.Command("mysql_config", "--libs").Output()
		mysql, skipped := mysqlFlags(string(incOut), string(libOut), fileExists)
		if skipped != "" {
			mysqlSkipped.Do(func() { fmt.Fprintln(os.Stderr, "note: "+skipped) })
		}
		flags = append(flags, mysql...)
	}

	// Check for MongoDB (mongoc)
	if out, err := exec.Command("pkg-config", "--cflags", "libmongoc-1.0").Output(); err == nil {
		cflags := strings.TrimSpace(string(out))
		flags = append(flags, "-DDEX_HAS_MONGO")
		flags = append(flags, strings.Fields(cflags)...)
		flags = append(flags, "-lmongoc-1.0", "-lbson-1.0")
	}

	return flags
}

func init() {
	Register(&Module{
		Name: "db",
		Funcs: map[string]FuncDef{
			"open": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"driver", "dsn"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_open",
				Doc:        "Open a database connection with the given driver and DSN.",
			},
			"openSingleThreaded": {
				Params:     []ast.Type{ast.TypeString, ast.TypeString},
				ParamNames: []string{"driver", "dsn"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_open_single_threaded",
				Doc:        "Open a connection that is never used by two threads at once, such as one only http.inline() or http.uring() handlers touch. For SQLite it skips the lock SQLite otherwise takes on every call, which is a few percent of a busy server's CPU. Using it from two threads at the same time corrupts it, so a connection shared by the default handler pool must use db.open. For Postgres it opens one server connection rather than a pool, so a program that pools connections itself can hold a transaction on one. Other drivers behave as with db.open.",
			},
			"exec": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeString},
				ParamNames: []string{"conn", "query"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_exec",
				Doc:        "Execute a SQL statement that does not return rows.",
			},
			"query": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeString},
				ParamNames: []string{"conn", "query"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_query",
				Doc:        "Execute a SQL query and return a result handle.",
			},
			"next": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"result"},
				ReturnType: ast.TypeBool,
				CName:      "dex_db_next",
				Doc:        "Advance to the next row in a result set. Returns false when done.",
			},
			"col": {
				Params:     nil, // polymorphic — return type resolved from context
				ParamNames: []string{"result", "index"},
				ReturnType: ast.TypeInt,
				CName:      "",
				Doc:        "Get a column value from the current row by index.",
			},
			"fill": {
				Params:     nil, // polymorphic — the subject is any struct
				ParamNames: []string{"into", "result"},
				ReturnType: ast.TypeVoid,
				CName:      "",
				Doc:        "Fill a struct from the current row, reading column i into field i. The subject must be a &Struct or a local variable, never a by-value parameter. Field order is column order, so the projection must select one column per field in declaration order — query a struct's own field list to build it. A field reflection cannot read (an array, a map, a nested struct) is skipped but still consumes its column position, so the fields after it stay aligned.",
			},
			"free": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"result"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_free",
				Doc:        "Free a query result handle.",
			},
			"close": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"conn"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_close",
				Doc:        "Close a database connection.",
			},
			"queryParams": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeString, ast.TypeArrayString},
				ParamNames: []string{"conn", "sql", "values"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_query_params",
				Doc:        "Execute a query with bound parameters ($1, $2, ...) and return a result handle. Postgres only.",
			},
			"execParams": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeString, ast.TypeArrayString},
				ParamNames: []string{"conn", "sql", "values"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_exec_params",
				Doc:        "Execute a statement with bound parameters ($1, $2, ...). Returns affected rows. Postgres only.",
			},
			"prepare": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeString},
				ParamNames: []string{"conn", "sql"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_prepare",
				Doc:        "Prepare a SQL statement with parameter placeholders. Returns a statement handle.",
			},
			"bindInt": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt, ast.TypeInt},
				ParamNames: []string{"stmt", "index", "value"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_bind_int",
				Doc:        "Bind an integer value to a prepared statement parameter by index (1-based).",
			},
			"bindLong": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt, ast.TypeLong},
				ParamNames: []string{"stmt", "index", "value"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_bind_long",
				Doc:        "Bind a 64-bit integer to a prepared statement parameter by index (1-based). bindInt truncates past 2^31, which an id column reaches; db.col hands ids back as long for the same reason.",
			},
			"bindDouble": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt, ast.TypeDouble},
				ParamNames: []string{"stmt", "index", "value"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_bind_double",
				Doc:        "Bind a double value to a prepared statement parameter by index (1-based).",
			},
			"bindStr": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt, ast.TypeString},
				ParamNames: []string{"stmt", "index", "value"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_bind_str",
				Doc:        "Bind a string value to a prepared statement parameter by index (1-based).",
			},
			"affected": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"stmt"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_affected",
				Doc:        "How many rows the statement's last step inserted, updated or deleted, such as 0 for an INSERT that ON CONFLICT DO NOTHING skipped. Read it before db.reset. Takes a result from db.send too.",
			},
			"isNull": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt},
				ParamNames: []string{"rows", "col"},
				ReturnType: ast.TypeBool,
				CName:      "dex_db_is_null",
				Doc:        "Whether column col of the current row is SQL NULL, which db.col reads as \"\" or 0. Takes a result or a statement handle, like db.col. True when there is no current row or no such column.",
			},
			"bindNull": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt},
				ParamNames: []string{"stmt", "index"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_bind_null",
				Doc:        "Bind SQL NULL to a prepared statement parameter by index (1-based), for an optional value such as COALESCE($2, column).",
			},
			"errorCode": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeString,
				CName:      "dex_db_error_code",
				Doc:        "The SQLSTATE of the last statement this thread ran, or of the db.send result it last started reading, or \"\" when it succeeded. Constraint failures report the same code on every driver: \"23505\" unique, \"23503\" foreign key, \"23502\" not null, \"23514\" check. A failure that never reached the server, such as a lost connection, reports \"08006\", and a locked SQLite database \"55P03\".",
			},
			"errorMessage": {
				Params:     []ast.Type{},
				ReturnType: ast.TypeString,
				CName:      "dex_db_error_message",
				Doc:        "The database's message for the statement db.errorCode describes, or \"\" when it succeeded. Postgres adds its detail on a second line, such as \"Key (email)=(a@b.c) already exists.\"",
			},
			"notification": {
				Params:     []ast.Type{ast.TypeInt, ast.TypeInt},
				ParamNames: []string{"conn", "timeoutMs"},
				ReturnType: ast.TypeString,
				CName:      "dex_db_notification",
				Doc:        "Wait up to timeoutMs for a Postgres NOTIFY on a channel this connection has run LISTEN for, and return its payload, or \"\" when none arrived in time. Give the listener a connection of its own (db.openSingleThreaded): a LISTEN belongs to its session, and the wait holds the connection. A connection that was lost and reopened listens to nothing until LISTEN runs again, so a loop runs it again after an empty wait. Returns \"\" at once for other drivers.",
			},
			"step": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"stmt"},
				ReturnType: ast.TypeBool,
				CName:      "dex_db_step",
				Doc:        "Execute one step of a prepared statement. Returns true if a row is available.",
			},
			"send": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"stmt"},
				ReturnType: ast.TypeInt,
				CName:      "dex_db_send",
				Doc:        "Send a bound Postgres statement without waiting for it, and return a result handle for its rows, or -1. Statements sent on one connection before any of their results is read share one round trip; each is still its own transaction. The statement's bindings are cleared, so it can be bound and sent again at once. Read the result with db.next, db.col, db.affected and db.errorCode, and release it with db.free.",
			},
			"reset": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"stmt"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_reset",
				Doc:        "Reset a prepared statement for re-execution with new parameter bindings.",
			},
			"finalize": {
				Params:     []ast.Type{ast.TypeInt},
				ParamNames: []string{"stmt"},
				ReturnType: ast.TypeVoid,
				CName:      "dex_db_finalize",
				Doc:        "Finalize and free a prepared statement.",
			},
		},
		CFlags:   detectDbFlags(),
		CRuntime: dbRuntime,
	})
}
