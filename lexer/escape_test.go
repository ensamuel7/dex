package lexer

import (
	"strings"
	"testing"

	"github.com/ensamuel7/dex/token"
)

func TestStringEscapes(t *testing.T) {
	tests := map[string]string{
		`"\u{1f}"`:     "\x1f",
		`"\u{e9}"`:     "é",
		`"\u{1F600}"`:  "\U0001F600",
		`"\u{10FFFF}"`: "\U0010FFFF",
		`"\x1b[0m"`:    "\x1b[0m",
		`"\x1fabc"`:    "\x1fabc",
		`"\xe9"`:       "\xe9",
		`"a\0b"`:       "a\x00b",
		`"\n\t\r\\\""`: "\n\t\r\\\"",
	}
	for src, want := range tests {
		toks, err := New(src).Tokenize()
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if toks[0].Kind != token.TokenString || toks[0].Value != want {
			t.Errorf("%s: got %q, want %q", src, toks[0].Value, want)
		}
		if toks[0].Raw != src[1:len(src)-1] {
			t.Errorf("%s: raw %q", src, toks[0].Raw)
		}
	}
}

func TestEscapesInInterpolatedStrings(t *testing.T) {
	toks, err := New(`"\u{e9}${x}\x1f${y}\0"`).Tokenize()
	if err != nil {
		t.Fatal(err)
	}
	var parts, raws []string
	for _, tok := range toks {
		switch tok.Kind {
		case token.TokenInterpStringStart, token.TokenInterpStringMid, token.TokenInterpStringEnd:
			parts = append(parts, tok.Value)
			raws = append(raws, tok.Raw)
		}
	}
	if strings.Join(parts, "|") != "é|\x1f|\x00" || strings.Join(raws, "|") != `\u{e9}|\x1f|\0` {
		t.Fatalf("parts %q, raws %q", parts, raws)
	}
}

func TestCharEscapes(t *testing.T) {
	tests := map[string]rune{
		`'\x1f'`:   0x1f,
		`'\xff'`:   0xff,
		`'\0'`:     0,
		`'\u{41}'`: 'A',
		`'\''`:     '\'',
	}
	for src, want := range tests {
		toks, err := New(src).Tokenize()
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if got := []rune(toks[0].Value); len(got) != 1 || got[0] != want {
			t.Errorf("%s: got %q, want %q", src, toks[0].Value, want)
		}
		if toks[0].Raw != src[1:len(src)-1] {
			t.Errorf("%s: raw %q", src, toks[0].Raw)
		}
	}
}

func TestRefusedEscapes(t *testing.T) {
	tests := map[string]string{
		`"\x1"`:         "exactly two hex digits",
		`"\xg0"`:        "exactly two hex digits",
		`"\u1f"`:        "code point in braces",
		`"\u{}"`:        "one to six hex digits",
		`"\u{1234567}"`: "one to six hex digits",
		`"\u{12"`:       "one to six hex digits",
		`"\u{d800}"`:    "surrogate",
		`"\u{110000}"`:  "past U+10FFFF",
		`"\q"`:          "unknown escape sequence '\\q'",
		`'\u{e9}'`:      "a char is one byte, and U+00E9 takes 2",
		`'é'`:           "a char is one byte, and U+00E9 takes 2",
		`'\q'`:          "unknown escape sequence '\\q' in char literal",
	}
	for src, want := range tests {
		_, err := New(src).Tokenize()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want an error containing %q, got %v", src, want, err)
		}
	}
}
