package lint

import (
	"strings"
	"testing"
)

func TestUnreachableAfterNeverCall(t *testing.T) {
	findings := assertRules(t, `
fn fail(m: string): never throws {
    throw Exception(m)
}

fn f(n: int): int throws {
    if (n > 0) {
        fail("positive")
        assert(false)
    }
    return 0
}

fn main(): void {
    try {
        assert(f(0) == 0)
    } catch (e: Exception) {
        assert(false)
    }
}
`, RuleUnreachable)
	if !strings.Contains(findings[0].Error(), "'fail()'") {
		t.Fatalf("finding should name the call: %s", findings[0].Error())
	}
}

// A never function's throw escapes through its declaration like any other,
// and a never function whose only exit is another never function's throw is
// not told its throws is unnecessary.
func TestNeverThrowsAreDeclared(t *testing.T) {
	assertRules(t, `
struct Invalid(message: string) {}

fn reject(m: string): never throws Invalid {
    throw Invalid(m)
}

fn rejectAll(): never throws Invalid {
    reject("all")
}

fn check(s: string?): string throws Invalid {
    if (s == null) {
        rejectAll()
    }
    return s
}

fn main(): void {
    try {
        assert(check("x") == "x")
    } catch (e: Invalid) {
        assert(false)
    }
}
`)
}

func TestNeverThrowsIsNeverUnnecessary(t *testing.T) {
	assertRules(t, `
import "os"

fn die(code: int): never throws {
    os.exit(code)
}

fn main(): void {
    try {
        die(0)
    } catch (e: Exception) {
        assert(false)
    }
}
`)
}
