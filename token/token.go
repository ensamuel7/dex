package token

import "fmt"

type TokenKind int

const (
	TokenFn TokenKind = iota
	TokenFunction
	TokenLet
	TokenConst
	TokenReturn
	TokenIf
	TokenElse
	TokenWhile
	TokenTrue
	TokenFalse
	TokenImport
	TokenStruct
	TokenBreak
	TokenContinue
	TokenFor
	TokenForeach
	TokenAs
	TokenIntKw
	TokenBool
	TokenStringKw
	TokenLong
	TokenDouble
	TokenVoid
	TokenIdent
	TokenInt
	TokenFloat
	TokenString
	// TokenTag is a backtick-delimited raw string: a field tag after a field's
	// type, opaque metadata the compiler stores and never interprets, and a
	// string literal in an expression. Raw — no escape sequences and no
	// interpolation — so it can hold the quotes and backslashes SQL needs.
	TokenTag
	TokenPercent
	TokenPlus
	TokenMinus
	TokenStar
	TokenSlash
	TokenEq
	TokenNeq
	TokenStrictEq
	TokenStrictNeq
	TokenLt
	TokenGt
	TokenLte
	TokenGte
	TokenAnd
	TokenOr
	TokenAssign
	TokenBang
	TokenLParen
	TokenRParen
	TokenLBrace
	TokenRBrace
	TokenColon
	TokenComma
	TokenDot
	TokenLBracket
	TokenRBracket
	TokenSemicolon
	TokenPlusPlus
	TokenMinusMinus
	TokenPlusAssign
	TokenMinusAssign
	TokenStarAssign
	TokenSlashAssign
	TokenModAssign
	TokenPublic
	TokenPrivate
	TokenSpawn
	TokenChan
	TokenCharKw
	TokenChar
	TokenAnnotation
	TokenWeak
	TokenQuestion
	TokenNull
	TokenAmpersand
	TokenTry
	TokenCatch
	TokenFinally
	TokenThrow
	TokenSwitch
	TokenCase
	TokenDefault
	TokenEnum
	TokenMap
	TokenInterpStringStart // text before first ${ in interpolated string
	TokenInterpStringMid   // text between } and next ${ in interpolated string
	TokenInterpStringEnd   // text after last } to closing " in interpolated string
	TokenMatch
	TokenFatArrow // =>
	TokenInterface
	TokenDefer
	TokenMutex
	TokenThrows // `throws` in a signature — the effect, not the `throw` statement
	TokenExternal
	// TokenComment is emitted only in the lexer's KeepComments mode, which the
	// formatter uses and the compiler does not: a comment the parser had to skip
	// over is a comment the formatter would delete.
	TokenComment
	TokenEOF
)

type Token struct {
	Kind  TokenKind
	Value string
	File  string
	Line  int
	Col   int
	// Raw is a string or char literal's text as written between its
	// delimiters, escapes unexpanded, for the formatter to print back: Value
	// is decoded, and re-escaping it cannot tell `\u{e9}` from a written é.
	// Empty for every other kind, and for a token not read from source.
	Raw string
}

