package parser

import (
	"testing"

	"github.com/ensamuel7/dex/ast"
)

func TestElementAssignedThroughAPathThatRunsNoCode(t *testing.T) {
	for _, src := range []string{
		`self.vals[i] = v`,
		`o.inner.vals[i + 1] = v * 2`,
		`self.counts["k"] = self.counts["k"] + 1`,
	} {
		assign, ok := parseStmt(t, src).(*ast.IndexAssignStmt)
		if !ok {
			t.Fatalf("%s: want a direct index assignment, got %#v", src, parseStmt(t, src))
		}
		if _, ok := assign.Array.(*ast.FieldAccessExpr); !ok {
			t.Fatalf("%s: want the path as the array, got %#v", src, assign.Array)
		}
	}
}

func TestElementAssignedThroughAPathThatCallsBindsIt(t *testing.T) {
	for _, src := range []string{
		`o.inner.vals[next()] = v`,
		`self.vals[i] = f()`,
		`self.names[i] = "${f()}"`,
		`self.chans[i] = spawn { send(1) }`,
		`make()[0] = v`,
		`self.rows[0].vals[i] = v`,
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

func TestElementFieldAssignedThroughAPath(t *testing.T) {
	tests := []struct {
		src   string
		stmts int
	}{
		{`self.cells[i].x = v`, 4},
		{`o.inner.cells[next()].label = "x"`, 6},
		{`cells[i].leaf.n = v`, 4},
		{`o.rows[i].first.leaf.n = v`, 4},
		{`cells[i].leaf.n = f()`, 5},
	}
	for _, tt := range tests {
		block, ok := parseStmt(t, tt.src).(*ast.BlockStmt)
		if !ok || len(block.Stmts) != tt.stmts {
			t.Fatalf("%s: want a %d-statement block, got %#v", tt.src, tt.stmts, parseStmt(t, tt.src))
		}
		n := len(block.Stmts)
		if _, ok := block.Stmts[n-2].(*ast.FieldAssignStmt); !ok {
			t.Fatalf("%s: want the field set on the copy, got %T", tt.src, block.Stmts[n-2])
		}
		if _, ok := block.Stmts[n-1].(*ast.IndexAssignStmt); !ok {
			t.Fatalf("%s: want the copy written back, got %T", tt.src, block.Stmts[n-1])
		}
	}
}

func TestFieldOfAFieldIsAssigned(t *testing.T) {
	assign, ok := parseStmt(t, `o.inner.leaf.x = v + 1`).(*ast.FieldAssignStmt)
	if !ok {
		t.Fatalf("want a field assignment, got %#v", parseStmt(t, `o.inner.leaf.x = v + 1`))
	}
	if obj, ok := assign.Object.(*ast.FieldAccessExpr); !ok || obj.Field != "leaf" || assign.Field != "x" {
		t.Fatalf("want o.inner.leaf as the object and x as the field, got %#v . %s", assign.Object, assign.Field)
	}
	block, ok := parseStmt(t, `o.inner.x = f()`).(*ast.BlockStmt)
	if !ok || len(block.Stmts) != 2 {
		t.Fatalf("want the value bound before the write, got %#v", parseStmt(t, `o.inner.x = f()`))
	}
	if _, ok := block.Stmts[1].(*ast.FieldAssignStmt); !ok {
		t.Fatalf("want a field assignment second, got %T", block.Stmts[1])
	}
}

func TestElementFieldPathSetsTheLastFieldOnTheCopy(t *testing.T) {
	block := parseStmt(t, `o.rows[i].first.leaf.n = v`).(*ast.BlockStmt)
	set := block.Stmts[2].(*ast.FieldAssignStmt)
	leaf, ok := set.Object.(*ast.FieldAccessExpr)
	if !ok || leaf.Field != "leaf" || set.Field != "n" {
		t.Fatalf("want elem.first.leaf . n, got %#v . %s", set.Object, set.Field)
	}
	first, ok := leaf.Object.(*ast.FieldAccessExpr)
	if !ok || first.Field != "first" {
		t.Fatalf("want elem.first under leaf, got %#v", leaf.Object)
	}
	if _, ok := first.Object.(*ast.Ident); !ok {
		t.Fatalf("want the element copy at the root, got %#v", first.Object)
	}
}
