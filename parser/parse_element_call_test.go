package parser

import (
	"strings"
	"testing"
)

// handlers[i](x) on one line ended the statement at the ] and read (x) as a
// statement of its own, so the call was dropped without a word. It is refused
// until calling an element is supported; a ( on the next line is still a
// statement of its own.
func TestCallingAnArrayElementIsRefused(t *testing.T) {
	for _, src := range []string{
		"fn main(): void {\n    fs[0](1)\n}\n",
		"fn main(): void {\n    holder.fs[0](1)\n}\n",
	} {
		errs := parseErrs(t, src)
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "cannot be called directly") {
			t.Errorf("%q: got %v", src, errs)
		}
	}

	if errs := parseErrs(t, "fn main(): void {\n    let a: int = xs[0]\n    (a)\n}\n"); len(errs) != 0 {
		t.Errorf("a ( on the next line is its own statement: %v", errs)
	}
}
