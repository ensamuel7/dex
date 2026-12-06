package checker

import (
	"sort"

	"github.com/ensamuel7/dex/ast"
)

// didYouMean is "; did you mean 'x'?" for the candidate closest to name, or ""
// when none is close enough to be the name that was meant.
func didYouMean(name string, candidates []string) string {
	best, bestDist := "", -1
	for _, cand := range candidates {
		if cand == name {
			continue
		}
		d := editDistance(name, cand)
		if bestDist < 0 || d < bestDist || d == bestDist && cand < best {
			best, bestDist = cand, d
		}
	}
	if bestDist < 0 || !closeEnough(name, best, bestDist) {
		return ""
	}
	return "; did you mean '" + best + "'?"
}

// A third of the longer name, at least one edit: "titel" for "title", "nme"
// for "name", but not "id" for "at".
func closeEnough(name, cand string, d int) bool {
	longest := len(name)
	if len(cand) > longest {
		longest = len(cand)
	}
	limit := longest / 3
	if limit < 1 {
		limit = 1
	}
	return d <= limit && d < len(name)
}

// editDistance counts the insertions, deletions, substitutions and swaps of
// two neighbouring letters between a and b, ignoring case.
func editDistance(a, b string) int {
	ra, rb := []rune(lower(a)), []rune(lower(b))
	prev2 := make([]int, len(rb)+1)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(rb)]
}

func lower(s string) string {
	out := []rune(s)
	for i, r := range out {
		if r >= 'A' && r <= 'Z' {
			out[i] = r + ('a' - 'A')
		}
	}
	return string(out)
}

func fieldNames(def *ast.StructDef) []string {
	names := make([]string, 0, len(def.Fields))
	for _, f := range def.Fields {
		names = append(names, f.Name)
	}
	return names
}

// memberNames is every field and method a struct value can be followed by.
func (c *Checker) memberNames(def *ast.StructDef) []string {
	names := fieldNames(def)
	methods := make([]string, 0, len(c.structMethods[def.Name]))
	for m := range c.structMethods[def.Name] {
		methods = append(methods, m)
	}
	sort.Strings(methods)
	names = append(names, methods...)
	for _, g := range def.GenericMethods {
		names = append(names, g.Name)
	}
	return names
}

// methodNames is a struct's methods, and its fields that hold a function.
func (c *Checker) methodNames(def *ast.StructDef) []string {
	var names []string
	for m := range c.structMethods[def.Name] {
		names = append(names, m)
	}
	for _, g := range def.GenericMethods {
		names = append(names, g.Name)
	}
	for _, f := range def.Fields {
		if ast.IsFuncType(f.Type) {
			names = append(names, f.Name)
		}
	}
	sort.Strings(names)
	return names
}
