package lsp

import (
	"encoding/json"
	"strings"

	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/token"
)

// FoldingRange is an LSP folding range. Lines are zero-based; Kind is "imports", "comment" or empty for code.
type FoldingRange struct {
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Kind      string `json:"kind,omitempty"`
}

func (s *Server) handleFoldingRange(msg *jsonrpcMessage) {
	var params struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	json.Unmarshal(msg.Params, &params)

	text, ok := s.documents[params.TextDocument.URI]
	if !ok {
		s.sendResponse(msg.ID, []FoldingRange{})
		return
	}

	s.sendResponse(msg.ID, foldingRanges(text))
}

// foldingRanges are the regions an editor can collapse: every bracket pair spanning lines, a run of imports, a run
// of comment lines, and a string spanning lines such as a backtick SQL block. Brackets are matched on tokens, so a
// brace inside a string or a comment never ends a region, and an inner block's closing brace never ends the outer
// one. A region stops on the line before its closing bracket, which stays visible, as editors expect.
func foldingRanges(text string) []FoldingRange {
	lex := lexer.New(text)
	lex.KeepComments = true
	tokens, err := lex.Tokenize()
	if err != nil {
		return []FoldingRange{}
	}

	out := []FoldingRange{}
	var open []token.Token
	importStart, importEnd := -1, -1
	commentStart, commentEnd := -1, -1

	flushImports := func() {
		if importStart >= 0 && importEnd > importStart {
			out = append(out, FoldingRange{StartLine: importStart - 1, EndLine: importEnd - 1, Kind: "imports"})
		}
		importStart, importEnd = -1, -1
	}
	flushComments := func() {
		if commentStart >= 0 && commentEnd > commentStart {
			out = append(out, FoldingRange{StartLine: commentStart - 1, EndLine: commentEnd - 1, Kind: "comment"})
		}
		commentStart, commentEnd = -1, -1
	}

	for _, t := range tokens {
		if t.Kind == token.TokenComment {
			if commentStart < 0 || t.Line != commentEnd+1 {
				flushComments()
				commentStart = t.Line
			}
			commentEnd = t.Line
			continue
		}

		if t.Kind == token.TokenImport {
			if importStart < 0 || t.Line != importEnd+1 {
				flushImports()
				importStart = t.Line
			}
			importEnd = t.Line
		} else if importStart >= 0 && t.Line != importEnd {
			flushImports()
		}

		switch t.Kind {
		case token.TokenLBrace, token.TokenLParen, token.TokenLBracket:
			open = append(open, t)
		case token.TokenRBrace, token.TokenRParen, token.TokenRBracket:
			if len(open) == 0 {
				continue
			}
			start := open[len(open)-1]
			open = open[:len(open)-1]
			if t.Line > start.Line+1 {
				out = append(out, FoldingRange{StartLine: start.Line - 1, EndLine: t.Line - 2})
			}
		}

		if end := lastLine(t); end > t.Line+1 {
			out = append(out, FoldingRange{StartLine: t.Line - 1, EndLine: end - 2})
		}
	}

	flushImports()
	flushComments()
	return out
}

// lastLine is the line a token ends on: its own line, plus the lines a multi-line string's or backtick block's
// text spans.
func lastLine(t token.Token) int {
	text := t.Raw
	if text == "" {
		text = t.Value
	}

	if t.Kind != token.TokenString && t.Kind != token.TokenTag {
		return t.Line
	}

	return t.Line + strings.Count(text, "\n")
}
