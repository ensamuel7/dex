package parser

import (
	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/token"
)

// A type alias, `type Handler = fn(http.HttpRequest): http.HttpResponse`, is a
// second name for a type and nothing more: it has no C representation and does
// not survive parsing. Where the name is written, the type it stands for is
// parsed in its place, so `Handler[]` and `Handler?` take their suffixes the way
// any type does.
//
// An alias is parsed where it is first used rather than where it is declared,
// from the tokens it was written as. That is what lets declarations come in any
// order, one alias name another, and another module's alias be read before that
// module's file is parsed: the tokens are all that is needed, and the parser
// reading them is told which module they belong to.

// moduleAliases holds the aliases user modules declare, under their flat names
// (`route_Handler`), from the pre-registration walk that also finds a module's
// structs. Each module's parser and the main program's read the same table.
var moduleAliases = map[string]aliasSource{}

type aliasSource struct {
	module string
	tokens []token.Token
	start  int
}

// RegisterModuleAlias records that module declares the alias name, its type
// starting at tokens[0].
func RegisterModuleAlias(module, name string, tokens []token.Token) {
	moduleAliases[ast.QualifiedStructName(module, name)] = aliasSource{module: module, tokens: tokens}
}

// ResetModuleTemplates forgets every module's aliases and generic struct
// templates, for the next compilation.
func ResetModuleTemplates() {
	moduleAliases = map[string]aliasSource{}
	moduleStructTemplates = map[string]structTemplate{}
}

// IsAliasDecl reports whether tokens[i:] begins `type Name =`. The external
// module form `type Db closed by "f"` has no `=`, so the two cannot be confused.
func IsAliasDecl(tokens []token.Token, i int) bool {
	return i+2 < len(tokens) &&
		tokens[i].Kind == token.TokenIdent && tokens[i].Value == "type" &&
		tokens[i+1].Kind == token.TokenIdent &&
		tokens[i+2].Kind == token.TokenAssign
}

// scanAliases finds this file's own aliases before anything is parsed, so a use
// above the declaration resolves.
func (p *Parser) scanAliases() {
	p.localAliases = map[string]aliasSource{}
	depth := 0
	for i, t := range p.tokens {
		switch t.Kind {
		case token.TokenLBrace:
			depth++
		case token.TokenRBrace:
			depth--
		}
		if depth == 0 && IsAliasDecl(p.tokens, i) {
			p.localAliases[p.tokens[i+1].Value] = aliasSource{tokens: p.tokens, start: i + 3}
		}
	}
}

// parseAliasDecl consumes `type Name = T` at the top level. The type is parsed
// here as well as at each use, so a mistake in it is reported even when nothing
// uses it yet.
func (p *Parser) parseAliasDecl(program *ast.Program) error {
	p.advance() // consume 'type'
	name := p.current().Value
	program.TypeAliases = append(program.TypeAliases, name)
	p.advance() // consume the name
	p.advance() // consume '='
	_, err := p.aliasType(name, "", p.tokens, p.pos)
	if err != nil {
		return err
	}
	_, err = p.parseType()
	return err
}

// aliasType parses the type an alias stands for, once per parser.
func (p *Parser) aliasType(name, module string, tokens []token.Token, start int) (ast.Type, error) {
	key := ast.QualifiedStructName(module, name)
	if t, ok := p.aliasCache[key]; ok {
		return t, nil
	}
	if p.aliasBusy[key] {
		return 0, p.errorf("type alias '%s' is defined in terms of itself", ast.DisplayStructName(key))
	}

	if p.aliasCache == nil {
		p.aliasCache = map[string]ast.Type{}
		p.aliasBusy = map[string]bool{}
	}
	p.aliasBusy[key] = true
	savedTokens, savedPos, savedModule := p.tokens, p.pos, p.module
	p.tokens, p.pos = tokens, start
	if module != "" {
		p.module = module
	}

	t, err := p.parseType()
	p.tokens, p.pos, p.module = savedTokens, savedPos, savedModule
	delete(p.aliasBusy, key)
	if err != nil {
		return 0, err
	}

	p.aliasCache[key] = t
	return t, nil
}

// localAlias resolves a bare name declared as an alias in this file. While
// another module's alias is being read, p.module names that module, and a bare
// name in it means that module's alias, not one this file happens to declare.
func (p *Parser) localAlias(name string) (ast.Type, bool, error) {
	if p.module != "" {
		if _, ok := moduleAliases[ast.QualifiedStructName(p.module, name)]; ok {
			return p.moduleAlias(p.module, name)
		}
	}
	src, ok := p.localAliases[name]
	if !ok {
		return 0, false, nil
	}
	t, err := p.aliasType(name, "", src.tokens, src.start)
	return t, true, err
}

// moduleAlias resolves `module.Name` naming another module's alias.
func (p *Parser) moduleAlias(module, name string) (ast.Type, bool, error) {
	src, ok := moduleAliases[ast.QualifiedStructName(module, name)]
	if !ok {
		return 0, false, nil
	}
	t, err := p.aliasType(name, src.module, src.tokens, 0)
	return t, true, err
}

func (p *Parser) isModuleAlias(module, name string) bool {
	_, ok := moduleAliases[ast.QualifiedStructName(p.moduleIdentity(module), name)]
	return ok
}
