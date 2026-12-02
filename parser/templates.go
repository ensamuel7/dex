package parser

import (
	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/token"
)

// A user module's generic struct can be named from any file, `route.Guarded<Ctx>`,
// and the file naming it may be parsed before the module is. So the module's
// templates are captured from its tokens during pre-registration, as its
// aliases are, and any parser instantiates one by reading the template as the
// module that declared it: its import names, its stdlib types.
//
// An instance built outside its module is the module's code all the same; it
// keeps the template's module as its own (StructDef.Module), which is how
// resolve knows to make its methods in that module's scope.

var moduleStructTemplates = map[string]structTemplate{}

type structTemplate struct {
	decl     *ast.GenericDecl
	aliases  map[string]string
	stdTypes []string
}

// RegisterModuleStructTemplate records a module's generic struct under its flat
// name (`route_Guarded`).
func RegisterModuleStructTemplate(decl *ast.GenericDecl, aliases map[string]string, stdTypes []string) {
	moduleStructTemplates[ast.QualifiedStructName(decl.Module, decl.Name)] = structTemplate{decl: decl, aliases: aliases, stdTypes: stdTypes}
}

// CaptureGenericStructs returns the generic structs a module's file declares,
// as templates belonging to that module.
func CaptureGenericStructs(tokens []token.Token, module string) []*ast.GenericDecl {
	p := New(tokens)
	p.SetModule(module)
	var decls []*ast.GenericDecl
	depth := 0
	for p.pos < len(p.tokens) {
		switch p.tokens[p.pos].Kind {
		case token.TokenLBrace:
			depth++
		case token.TokenRBrace:
			depth--
		}
		if depth == 0 {
			if _, isStruct := p.isGenericDeclAhead(); isStruct {
				if decl, err := p.captureGenericDecl(); err == nil {
					decls = append(decls, decl)
					continue
				}
			}
		}
		p.pos++
	}
	return decls
}

// genericStruct finds the template a name refers to: this file's own, or, while
// a module's code is being read, that module's.
func (p *Parser) genericStruct(name string) (*ast.GenericDecl, *structTemplate) {
	if decl, ok := p.genericStructs[name]; ok {
		return decl, nil
	}
	if p.module != "" {
		if t, ok := moduleStructTemplates[ast.QualifiedStructName(p.module, name)]; ok {
			return t.decl, &t
		}
	}
	return nil, nil
}

// moduleStructTemplate finds `module.Name` naming a module's generic struct.
func (p *Parser) moduleStructTemplate(module, name string) (*ast.GenericDecl, *structTemplate) {
	if t, ok := moduleStructTemplates[ast.QualifiedStructName(p.moduleIdentity(module), name)]; ok {
		return t.decl, &t
	}
	return nil, nil
}

// peekQualifiedName is the name after `module.` at the cursor, or "".
func (p *Parser) peekQualifiedName() string {
	if p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Kind == token.TokenDot && p.tokens[p.pos+2].Kind == token.TokenIdent {
		return p.tokens[p.pos+2].Value
	}
	return ""
}
