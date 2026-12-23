package parser

import (
	"testing"

	"github.com/ensamuel7/dex/ast"
)

// An element assigned through a path binds the path once and assigns through
// the local, so the path is read before the index and the value.
func TestElementAssignedThroughAPath(t *testing.T) {
	for _, src := range []string{
		`self.vals[i] = v`,
		`o.vals[i] = v`,
		`o.inner.vals[next()] = v`,
		`self.counts["k"] = 1`,
		`make()[0] = v`,
	} {
		block, ok := parseStmt(t, src).(*ast.BlockStmt)
		if !ok || len(block.Stmts) != 2 {
			t.Fatalf("%s: want a two-statement block, got %#v", src, parseStmt(t, src))
		}
		let, ok := block.Stmts[0].(*ast.LetStmt)
		if !ok {
			t.Fatalf("%s: want the path bound first, got %T", src, block.Stmts[0])
		}
		assign, ok := block.Stmts[1].(*ast.IndexAssignStmt)
		if !ok {
			t.Fatalf("%s: want an index assignment, got %T", src, block.Stmts[1])
		}
		if id, ok := assign.Array.(*ast.Ident); !ok || id.Name != let.Name {
			t.Fatalf("%s: the assignment must go through %s, got %#v", src, let.Name, assign.Array)
		}
	}
}

// A field of an element reached through a path is the copy-out, set,
// write-back an element of a named array gets, behind the path's binding.
func TestElementFieldAssignedThroughAPath(t *testing.T) {
	for _, src := range []string{
		`self.cells[i].x = v`,
		`o.inner.cells[next()].label = "x"`,
	} {
		block, ok := parseStmt(t, src).(*ast.BlockStmt)
		if !ok || len(block.Stmts) != 5 {
			t.Fatalf("%s: want a five-statement block, got %#v", src, parseStmt(t, src))
		}
		if _, ok := block.Stmts[3].(*ast.FieldAssignStmt); !ok {
			t.Fatalf("%s: want the field set on the copy, got %T", src, block.Stmts[3])
		}
		if _, ok := block.Stmts[4].(*ast.IndexAssignStmt); !ok {
			t.Fatalf("%s: want the copy written back, got %T", src, block.Stmts[4])
		}
	}
}
