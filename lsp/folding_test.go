package lsp

import "testing"

func hasRange(ranges []FoldingRange, start, end int, kind string) bool {
	for _, r := range ranges {
		if r.StartLine == start && r.EndLine == end && r.Kind == kind {
			return true
		}
	}
	return false
}

func TestFoldingAFunctionWithSeveralIfsFoldsWhole(t *testing.T) {
	src := `import "fmt"
import "json"
import "@/app/models/user" as "User"

// Says hello, a line at a time,
// to whoever asks.
fn greet(name: string): void {
    if (name.isEmpty()) {
        return
    }

    if (name == "}") {
        fmt.println("brace")
    }

    let tags: string[] = [
        "a",
        "b"
    ]
    fmt.println(name)
}

const SQL: string = ` + "`" + `
    SELECT 1
    FROM users
` + "`" + `
`
	ranges := foldingRanges(src)

	if !hasRange(ranges, 0, 2, "imports") {
		t.Errorf("imports not one range: %+v", ranges)
	}
	if !hasRange(ranges, 4, 5, "comment") {
		t.Errorf("comment run not folded: %+v", ranges)
	}
	if !hasRange(ranges, 6, 19, "") {
		t.Errorf("function does not fold to the line before its closing brace: %+v", ranges)
	}
	if !hasRange(ranges, 7, 8, "") || !hasRange(ranges, 11, 12, "") {
		t.Errorf("if blocks not folded: %+v", ranges)
	}
	if !hasRange(ranges, 15, 17, "") {
		t.Errorf("array literal not folded: %+v", ranges)
	}
	if !hasRange(ranges, 22, 24, "") {
		t.Errorf("backtick SQL not folded: %+v", ranges)
	}
}

func TestFoldingIgnoresOneLineBlocksAndBrokenSource(t *testing.T) {
	if r := foldingRanges("fn f(): int { return 1 }\n"); len(r) != 0 {
		t.Errorf("one-line block folded: %+v", r)
	}
	if r := foldingRanges("fn f(): void {\n    let s: string = \"open\n"); r == nil {
		t.Errorf("broken source should give an empty list, not nil")
	}
}
