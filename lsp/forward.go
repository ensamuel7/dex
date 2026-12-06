package lsp

import (
	"os"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/token"
)

// forwardedStruct is the struct a module's `forward f()` returns, whose
// methods a qualified call into the module reaches. prefix is what the
// module's functions are named under in program: empty for a file parsed on
// its own, "<module>_" once modules are merged.
func forwardedStruct(program *ast.Program, module, prefix string) *ast.StructDef {
	for _, fd := range program.Forwards {
		if fd.Module != module {
			continue
		}
		for i := range program.Functions {
			fn := &program.Functions[i]
			if fn.Name != prefix+fd.Name || len(fn.Params) != 0 {
				continue
			}
			t := fn.ReturnType
			if !ast.IsStructType(t) || ast.IsArrayType(t) {
				return nil
			}
			return ast.GetStructDef(t)
		}
	}
	return nil
}

// forwardedMethodItems lists the methods a module forwards to, after its own
// functions, so `User.` offers `where` as well as `query`.
func forwardedMethodItems(program *ast.Program, autoImport []TextEdit) []CompletionItem {
	def := forwardedStruct(program, program.Module, "")
	if def == nil {
		return nil
	}
	own := map[string]bool{}
	for _, fn := range program.Functions {
		own[fn.Name] = true
	}
	var items []CompletionItem
	for i := range def.Methods {
		m := &def.Methods[i]
		if m.IsPrivate || own[m.Name] {
			continue
		}
		items = append(items, CompletionItem{
			Label:               m.Name,
			Kind:                CompletionKindMethod,
			Detail:              withAutoImportNote(formatFuncSignature(m), autoImport),
			AdditionalTextEdits: autoImport,
		})
	}
	return items
}

// hoverForwardedMethod describes module.name when the module has no name of
// its own and forwards the call to a method.
func hoverForwardedMethod(program *ast.Program, moduleName, name string) string {
	def := forwardedStruct(program, moduleName, moduleName+"_")
	if def == nil {
		return ""
	}
	for i := range def.Methods {
		if def.Methods[i].Name == name {
			return formatMethodHover(ast.DisplayStructName(def.Name), &def.Methods[i])
		}
	}
	return ""
}

// forwardedDefinition finds the method a qualified call into modFile is
// forwarded to: modFile's `forward f()`, f's declared return type, and that
// struct's method name, in whichever file declares it.
func forwardedDefinition(modFile, name string) *definitionSite {
	tokens := fileTokens(modFile)
	target := ""
	depth := 0
	for i := 0; i+2 < len(tokens); i++ {
		switch tokens[i].Kind {
		case token.TokenLBrace:
			depth++
		case token.TokenRBrace:
			depth--
		}
		if depth == 0 && tokens[i].Kind == token.TokenIdent && tokens[i].Value == "forward" &&
			tokens[i+1].Kind == token.TokenIdent && tokens[i+2].Kind == token.TokenLParen {
			target = tokens[i+1].Value
			break
		}
	}
	if target == "" {
		return nil
	}

	qual, typ := "", ""
	for i := 0; i+5 < len(tokens); i++ {
		if (tokens[i].Kind != token.TokenFn && tokens[i].Kind != token.TokenFunction) || tokens[i+1].Value != target {
			continue
		}
		j := i + 2
		for j < len(tokens) && tokens[j].Kind != token.TokenColon && tokens[j].Kind != token.TokenLBrace {
			j++
		}
		if j+1 >= len(tokens) || tokens[j].Kind != token.TokenColon {
			return nil
		}
		typ = tokens[j+1].Value
		if j+3 < len(tokens) && tokens[j+2].Kind == token.TokenDot {
			qual, typ = typ, tokens[j+3].Value
		}
		break
	}
	if typ == "" {
		return nil
	}

	typeFile := modFile
	if qual != "" {
		f, ok := moduleFiles(modFile, "")[qual]
		if !ok {
			return nil
		}
		typeFile = f
	}
	return methodDefinitionIn(typeFile, typ, name)
}

// methodDefinitionIn finds `fn name` inside `struct typ { ... }` in path.
func methodDefinitionIn(path, typ, name string) *definitionSite {
	tokens := fileTokens(path)
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i].Kind != token.TokenStruct || tokens[i+1].Value != typ {
			continue
		}
		depth := 0
		for j := i + 2; j+1 < len(tokens); j++ {
			switch tokens[j].Kind {
			case token.TokenLBrace:
				depth++
			case token.TokenRBrace:
				depth--
				if depth == 0 {
					return nil
				}
			}
			if depth == 1 && (tokens[j].Kind == token.TokenFn || tokens[j].Kind == token.TokenFunction) && tokens[j+1].Value == name {
				return &definitionSite{file: path, line: tokens[j+1].Line, col: tokens[j+1].Col, len: len(name)}
			}
		}
	}
	return nil
}

func fileTokens(path string) []token.Token {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	tokens, err := lexer.New(string(data)).Tokenize()
	if err != nil {
		return nil
	}
	return tokens
}
