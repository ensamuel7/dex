package pgtest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, name string, env ...string) {
	dir := t.TempDir()
	dex := filepath.Join(dir, "dex")
	if out, err := exec.Command("go", "build", "-o", dex, "..").CombinedOutput(); err != nil {
		t.Fatalf("build dex: %v\n%s", err, out)
	}
	src, _ := filepath.Abs(filepath.Join("testdata", name+".dx"))
	build := exec.Command(dex, "build", "--no-lint", "--no-format", src)
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, out)
	}
	cmd := exec.Command(filepath.Join(dir, "build", name))
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "ok") {
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
}

func TestPostgres(t *testing.T) {
	dsn := os.Getenv("DEX_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set DEX_TEST_POSTGRES to a database this test may create tables in")
	}
	run(t, "pg", "DATABASE_URL="+dsn, "DB_POOL_SIZE=1")
}

// queryParams and execParams through the per-connection statement cache, and
// with it turned off.
func TestPostgresStatementCache(t *testing.T) {
	dsn := os.Getenv("DEX_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set DEX_TEST_POSTGRES to a database this test may create tables in")
	}
	run(t, "pgcache", "DATABASE_URL="+dsn, "DB_POOL_SIZE=1")
	run(t, "pgcache", "DATABASE_URL="+dsn, "DB_POOL_SIZE=1", "DB_STATEMENT_CACHE=0")
}

// Prepared statements share the connection's statement cache: one prepared
// on the server per connection, however often it is prepared and finalized.
func TestPostgresPreparedStatements(t *testing.T) {
	dsn := os.Getenv("DEX_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set DEX_TEST_POSTGRES to a database this test may create tables in")
	}
	run(t, "pgprep", "DATABASE_URL="+dsn)
}

// LISTEN and db.notification: an empty wait, a NOTIFY from another
// connection, one held back until its transaction commits, and a shared
// handle wider than 16 connections.
func TestPostgresNotification(t *testing.T) {
	dsn := os.Getenv("DEX_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set DEX_TEST_POSTGRES to a database this test may create tables in")
	}
	run(t, "pgnotify", "DATABASE_URL="+dsn, "DB_POOL_SIZE=24")
}

func TestMySQL(t *testing.T) {
	dsn := os.Getenv("DEX_TEST_MYSQL")
	if dsn == "" {
		t.Skip("set DEX_TEST_MYSQL to a database this test may create tables in, as host=... port=... dbname=... user=... password=...")
	}
	run(t, "mysql", "MYSQL_DSN="+dsn)
}

func TestBcrypt(t *testing.T) {
	if exec.Command("pkg-config", "--exists", "libxcrypt").Run() != nil {
		t.Skip("bcrypt needs libxcrypt")
	}
	run(t, "bcrypt")
}