func (k TokenKind) String() string {
	switch k {
	case TokenFn:
		return "fn"
	case TokenFunction:
		return "function"
	case TokenLet:
		return "let"
	case TokenConst:
		return "const"
	case TokenReturn:
		return "return"
	case TokenIf:
		return "if"
	case TokenElse:
		return "else"
	case TokenWhile:
		return "while"
	case TokenTrue:
		return "true"
	case TokenFalse:
		return "false"
	case TokenImport:
		return "import"
	case TokenStruct:
		return "struct"
	case TokenBreak:
		return "break"
	case TokenContinue:
		return "continue"
	case TokenFor:
		return "for"
	case TokenForeach:
		return "foreach"
	case TokenAs:
		return "as"
	case TokenIntKw:
		return "int"
	case TokenBool:
		return "bool"
	case TokenStringKw:
		return "string"
	case TokenLong:
		return "long"
	case TokenDouble:
		return "double"
	case TokenVoid:
		return "void"
	case TokenIdent:
		return "identifier"
	case TokenInt:
		return "integer literal"
	case TokenFloat:
		return "float literal"
	case TokenString:
		return "string literal"
	case TokenTag:
		return "field tag"
	case TokenPercent:
		return "%"
	case TokenPlus:
		return "+"
	case TokenMinus:
		return "-"
	case TokenStar:
		return "*"
	case TokenSlash:
		return "/"
	case TokenEq:
		return "=="
	case TokenNeq:
		return "!="
	case TokenStrictEq:
		return "==="
	case TokenStrictNeq:
		return "!=="
	case TokenLt:
		return "<"
	case TokenGt:
		return ">"
	case TokenLte:
		return "<="
	case TokenGte:
		return ">="
	case TokenAnd:
		return "&&"
	case TokenOr:
		return "||"
	case TokenAssign:
		return "="
	case TokenBang:
		return "!"
	case TokenLParen:
		return "("
	case TokenRParen:
		return ")"
	case TokenLBrace:
		return "{"
	case TokenRBrace:
		return "}"
	case TokenColon:
		return ":"
	case TokenComma:
		return ","
	case TokenDot:
		return "."
	case TokenLBracket:
		return "["
	case TokenRBracket:
		return "]"
	case TokenSemicolon:
		return ";"
	case TokenPlusPlus:
		return "++"
	case TokenMinusMinus:
		return "--"
	case TokenPlusAssign:
		return "+="
	case TokenMinusAssign:
		return "-="
	case TokenStarAssign:
		return "*="
	case TokenSlashAssign:
		return "/="
	case TokenModAssign:
		return "%="
	case TokenPublic:
		return "public"
	case TokenPrivate:
		return "private"
	case TokenSpawn:
		return "spawn"
	case TokenChan:
		return "chan"
	case TokenCharKw:
		return "char"
	case TokenChar:
		return "char literal"
	case TokenAnnotation:
		return "annotation"
	case TokenWeak:
		return "weak"
	case TokenQuestion:
		return "?"
	case TokenNull:
		return "null"
	case TokenAmpersand:
		return "&"
	case TokenTry:
		return "try"
	case TokenCatch:
		return "catch"
	case TokenFinally:
		return "finally"
	case TokenThrow:
		return "throw"
	case TokenThrows:
		return "throws"
	case TokenSwitch:
		return "switch"
	case TokenCase:
		return "case"
	case TokenDefault:
		return "default"
	case TokenEnum:
		return "enum"
	case TokenMap:
		return "map"
	case TokenInterpStringStart:
		return "interp string start"
	case TokenInterpStringMid:
		return "interp string mid"
	case TokenInterpStringEnd:
		return "interp string end"
	case TokenMatch:
		return "match"
	case TokenFatArrow:
		return "=>"
	case TokenInterface:
		return "interface"
	case TokenDefer:
		return "defer"
	case TokenMutex:
		return "mutex"
	case TokenExternal:
		return "external"
	case TokenComment:
		return "comment"
	case TokenEOF:
		return "end of file"
	default:
		return fmt.Sprintf("token(%d)", int(k))
	}
}

// IsWordKeyword reports whether kind is one of the lexer's keywords — every one
// of which is spelled as a plain word (string, int, default, if, null...). Such
// a word is accepted where only a member name can stand: a method declared in a
// struct body, and the name after a dot. There it cannot be read as the keyword,
// so a fluent builder may call its steps t.string("email").default("x").
func IsWordKeyword(kind TokenKind) bool {
	return wordKeywords[kind]
}

var wordKeywords = func() map[TokenKind]bool {
	m := make(map[TokenKind]bool, len(Keywords))
	for _, k := range Keywords {
		m[k] = true
	}
	return m
}()

var Keywords = map[string]TokenKind{
	"fn":        TokenFn,
	"function":  TokenFunction,
	"let":       TokenLet,
	"const":     TokenConst,
	"return":    TokenReturn,
	"if":        TokenIf,
	"else":      TokenElse,
	"while":     TokenWhile,
	"true":      TokenTrue,
	"false":     TokenFalse,
	"import":    TokenImport,
	"struct":    TokenStruct,
	"break":     TokenBreak,
	"continue":  TokenContinue,
	"for":       TokenFor,
	"foreach":   TokenForeach,
	"as":        TokenAs,
	"int":       TokenIntKw,
	"bool":      TokenBool,
	"string":    TokenStringKw,
	"long":      TokenLong,
	"double":    TokenDouble,
	"void":      TokenVoid,
	"public":    TokenPublic,
	"private":   TokenPrivate,
	"spawn":     TokenSpawn,
	"chan":      TokenChan,
	"char":      TokenCharKw,
	"weak":      TokenWeak,
	"null":      TokenNull,
	"try":       TokenTry,
	"catch":     TokenCatch,
	"finally":   TokenFinally,
	"throw":     TokenThrow,
	"throws":    TokenThrows,
	"switch":    TokenSwitch,
	"case":      TokenCase,
	"default":   TokenDefault,
	"enum":      TokenEnum,
	"map":       TokenMap,
	"match":     TokenMatch,
	"interface": TokenInterface,
	"defer":     TokenDefer,
	"mutex":     TokenMutex,
	"external":  TokenExternal,
}
