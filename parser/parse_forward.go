package parser

import (
	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/token"
)

// isForwardDeclAhead reports `forward name(` at the top level. `forward` is a
// keyword only there, so it stays usable as an ordinary name everywhere else.
func (p *Parser) isForwardDeclAhead() bool {
	i := p.pos
	return i+2 < len(p.tokens) &&
		p.tokens[i].Kind == token.TokenIdent && p.tokens[i].Value == "forward" &&
		p.tokens[i+1].Kind == token.TokenIdent &&
		p.tokens[i+2].Kind == token.TokenLParen
}

func (p *Parser) parseForwardDecl(program *ast.Program) error {
	tok := p.current()
	pos := p.nodePos()
	p.advance() // consume 'forward'
	name := p.current().Value
	p.advance()
	if err := p.expect(token.TokenLParen); err != nil {
		return err
	}
	if !p.check(token.TokenRParen) {
		return p.errorf("forward names a function with no arguments: forward %s()", name)
	}
	p.advance()
	p.match(token.TokenSemicolon)
	if len(program.Forwards) > 0 {
		return p.errorAt(tok, "a module forwards to one function, and this one already forwards to %s()", program.Forwards[0].Name)
	}
	program.Forwards = append(program.Forwards, ast.ForwardDecl{Pos: pos, Module: p.module, Name: name})
	return nil
}
