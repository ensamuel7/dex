package codegen

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/resolve"
)

// A string literal evaluates to the same bytes every time, so it is emitted
// once as an immortal static (DEX_LIT_DEF in strings.c) instead of being
// malloc'd and copied at each evaluation. In a loop that turned one malloc and
// one free per iteration per literal into a pointer to .data.
//
// Ownership is deliberately left alone. isNewAlloc still answers true for a
// StringLit, so every retain and release codegen already emitted is still
// emitted — they are simply no-ops on an immortal object. That is what makes
// this safe to add without revisiting a single ownership decision: a literal
// that is over-released leaks nothing and a literal that is under-released
// frees nothing.

// collectStringLiterals assigns a pool symbol to every string literal in the
// program. It runs before any output is written, because the definitions are
// emitted with the string runtime and the use sites come later.
//
// The traversal goes through resolve.VisitFunctionBodies and resolve.VisitStmts
// rather than codegen's own scan pass: scan is a hand-written walker, and a
// literal it failed to reach would be referenced as a symbol that was never
// defined. litRef falls back for that case anyway, so a miss costs the
// optimisation rather than the build.
func (g *Generator) collectStringLiterals(program *ast.Program) {
	record := func(e ast.Expr) {
		lit, ok := e.(*ast.StringLit)
		if !ok {
			return
		}
		g.poolLiteral(lit.Value)
	}
	for i := range program.GlobalLets {
		resolve.VisitStmt(&program.GlobalLets[i], nil, record)
	}
	resolve.VisitFunctionBodies(program, func(fn *ast.Function) {
		resolve.VisitStmts(fn.Body, nil, record)
	})
}

// poolLiteral registers one value, if it can be pooled at all.
func (g *Generator) poolLiteral(value string) {
	if _, seen := g.litPool[value]; seen {
		return
	}
	// A literal holding a NUL (`\0`, `\x00`) is pooled like any other: the
	// pool takes its length from sizeof, so the NUL and what follows it are
	// kept, where a strlen would end the string there.
	g.litPool[value] = fmt.Sprintf("_dex_lit_%d", len(g.litOrder))
	g.litOrder = append(g.litOrder, value)
}

// litRef is the C expression for a string literal's value: the pooled static
// where there is one, and otherwise the allocating call that was emitted before
// this pass existed.
func (g *Generator) litRef(value string) string {
	if sym, ok := g.litPool[value]; ok {
		return fmt.Sprintf("DEX_LIT(%s)", sym)
	}
	// Measured with sizeof rather than strlen, for a literal holding a NUL.
	lit := cQuote(value)
	return fmt.Sprintf("dex_string_new(%s, sizeof(%s) - 1)", lit, lit)
}

// emitStringLitPool writes the definitions. Called with the string runtime,
// which defines DEX_LIT_DEF and the layout assertions behind it.
func (g *Generator) emitStringLitPool(out *strings.Builder) {
	if len(g.litOrder) == 0 {
		return
	}
	for _, value := range g.litOrder {
		out.WriteString(fmt.Sprintf("DEX_LIT_DEF(%s, %s);\n", g.litPool[value], cQuote(value)))
	}
	out.WriteString("\n")
}

// cQuote writes a Dex string's bytes as a C string literal. Go's %q is close
// but not C: its \x escapes are greedy in C, so "\x1f" followed by "abc" read
// as one escape there, and it writes a stray byte that is not UTF-8 in a form
// C does not share. A control byte, DEL, a NUL and a byte that is not part of
// a valid UTF-8 sequence are written as three octal digits, which C reads as
// exactly one byte whatever follows; valid UTF-8 is written as itself.
func cQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '?':
			// Two in a row could start a trigraph under a strict C standard.
			b.WriteString(`\?`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&b, "\\%03o", c)
				break
			}
			if c >= 0x80 {
				r, size := utf8.DecodeRuneInString(s[i:])
				if r == utf8.RuneError && size <= 1 {
					fmt.Fprintf(&b, "\\%03o", c)
					i++
					continue
				}
				b.WriteString(s[i : i+size])
				i += size
				continue
			}
			b.WriteByte(c)
		}
		i++
	}
	b.WriteByte('"')
	return b.String()
}
