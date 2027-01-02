package lexer

import (
	"strings"
	"testing"

	"github.com/ensamuel7/dex/token"
)

func TestExponentLiterals(t *testing.T) {
	tests := map[string]string{
		"1e3":      "1e3",
		"1E+3":     "1E+3",
		"2.5e-3":   "2.5e-3",
		"1e21":     "1e21",
		"6.02e2_3": "6.02e23",
		"5e-324":   "5e-324",
	}
	for src, want := range tests {
		toks, err := New(src).Tokenize()
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if toks[0].Kind != token.TokenFloat || toks[0].Value != want || toks[0].Raw != src {
			t.Errorf("%s: got %v %q raw %q, want a float %q", src, toks[0].Kind, toks[0].Value, toks[0].Raw, want)
		}
		if toks[1].Kind != token.TokenEOF {
			t.Errorf("%s: left %v after the literal", src, toks[1].Kind)
		}
	}
}

func TestAnExponentNeedsDigits(t *testing.T) {
	for _, src := range []string{"1e", "1e+", "2.5E-", "1ex"} {
		_, err := New(src).Tokenize()
		if err == nil || !strings.Contains(err.Error(), "an exponent needs digits") {
			t.Errorf("%s: error = %v", src, err)
		}
	}
}

// A number keeps its source text, underscores included, for the formatter;
// its value has them removed, as before.
func TestNumbersKeepTheirSpelling(t *testing.T) {
	toks, err := New("1_000_000 2.5_0").Tokenize()
	if err != nil {
		t.Fatal(err)
	}
	if toks[0].Kind != token.TokenInt || toks[0].Value != "1000000" || toks[0].Raw != "1_000_000" {
		t.Errorf("int: %+v", toks[0])
	}
	if toks[1].Kind != token.TokenFloat || toks[1].Value != "2.50" || toks[1].Raw != "2.5_0" {
		t.Errorf("float: %+v", toks[1])
	}
}
