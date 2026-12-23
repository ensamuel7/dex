// Package format is `dex format`: one canonical shape for a .dx file, so that how
// code is laid out stops being a thing anyone decides.
//
// It works on the token stream rather than the AST, and that is the whole
// design. An AST printer has to know all forty-nine statement and expression
// kinds, and every kind it does not know is code it silently drops — a
// formatter that loses a line is worse than no formatter. A token printer can
// only ever lay the same tokens out differently, and Source proves it did
// exactly that by re-lexing its own output and comparing the two streams before
// returning (verify). A bug here is therefore a formatting bug, never a
// deletion. The one exception is a pair of parentheses around a function type
// that groups nothing, which dropRedundantTypeParens removes before printing.
//
// Newlines are not significant to the DexLang grammar — the lexer discards them
// without emitting a token — so every break this package makes or removes is
// cosmetic by construction. That is why it is allowed to join lines that fit.
package format

import (
	"strings"
	"unicode/utf8"

	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/token"
)

const (
	// LineWidth is the column a group is allowed to reach before it breaks.
	// Wider than gofmt has any opinion about, because the complaint this
	// formatter answers was lines cut off far earlier than they needed to be.
	// 120 keeps a declaration whose type is module-qualified on one line,
	// which is most of them in a real codebase.
	LineWidth = 120

	// IndentWidth is one level of indentation, matching the existing corpus.
	IndentWidth = 4

	// MinChainLinks is how many `.method(..)` links a chain needs, after its
	// head, before a chain that does not fit is broken at its dots. Prettier
	// waits for three; builder chains here are commonly two or three links,
	// and two already read better one per line than opened at a bracket.
	MinChainLinks = 2

	// MinChainCalls is how many calls make a chain that is broken one call
	// per line even when it fits on one.
	MinChainCalls = 3
)

// Source formats one file's worth of DexLang source. The returned text ends in
// exactly one newline. An error means either the file does not lex or the
// formatter failed its own equivalence check, and in both cases the caller
// should leave the file alone.
func Source(src, filename string) (string, error) {
	lx := lexer.NewWithFile(src, filename)
	lx.KeepComments = true
	raw, err := lx.Tokenize()
	if err != nil {
		return "", err
	}

	raw = dropRedundantTypeParens(raw)
	out := newPrinter(collapse(raw)).run()

	if err := verify(raw, out, filename); err != nil {
		return "", err
	}
	return out, nil
}

// item is one printable unit: a token with its text already rendered. An
// interpolated string is several tokens in the stream and one item here, so the
// printer never has to reason about a literal's interior.
type item struct {
	kind token.TokenKind
	text string
	line int
	end  int
}

func newItem(kind token.TokenKind, text string, line int) item {
	return item{kind: kind, text: text, line: line, end: line + strings.Count(text, "\n")}
}

func (it item) width() int { return utf8.RuneCountInString(it.text) }

// collapse renders each token and folds an interpolated string's start/expr/mid/
// end run back into the single literal it was written as. The run is nestable —
// an interpolation can contain a string that interpolates — so it recurses.
func collapse(raw []token.Token) []item {
	var items []item
	i := 0
	for i < len(raw) {
		t := raw[i]
		if t.Kind == token.TokenEOF {
			break
		}
		if t.Kind == token.TokenInterpStringStart {
			text, next := renderInterp(raw, i)
			items = append(items, newItem(token.TokenString, text, t.Line))
			i = next
			continue
		}
		kind := t.Kind
		// A word keyword after a dot or after fn is a member's name —
		// t.default("x"), fn string(...) in a struct body — and is laid out as
		// the identifier it is there, not as `default (` or `if (`.
		if token.IsWordKeyword(kind) && len(items) > 0 {
			switch items[len(items)-1].kind {
			case token.TokenDot, token.TokenFn, token.TokenFunction:
				kind = token.TokenIdent
			}
		}
		items = append(items, newItem(kind, render(t), t.Line))
		i++
	}
	return items
}

