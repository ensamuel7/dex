package format

import "github.com/ensamuel7/dex/token"

// dropRedundantTypeParens removes the parentheses around a function type that
// group nothing. They are needed only before a `[]` or `?`, which a function
// type's return type would otherwise take: `(fn(): T)[]` is an array of
// functions, `fn(): T[]` a function returning an array. Anywhere else
// `(fn(): T)` and `fn(): T` are the same type, and canonical form is the second.
//
// This is the one edit the formatter makes to the token stream, so Source
// verifies its output against the stream after this pass rather than before.
// It is safe on any input because a parenthesised `fn(...)` with no braces in
// it cannot be an expression: a lambda always has a body.
func dropRedundantTypeParens(toks []token.Token) []token.Token {
	drop := map[int]bool{}
	for i := 0; i+1 < len(toks); i++ {
		if toks[i].Kind != token.TokenLParen {
			continue
		}
		if k := toks[i+1].Kind; k != token.TokenFn && k != token.TokenFunction {
			continue
		}
		// `fn(fn(): int): int`: a parameter list whose first parameter is a
		// function type, not a group. So is a call's or a declaration's.
		if i > 0 {
			switch toks[i-1].Kind {
			case token.TokenFn, token.TokenFunction, token.TokenIdent, token.TokenGt:
				continue
			}
		}
		j := closingTypeParen(toks, i)
		if j < 0 || groupsArrayOrOptional(toks, j) {
			continue
		}
		drop[i], drop[j] = true, true
	}
	if len(drop) == 0 {
		return toks
	}

	out := make([]token.Token, 0, len(toks)-len(drop))
	for i, t := range toks {
		if !drop[i] {
			out = append(out, t)
		}
	}
	return out
}

// closingTypeParen is the `)` matching the `(` at open when everything between
// them can only be a type, or -1.
func closingTypeParen(toks []token.Token, open int) int {
	depth := 0
	for k := open; k < len(toks); k++ {
		switch toks[k].Kind {
		case token.TokenLParen:
			depth++
		case token.TokenRParen:
			depth--
			if depth == 0 {
				return k
			}
		default:
			if !inFunctionType(toks[k].Kind) {
				return -1
			}
		}
	}
	return -1
}

func groupsArrayOrOptional(toks []token.Token, close int) bool {
	if close+1 >= len(toks) {
		return false
	}
	switch toks[close+1].Kind {
	case token.TokenQuestion:
		return true
	case token.TokenLBracket:
		return close+2 < len(toks) && toks[close+2].Kind == token.TokenRBracket
	}
	return false
}

func inFunctionType(k token.TokenKind) bool {
	switch k {
	case token.TokenFn, token.TokenFunction, token.TokenColon, token.TokenLt, token.TokenGt,
		token.TokenWeak:
		return true
	}
	return isTypeToken(k)
}
