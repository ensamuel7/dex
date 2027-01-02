package lexer

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ensamuel7/dex/token"
)

type Lexer struct {
	source []rune
	pos    int
	line   int
	col    int
	file   string

	// KeepComments makes Tokenize emit a token.TokenComment for every line
	// comment instead of discarding it. The compiler leaves it off — a comment
	// is nothing the parser can use — and the formatter turns it on, because a
	// comment it never sees is a comment it deletes.
	KeepComments bool

	depth int
}

const maxInterpDepth = 100

func New(source string) *Lexer {
	return &Lexer{
		source: []rune(source),
		pos:    0,
		line:   1,
		col:    1,
	}
}

func NewWithFile(source, file string) *Lexer {
	return &Lexer{
		source: []rune(source),
		pos:    0,
		line:   1,
		col:    1,
		file:   file,
	}
}

func (l *Lexer) errPrefix() string {
	if l.file != "" {
		return l.file + ":"
	}
	return ""
}

func (l *Lexer) Tokenize() ([]token.Token, error) {
	var tokens []token.Token

	for {
		tokens = append(tokens, l.skipWhitespaceAndComments()...)

		if l.pos >= len(l.source) {
			tokens = append(tokens, token.Token{Kind: token.TokenEOF, Value: "", File: l.file, Line: l.line, Col: l.col})
			break
		}

		ch := l.source[l.pos]
		startLine := l.line
		startCol := l.col

		// Three-character tokens
		if l.pos+2 < len(l.source) {
			three := string(l.source[l.pos : l.pos+3])
			switch three {
			case "===":
				tokens = append(tokens, token.Token{Kind: token.TokenStrictEq, Value: "===", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				l.advance()
				continue
			case "!==":
				tokens = append(tokens, token.Token{Kind: token.TokenStrictNeq, Value: "!==", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				l.advance()
				continue
			}
		}

		// Two-character tokens
		if l.pos+1 < len(l.source) {
			two := string(l.source[l.pos : l.pos+2])
			switch two {
			case "=>":
				tokens = append(tokens, token.Token{Kind: token.TokenFatArrow, Value: "=>", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "++":
				tokens = append(tokens, token.Token{Kind: token.TokenPlusPlus, Value: "++", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "--":
				tokens = append(tokens, token.Token{Kind: token.TokenMinusMinus, Value: "--", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "+=":
				tokens = append(tokens, token.Token{Kind: token.TokenPlusAssign, Value: "+=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "-=":
				tokens = append(tokens, token.Token{Kind: token.TokenMinusAssign, Value: "-=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "*=":
				tokens = append(tokens, token.Token{Kind: token.TokenStarAssign, Value: "*=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "/=":
				tokens = append(tokens, token.Token{Kind: token.TokenSlashAssign, Value: "/=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "%=":
				tokens = append(tokens, token.Token{Kind: token.TokenModAssign, Value: "%=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "==":
				tokens = append(tokens, token.Token{Kind: token.TokenEq, Value: "==", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "!=":
				tokens = append(tokens, token.Token{Kind: token.TokenNeq, Value: "!=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "<=":
				tokens = append(tokens, token.Token{Kind: token.TokenLte, Value: "<=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case ">=":
				tokens = append(tokens, token.Token{Kind: token.TokenGte, Value: ">=", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "&&":
				tokens = append(tokens, token.Token{Kind: token.TokenAnd, Value: "&&", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			case "||":
				tokens = append(tokens, token.Token{Kind: token.TokenOr, Value: "||", File: l.file, Line: startLine, Col: startCol})
				l.advance()
				l.advance()
				continue
			}
		}

		// Single-character tokens
		switch ch {
		case '+':
			tokens = append(tokens, token.Token{Kind: token.TokenPlus, Value: "+", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '-':
			tokens = append(tokens, token.Token{Kind: token.TokenMinus, Value: "-", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '*':
			tokens = append(tokens, token.Token{Kind: token.TokenStar, Value: "*", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '/':
			tokens = append(tokens, token.Token{Kind: token.TokenSlash, Value: "/", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '=':
			tokens = append(tokens, token.Token{Kind: token.TokenAssign, Value: "=", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '!':
			tokens = append(tokens, token.Token{Kind: token.TokenBang, Value: "!", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '<':
			tokens = append(tokens, token.Token{Kind: token.TokenLt, Value: "<", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '>':
			tokens = append(tokens, token.Token{Kind: token.TokenGt, Value: ">", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '(':
			tokens = append(tokens, token.Token{Kind: token.TokenLParen, Value: "(", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case ')':
			tokens = append(tokens, token.Token{Kind: token.TokenRParen, Value: ")", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '{':
			tokens = append(tokens, token.Token{Kind: token.TokenLBrace, Value: "{", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '}':
			tokens = append(tokens, token.Token{Kind: token.TokenRBrace, Value: "}", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case ':':
			tokens = append(tokens, token.Token{Kind: token.TokenColon, Value: ":", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case ',':
			tokens = append(tokens, token.Token{Kind: token.TokenComma, Value: ",", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '.':
			tokens = append(tokens, token.Token{Kind: token.TokenDot, Value: ".", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '[':
			tokens = append(tokens, token.Token{Kind: token.TokenLBracket, Value: "[", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case ']':
			tokens = append(tokens, token.Token{Kind: token.TokenRBracket, Value: "]", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case ';':
			tokens = append(tokens, token.Token{Kind: token.TokenSemicolon, Value: ";", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '?':
			tokens = append(tokens, token.Token{Kind: token.TokenQuestion, Value: "?", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		case '&':
			tokens = append(tokens, token.Token{Kind: token.TokenAmpersand, Value: "&", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		}

		// A backtick string is raw: no escapes and no interpolation, and it may
		// span lines. It is a field tag after a field's type and a string
		// literal in an expression; either way what is written is what a
		// library reads, so an SQL fragment such as COALESCE(f.name, '') is
		// written exactly as it will be used.
		if ch == '`' {
			l.advance() // consume opening backtick
			start := l.pos
			for l.pos < len(l.source) && l.source[l.pos] != '`' {
				l.advance()
			}
			if l.pos >= len(l.source) {
				return nil, fmt.Errorf("%s%d:%d: unterminated raw string", l.errPrefix(), startLine, startCol)
			}
			value := string(l.source[start:l.pos])
			l.advance() // consume closing backtick
			tokens = append(tokens, token.Token{Kind: token.TokenTag, Value: value, File: l.file, Line: startLine, Col: startCol})
			continue
		}

		// String literals (with interpolation support)
		if ch == '"' {
			l.advance() // consume opening quote
			interpTokens, err := l.scanStringLiteral(startLine, startCol)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, interpTokens...)
			continue
		}

		// Char literals
		if ch == '\'' {
			l.advance() // consume opening quote
			if l.pos >= len(l.source) {
				return nil, fmt.Errorf("%s%d:%d: unterminated char literal", l.errPrefix(), startLine, startCol)
			}
			var charVal rune
			rawStart := l.pos
			if l.source[l.pos] == '\\' {
				l.advance() // consume backslash
				if l.pos >= len(l.source) {
					return nil, fmt.Errorf("%s%d:%d: unterminated char literal", l.errPrefix(), startLine, startCol)
				}
				escLine, escCol := l.line, l.col
				b, err := l.readEscape('\'', " in char literal")
				if err != nil {
					return nil, err
				}
				if len(b) != 1 {
					r, _ := utf8.DecodeRune(b)
					return nil, fmt.Errorf("%s%d:%d: a char is one byte, and U+%04X takes %d in UTF-8; write it in a string", l.errPrefix(), escLine, escCol, r, len(b))
				}
				charVal = rune(b[0])
			} else {
				charVal = l.source[l.pos]
				if charVal > 0x7f {
					return nil, fmt.Errorf("%s%d:%d: a char is one byte, and U+%04X takes %d in UTF-8; write it in a string", l.errPrefix(), l.line, l.col, charVal, utf8.RuneLen(charVal))
				}
				l.advance()
			}
			if l.pos >= len(l.source) || l.source[l.pos] != '\'' {
				return nil, fmt.Errorf("%s%d:%d: unterminated char literal", l.errPrefix(), startLine, startCol)
			}
			raw := string(l.source[rawStart:l.pos])
			l.advance() // consume closing quote
			tokens = append(tokens, token.Token{Kind: token.TokenChar, Value: string(charVal), File: l.file, Line: startLine, Col: startCol, Raw: raw})
			continue
		}

		// Annotation: #[...]
		if ch == '#' && l.pos+1 < len(l.source) && l.source[l.pos+1] == '[' {
			l.advance() // consume '#'
			l.advance() // consume '['
			bracketDepth := 1
			parenDepth := 0
			var content []rune
			for l.pos < len(l.source) && bracketDepth > 0 {
				c := l.source[l.pos]
				if c == '[' {
					bracketDepth++
				} else if c == '(' {
					parenDepth++
				} else if c == ')' {
					if parenDepth > 0 {
						parenDepth--
					}
				} else if c == ']' {
					if parenDepth > 0 {
						// inside parens, treat ']' as content
					} else {
						bracketDepth--
						if bracketDepth == 0 {
							break
						}
					}
				}
				content = append(content, c)
				l.advance()
			}
			if l.pos >= len(l.source) {
				return nil, fmt.Errorf("%s%d:%d: unterminated annotation", l.errPrefix(), startLine, startCol)
			}
			l.advance() // consume closing ']'
			tokens = append(tokens, token.Token{Kind: token.TokenAnnotation, Value: string(content), File: l.file, Line: startLine, Col: startCol})
			continue
		}

		// Percent operator
		if ch == '%' {
			tokens = append(tokens, token.Token{Kind: token.TokenPercent, Value: "%", File: l.file, Line: startLine, Col: startCol})
			l.advance()
			continue
		}

		// Numeric literals (int or float)
		if unicode.IsDigit(ch) {
			start := l.pos
			for l.pos < len(l.source) && (unicode.IsDigit(l.source[l.pos]) || l.source[l.pos] == '_') {
				l.advance()
			}
			isFloat := false
			// Check for decimal point (float literal)
			if l.pos < len(l.source) && l.source[l.pos] == '.' && l.pos+1 < len(l.source) && unicode.IsDigit(l.source[l.pos+1]) {
				isFloat = true
				l.advance() // consume '.'
				for l.pos < len(l.source) && (unicode.IsDigit(l.source[l.pos]) || l.source[l.pos] == '_') {
					l.advance()
				}
			}
			// An exponent, 1e21 or 2.5E-3, makes the literal a double. A
			// number is never followed directly by a letter in valid code,
			// so an e with no digits after it is a malformed literal rather
			// than a number and then the name e.
			if l.pos < len(l.source) && (l.source[l.pos] == 'e' || l.source[l.pos] == 'E') {
				at := l.pos + 1
				if at < len(l.source) && (l.source[at] == '+' || l.source[at] == '-') {
					at++
				}
				if at >= len(l.source) || !unicode.IsDigit(l.source[at]) {
					return nil, fmt.Errorf("%s%d:%d: an exponent needs digits: %s", l.errPrefix(), startLine, startCol, string(l.source[start:min(at, len(l.source))]))
				}
				for l.pos < at {
					l.advance()
				}
				for l.pos < len(l.source) && (unicode.IsDigit(l.source[l.pos]) || l.source[l.pos] == '_') {
					l.advance()
				}
				isFloat = true
			}
			raw := string(l.source[start:l.pos])
			value := strings.ReplaceAll(raw, "_", "")
			if isFloat {
				tokens = append(tokens, token.Token{Kind: token.TokenFloat, Value: value, Raw: raw, File: l.file, Line: startLine, Col: startCol})
				continue
			}
			tokens = append(tokens, token.Token{Kind: token.TokenInt, Value: value, Raw: raw, File: l.file, Line: startLine, Col: startCol})
			continue
		}

		// Identifiers and keywords
		if unicode.IsLetter(ch) || ch == '_' {
			start := l.pos
			for l.pos < len(l.source) && (unicode.IsLetter(l.source[l.pos]) || unicode.IsDigit(l.source[l.pos]) || l.source[l.pos] == '_') {
				l.advance()
			}
			value := string(l.source[start:l.pos])
			kind, isKeyword := token.Keywords[value]
			if !isKeyword {
				kind = token.TokenIdent
			}
			tokens = append(tokens, token.Token{Kind: kind, Value: value, File: l.file, Line: startLine, Col: startCol})
			continue
		}

		return nil, fmt.Errorf("%s%d:%d: unexpected character '%c'", l.errPrefix(), l.line, l.col, ch)
	}

	return tokens, nil
}

func (l *Lexer) advance() {
	if l.pos < len(l.source) {
		if l.source[l.pos] == '\n' {
			l.line++
			l.col = 1
		} else {
			l.col++
		}
		l.pos++
	}
}

// scanStringLiteral scans a string literal (opening quote already consumed).
// If the string contains ${...} interpolations, it emits InterpStringStart/Mid/End tokens
// with the interpolated expression tokens in between.
// If no interpolation, it emits a plain TokenString.
func (l *Lexer) scanStringLiteral(startLine, startCol int) ([]token.Token, error) {
	var tokens []token.Token
	var str []byte
	hasInterp := false
	isFirst := true
	rawStart := l.pos

	for l.pos < len(l.source) && l.source[l.pos] != '"' {
		// Check for ${
		if l.source[l.pos] == '$' && l.pos+1 < len(l.source) && l.source[l.pos+1] == '{' {
			hasInterp = true
			// Emit the text accumulated so far
			raw := string(l.source[rawStart:l.pos])
			if isFirst {
				tokens = append(tokens, token.Token{Kind: token.TokenInterpStringStart, Value: string(str), File: l.file, Line: startLine, Col: startCol, Raw: raw})
				isFirst = false
			} else {
				tokens = append(tokens, token.Token{Kind: token.TokenInterpStringMid, Value: string(str), File: l.file, Line: startLine, Col: startCol, Raw: raw})
			}
			str = nil
			l.advance() // consume '$'
			l.advance() // consume '{'

			// Tokenize the expression inside ${...} tracking brace depth
			braceDepth := 1
			for l.pos < len(l.source) && braceDepth > 0 {
				if l.source[l.pos] == '}' {
					braceDepth--
					if braceDepth == 0 {
						l.advance() // consume closing '}'
						break
					}
				}
				if l.source[l.pos] == '{' {
					braceDepth++
				}
				// We need to tokenize normally inside the interpolation.
				// Save position and use a sub-lexer approach: collect the expression source and tokenize it.
				// Actually, we can collect the expression characters and tokenize them separately.
				// Let's collect the raw source first.
				break // use the collect approach below
			}

			// Collect raw expression source between ${ and }
			if braceDepth > 0 {
				// Where the expression starts in the real file. The sub-lexer
				// below reads a detached substring, so without this every token
				// inside ${...} reports line 1 column 1 — and so does every
				// diagnostic about it.
				exprLine, exprCol := l.line, l.col
				exprStart, exprEnd := l.pos, l.pos
				for l.pos < len(l.source) && braceDepth > 0 {
					ch := l.source[l.pos]
					if ch == '{' {
						braceDepth++
					} else if ch == '}' {
						braceDepth--
						if braceDepth == 0 {
							exprEnd = l.pos
							l.advance() // consume closing '}'
							break
						}
					}
					l.advance()
				}
				if braceDepth > 0 {
					return nil, fmt.Errorf("%s%d:%d: unterminated string interpolation", l.errPrefix(), startLine, startCol)
				}
				if l.depth >= maxInterpDepth {
					return nil, fmt.Errorf("%s%d:%d: string interpolation nested too deep (more than %d levels)", l.errPrefix(), startLine, startCol, maxInterpDepth)
				}
				// Tokenize the expression
				subLexer := &Lexer{
					source:       l.source[exprStart:exprEnd],
					line:         exprLine,
					col:          exprCol,
					file:         l.file,
					KeepComments: l.KeepComments,
					depth:        l.depth + 1,
				}
				exprTokens, err := subLexer.Tokenize()
				if err != nil {
					return nil, err
				}
				// Append all tokens except EOF
				for _, t := range exprTokens {
					if t.Kind != token.TokenEOF {
						tokens = append(tokens, t)
					}
				}
			}
			rawStart = l.pos
			continue
		}

		// Handle escape sequences
		if l.source[l.pos] == '\\' && l.pos+1 < len(l.source) {
			l.advance()
			b, err := l.readEscape('"', "")
			if err != nil {
				return nil, err
			}
			str = append(str, b...)
		} else {
			str = utf8.AppendRune(str, l.source[l.pos])
			l.advance()
		}
	}

	if l.pos >= len(l.source) {
		return nil, fmt.Errorf("%s%d:%d: unterminated string literal", l.errPrefix(), startLine, startCol)
	}
	raw := string(l.source[rawStart:l.pos])
	l.advance() // consume closing quote

	if hasInterp {
		// Emit final text segment
		tokens = append(tokens, token.Token{Kind: token.TokenInterpStringEnd, Value: string(str), File: l.file, Line: startLine, Col: startCol, Raw: raw})
	} else {
		// No interpolation: emit plain string token
		tokens = append(tokens, token.Token{Kind: token.TokenString, Value: string(str), File: l.file, Line: startLine, Col: startCol, Raw: raw})
	}

	return tokens, nil
}

func (l *Lexer) readEscape(quote rune, where string) ([]byte, error) {
	line, col := l.line, l.col
	c := l.source[l.pos]
	l.advance()
	switch c {
	case quote:
		return []byte(string(quote)), nil
	case '\\':
		return []byte{'\\'}, nil
	case 'n':
		return []byte{'\n'}, nil
	case 't':
		return []byte{'\t'}, nil
	case 'r':
		return []byte{'\r'}, nil
	case '0':
		return []byte{0}, nil
	case 'x':
		if l.pos+1 >= len(l.source) || hexDigit(l.source[l.pos]) < 0 || hexDigit(l.source[l.pos+1]) < 0 {
			return nil, fmt.Errorf("%s%d:%d: \\x takes exactly two hex digits, as in \\x1f", l.errPrefix(), line, col)
		}
		b := byte(hexDigit(l.source[l.pos])<<4 | hexDigit(l.source[l.pos+1]))
		l.advance()
		l.advance()
		return []byte{b}, nil
	case 'u':
		if l.pos >= len(l.source) || l.source[l.pos] != '{' {
			return nil, fmt.Errorf("%s%d:%d: \\u takes a code point in braces, as in \\u{1f600}", l.errPrefix(), line, col)
		}
		l.advance()
		v, digits := 0, 0
		for l.pos < len(l.source) && l.source[l.pos] != '}' {
			d := hexDigit(l.source[l.pos])
			if d < 0 || digits == 6 {
				return nil, fmt.Errorf("%s%d:%d: \\u{...} takes one to six hex digits", l.errPrefix(), line, col)
			}
			v = v<<4 | d
			digits++
			l.advance()
		}
		if l.pos >= len(l.source) || digits == 0 {
			return nil, fmt.Errorf("%s%d:%d: \\u{...} takes one to six hex digits", l.errPrefix(), line, col)
		}
		l.advance()
		if v >= 0xD800 && v <= 0xDFFF {
			return nil, fmt.Errorf("%s%d:%d: \\u{%x} is a UTF-16 surrogate, not a character", l.errPrefix(), line, col, v)
		}
		if v > 0x10FFFF {
			return nil, fmt.Errorf("%s%d:%d: \\u{%x} is past U+10FFFF, the last code point", l.errPrefix(), line, col, v)
		}
		return utf8.AppendRune(nil, rune(v)), nil
	}
	return nil, fmt.Errorf("%s%d:%d: unknown escape sequence '\\%c'%s", l.errPrefix(), line, col, c, where)
}

func hexDigit(r rune) int {
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0')
	case r >= 'a' && r <= 'f':
		return int(r-'a') + 10
	case r >= 'A' && r <= 'F':
		return int(r-'A') + 10
	}
	return -1
}

// skipWhitespaceAndComments consumes the run of whitespace and line comments at
// the cursor. It returns the comments as tokens under KeepComments and nothing
// otherwise, so the two modes differ in what is kept rather than in what is read.
func (l *Lexer) skipWhitespaceAndComments() []token.Token {
	var comments []token.Token

	for l.pos < len(l.source) {
		ch := l.source[l.pos]

		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			l.advance()
			continue
		}

		// Line comments
		if ch == '/' && l.pos+1 < len(l.source) && l.source[l.pos+1] == '/' {
			startLine, startCol := l.line, l.col
			start := l.pos
			for l.pos < len(l.source) && l.source[l.pos] != '\n' {
				l.advance()
			}
			if l.KeepComments {
				// The value is the whole comment, '//' included: the formatter
				// reprints it verbatim rather than reassembling a marker it
				// would have to guess the width of ('//', '///', '//!').
				text := strings.TrimRight(string(l.source[start:l.pos]), " \t\r")
				comments = append(comments, token.Token{Kind: token.TokenComment, Value: text, File: l.file, Line: startLine, Col: startCol})
			}
			continue
		}

		break
	}

	return comments
}