// renderInterp reassembles "text${expr}text" from the run starting at lo, and
// returns the index just past the run's end token. The expressions inside are
// printed flat: an interpolation is a literal, and a line break inside one
// reads as a mistake even when it fits.
func renderInterp(raw []token.Token, lo int) (string, int) {
	var b strings.Builder
	b.WriteByte('"')
	b.WriteString(literalText(raw[lo], escapeString))

	i := lo + 1
	for i < len(raw) {
		switch raw[i].Kind {
		case token.TokenInterpStringMid:
			b.WriteString("}")
			b.WriteString(literalText(raw[i], escapeString))
			b.WriteString("${")
			i++
			continue
		case token.TokenInterpStringEnd:
			b.WriteString("}")
			b.WriteString(literalText(raw[i], escapeString))
			b.WriteByte('"')
			return b.String(), i + 1
		case token.TokenInterpStringStart:
			// A nested interpolated string inside the expression.
			inner, next := renderInterp(raw, i)
			b.WriteString(inner)
			i = next
			continue
		}
		// An expression token. The "${" belongs ahead of the first one.
		if i == lo+1 {
			b.WriteString("${")
		}
		sub := collapse(raw[i : i+1])
		if len(sub) == 1 {
			if needsSpaceBefore(raw, i) {
				b.WriteByte(' ')
			}
			b.WriteString(sub[0].text)
		}
		i++
	}
	b.WriteByte('"')
	return b.String(), i
}

// needsSpaceBefore is the spacing rule used inside an interpolation, where the
// printer's precomputed tables are not available. Interpolated expressions are
// short — a name, a field, a call — so a plain "space between two words" test
// covers them.
func needsSpaceBefore(raw []token.Token, i int) bool {
	if i == 0 {
		return false
	}
	prev, cur := raw[i-1].Kind, raw[i].Kind
	if prev == token.TokenInterpStringStart || prev == token.TokenInterpStringMid {
		return false
	}
	switch cur {
	case token.TokenLParen, token.TokenRParen, token.TokenLBracket, token.TokenRBracket,
		token.TokenComma, token.TokenDot, token.TokenColon:
		return false
	}
	switch prev {
	case token.TokenLParen, token.TokenLBracket, token.TokenDot, token.TokenBang:
		return false
	}
	return true
}

func render(t token.Token) string {
	switch t.Kind {
	case token.TokenString:
		return `"` + literalText(t, escapeString) + `"`
	case token.TokenChar:
		return "'" + literalText(t, escapeChar) + "'"
	case token.TokenTag:
		return "`" + t.Value + "`"
	case token.TokenAnnotation:
		return "#[" + t.Value + "]"
	case token.TokenComment:
		return t.Value
	case token.TokenIdent, token.TokenInt, token.TokenFloat:
		return t.Value
	}
	if t.Value != "" {
		return t.Value
	}
	return t.Kind.String()
}

// literalText is a string or char literal's text as it was written, so an
// escape keeps its spelling: `\u{e9}` stays `\u{e9}`, where re-escaping the
// decoded value would write é. A literal newline, tab or carriage return is
// still written as its escape, as escape always did. A token with no source
// text falls back to escape.
func literalText(t token.Token, escape func(string) string) string {
	if t.Raw == "" {
		return escape(t.Value)
	}
	if !strings.ContainsAny(t.Raw, "\n\t\r") {
		return t.Raw
	}
	return strings.NewReplacer("\n", `\n`, "\t", `\t`, "\r", `\r`).Replace(t.Raw)
}

// escapeString re-escapes a decoded literal. These are the escapes the lexer
// accepts, and the list has to follow it: a raw carriage return lexes to the
// same value, so verify cannot see one written back unescaped, but an editor or
// git's line-ending conversion will strip it.
func escapeString(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func escapeChar(s string) string {
	switch s {
	case `\`:
		return `\\`
	case "'":
		return `\'`
	case "\n":
		return `\n`
	case "\t":
		return `\t`
	case "\r":
		return `\r`
	}
	return s
}
