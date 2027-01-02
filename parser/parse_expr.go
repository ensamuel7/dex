package parser

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/token"
)

// Pratt-style precedence climbing

func precedence(kind token.TokenKind) int {
	switch kind {
	case token.TokenOr:
		return 1
	case token.TokenAnd:
		return 2
	case token.TokenEq, token.TokenNeq, token.TokenStrictEq, token.TokenStrictNeq:
		return 3
	case token.TokenLt, token.TokenGt, token.TokenLte, token.TokenGte:
		return 4
	case token.TokenPlus, token.TokenMinus:
		return 5
	case token.TokenStar, token.TokenSlash, token.TokenPercent:
		return 6
	default:
		return 0
	}
}

func tokenToBinOp(kind token.TokenKind) ast.BinOp {
	switch kind {
	case token.TokenPlus:
		return ast.BinAdd
	case token.TokenMinus:
		return ast.BinSub
	case token.TokenStar:
		return ast.BinMul
	case token.TokenSlash:
		return ast.BinDiv
	case token.TokenPercent:
		return ast.BinMod
	case token.TokenEq:
		return ast.BinEq
	case token.TokenNeq:
		return ast.BinNeq
	case token.TokenStrictEq:
		return ast.BinStrictEq
	case token.TokenStrictNeq:
		return ast.BinStrictNeq
	case token.TokenLt:
		return ast.BinLt
	case token.TokenGt:
		return ast.BinGt
	case token.TokenLte:
		return ast.BinLte
	case token.TokenGte:
		return ast.BinGte
	case token.TokenAnd:
		return ast.BinAnd
	case token.TokenOr:
		return ast.BinOr
	default:
		return -1
	}
}

func (p *Parser) parseExpr(minPrec int) (ast.Expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}

	for {
		opPos := p.nodePos()
		op := p.current().Kind
		prec := precedence(op)
		if prec <= minPrec {
			break
		}

		p.advance()

		right, err := p.parseExpr(prec)
		if err != nil {
			return nil, err
		}

		left = &ast.BinaryExpr{
			Pos:   opPos,
			Op:    tokenToBinOp(op),
			Left:  left,
			Right: right,
		}
	}

	return left, nil
}

func (p *Parser) parseUnary() (ast.Expr, error) {
	defer p.leave()
	if err := p.enter(); err != nil {
		return nil, err
	}
	if p.check(token.TokenMinus) {
		pos := p.nodePos()
		p.advance()
		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &ast.UnaryExpr{Pos: pos, Op: ast.UnaryNeg, Operand: operand}, nil
	}

	if p.check(token.TokenBang) {
		pos := p.nodePos()
		p.advance()
		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &ast.UnaryExpr{Pos: pos, Op: ast.UnaryNot, Operand: operand}, nil
	}

	return p.parsePrimary()
}

// moduleEnum resolves module.Enum.Variant's enum to its registered name. An enum
// declared in a module registers under it, so the module segment is what tells
// two modules' `Kind` apart; a stdlib module's enums are registered bare and are
// accepted either way, but only after the name of an import, since `c.Mode.len()`
// on a local `c` with a field `Mode` must not become an enum `Mode`. A variant
// the enum is known not to have is not one either.
func (p *Parser) moduleEnum(module, enum, variant string) (string, bool) {
	name := ast.QualifiedStructName(p.moduleIdentity(module), enum)
	if !p.enumNames[name] {
		if !p.importNames[module] || !p.enumNames[enum] {
			return "", false
		}
		name = enum
	}
	if t, ok := ast.LookupEnumType(name); ok {
		if def := ast.GetEnumDef(t); def != nil && len(def.Variants) > 0 && !slices.Contains(def.Variants, variant) {
			return "", false
		}
	}
	return name, true
}

// parsePostfix consumes trailing index, field-access and method-call operators
// after a base expression, so chains like a.b[i], arr[i].field, m[i][j].x,
// sb.toString().len() and a fluent q.where(..).limit(..) parse fully instead of
// stopping at the first operator. A method call on an arbitrary expression is
// representable: the receiver travels on CallExpr.Recv.
func (p *Parser) parsePostfix(base ast.Expr, pos ast.Pos) (ast.Expr, error) {
	for {
		if p.check(token.TokenLBracket) {
			p.advance() // consume '['
			// A slice of a field or a call's result, b.items[1:] or
			// q.rows()[:n], as an identifier's is.
			var idx ast.Expr
			if !p.check(token.TokenColon) {
				var err error
				idx, err = p.parseExpr(0)
				if err != nil {
					return nil, err
				}
			}
			if p.check(token.TokenColon) {
				p.advance() // consume ':'
				var end ast.Expr
				if !p.check(token.TokenRBracket) {
					var err error
					end, err = p.parseExpr(0)
					if err != nil {
						return nil, err
					}
				}
				if err := p.expect(token.TokenRBracket); err != nil {
					return nil, err
				}
				base = &ast.SliceExpr{Pos: pos, Array: base, Start: idx, End: end}
				continue
			}
			closing := p.current()
			if err := p.expect(token.TokenRBracket); err != nil {
				return nil, err
			}
			// handlers[i](x) on one line would otherwise end the statement at
			// the ] and read (x) as a statement of its own, so the call was
			// silently dropped. Calling an element directly is not supported
			// yet; say so rather than compile it to nothing.
			if p.check(token.TokenLParen) && p.current().Line == closing.Line {
				return nil, p.errorf("An array element cannot be called directly yet: read it into a local first, as let f = handlers[i] then f(x)")
			}
			base = &ast.IndexExpr{Pos: pos, Array: base, Index: idx}
			continue
		}
		if p.check(token.TokenDot) && p.isMemberNameAt(p.pos+1) {
			// A method call on an arbitrary expression, as in parsed[0].asInt():
			// the receiver travels on CallExpr.Recv.
			if p.pos+2 < len(p.tokens) && p.tokens[p.pos+2].Kind == token.TokenLParen {
				p.advance() // consume '.'
				name, err := p.expectMemberName()
				if err != nil {
					return nil, err
				}
				p.advance() // consume '('
				var args []ast.Expr
				if !p.check(token.TokenRParen) {
					for {
						arg, err := p.parseExpr(0)
						if err != nil {
							return nil, err
						}
						args = append(args, arg)
						if !p.match(token.TokenComma) {
							break
						}
					}
				}
				if err := p.expect(token.TokenRParen); err != nil {
					return nil, err
				}
				base = &ast.CallExpr{Pos: pos, Name: name, Args: args, Recv: base}
				continue
			}
			p.advance() // consume '.'
			field, err := p.expectMemberName()
			if err != nil {
				return nil, err
			}
			base = &ast.FieldAccessExpr{Pos: pos, Object: base, Field: field}
			continue
		}
		return base, nil
	}
}

func (p *Parser) parsePrimary() (ast.Expr, error) {
	if p.typeKeywordCallAt(p.pos) {
		p.tokens[p.pos].Kind = token.TokenIdent // a call to a function named int
	}
	tok := p.current()
	pos := p.nodePos()

	switch tok.Kind {
	case token.TokenInt:
		p.advance()
		val, err := strconv.Atoi(tok.Value)
		if err != nil {
			return nil, p.errorf("invalid integer literal: %s", tok.Value)
		}
		return &ast.IntLit{Pos: pos, Value: val}, nil

	case token.TokenFloat:
		p.advance()
		val, err := strconv.ParseFloat(tok.Value, 64)
		if errors.Is(err, strconv.ErrRange) || (err == nil && val == 0 && !zeroMantissa(tok.Value)) {
			return nil, p.errorf("float literal %s is out of range for a double", tok.Value)
		}
		if err != nil {
			return nil, p.errorf("invalid float literal: %s", tok.Value)
		}
		return &ast.FloatLit{Pos: pos, Value: val}, nil

	case token.TokenString:
		p.advance()
		// Through parsePostfix so a literal is a receiver like any other string:
		// "a,b".split(",") and "  x ".trim().len() work without a variable to
		// hang them on.
		return p.parsePostfix(&ast.StringLit{Pos: pos, Value: tok.Value}, pos)

	case token.TokenTag:
		p.advance()
		return p.parsePostfix(&ast.StringLit{Pos: pos, Value: tok.Value}, pos)

	case token.TokenInterpStringStart:
		return p.parseStringInterp()

	case token.TokenMatch:
		return p.parseMatchExpr()

	case token.TokenChar:
		p.advance()
		runes := []rune(tok.Value)
		if len(runes) != 1 {
			return nil, p.errorf("invalid char literal")
		}
		return &ast.CharLit{Pos: pos, Value: runes[0]}, nil

	case token.TokenTrue:
		p.advance()
		return &ast.BoolLit{Pos: pos, Value: true}, nil

	case token.TokenFalse:
		p.advance()
		return &ast.BoolLit{Pos: pos, Value: false}, nil

	case token.TokenNull:
		p.advance()
		return &ast.NullLit{Pos: pos}, nil

	case token.TokenMutex:
		// `mutex` in value position yields a fresh unlocked mutex,
		// as in `let mu: mutex = mutex`.
		p.advance()
		return &ast.MutexLit{Pos: pos}, nil

	case token.TokenLBrace:
		// Empty literal: {}. Whether this is an empty map or an empty JSON object
		// depends on the expected type, which only the checker knows.
		if p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == token.TokenRBrace {
			p.advance() // consume '{'
			p.advance() // consume '}'
			return &ast.MapLitExpr{Pos: pos}, nil
		}
		return p.parseObjectLit()

	case token.TokenLBracket:
		// Array literal: [expr, expr, ...]
		p.advance() // consume '['
		var elems []ast.Expr
		if !p.check(token.TokenRBracket) {
			for {
				elem, err := p.parseExpr(0)
				if err != nil {
					return nil, err
				}
				elems = append(elems, elem)
				if !p.match(token.TokenComma) {
					break
				}
			}
		}
		if err := p.expect(token.TokenRBracket); err != nil {
			return nil, err
		}
		return &ast.ArrayLitExpr{Pos: pos, Elems: elems}, nil

	case token.TokenSpawn:
		return p.parseSpawnExpr()

	case token.TokenIdent:
		name := tok.Value

		// Check for receive(expr)
		if name == "receive" && p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == token.TokenLParen {
			p.advance() // consume 'receive'
			p.advance() // consume '('
			source, err := p.parseExpr(0)
			if err != nil {
				return nil, err
			}
			var timeout ast.Expr
			if p.match(token.TokenComma) {
				if timeout, err = p.parseExpr(0); err != nil {
					return nil, err
				}
			}
			if err := p.expect(token.TokenRParen); err != nil {
				return nil, err
			}
			return &ast.ReceiveExpr{Pos: pos, Source: source, Timeout: timeout}, nil
		}

		// Check for channel(type)
		if name == "channel" && p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == token.TokenLParen {
			p.advance() // consume 'channel'
			p.advance() // consume '('
			elemType, err := p.parseType()
			if err != nil {
				return nil, err
			}
			if err := p.expect(token.TokenRParen); err != nil {
				return nil, err
			}
			return &ast.ChannelExpr{Pos: pos, ElemType: elemType}, nil
		}

		// Check for enum access: EnumName.Variant (before advance). Unqualified,
		// so the name resolves the way a type annotation's does — its own
		// module's first, then the one import that declares it.
		if p.knownEnumName(name) && p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == token.TokenDot {
			p.advance() // consume enum name
			p.advance() // consume '.'
			variant, err := p.expectIdent()
			if err != nil {
				return nil, err
			}
			flat, err := p.resolveTypeName(name)
			if err != nil {
				return nil, err
			}
			enumType, _ := ast.LookupEnumType(flat)
			if args, ok, err := p.parseEnumCtorArgs(); err != nil {
				return nil, err
			} else if ok {
				return &ast.EnumCtorExpr{Pos: pos, EnumName: flat, Variant: variant, EnumType: enumType, Args: args}, nil
			}
			return &ast.EnumAccessExpr{Pos: pos, EnumName: flat, Variant: variant, EnumType: enumType}, nil
		}

		p.advance()

		// `Box<int> { ... }` or `Box<int>(...)`: the instantiation is built
		// here, and from this point the literal or constructor call that
		// follows names an ordinary struct.
		if decl, _ := p.genericStruct(name); decl != nil && p.check(token.TokenLt) {
			args, err := p.parseTypeArgList()
			if err != nil {
				return nil, err
			}
			if _, err := p.instantiateStruct(name, args); err != nil {
				return nil, err
			}
			name = ast.QualifiedStructName(p.module, MangleGenericName(name, args))
		}

		// Check for struct literal: StructName { field: value, ... }
		if p.knownTypeName(name) && p.check(token.TokenLBrace) {
			p.advance() // consume '{'
			var fieldNames []string
			var fieldValues []ast.Expr
			if !p.check(token.TokenRBrace) {
				for {
					fn, err := p.expectIdent()
					if err != nil {
						return nil, err
					}
					if err := p.expect(token.TokenColon); err != nil {
						return nil, err
					}
					val, err := p.parseExpr(0)
					if err != nil {
						return nil, err
					}
					fieldNames = append(fieldNames, fn)
					fieldValues = append(fieldValues, val)
					if !p.match(token.TokenComma) {
						break
					}
				}
			}
			if err := p.expect(token.TokenRBrace); err != nil {
				return nil, err
			}
			flat, err := p.resolveTypeName(name)
			if err != nil {
				return nil, err
			}
			return &ast.StructLitExpr{Pos: pos, Name: flat, FieldNames: fieldNames, FieldValues: fieldValues}, nil
		}

		// A literal of another module's generic struct, box.Box<int> { ... }:
		// the instantiation is built as it is in a type position, and the
		// literal names it. Anything else after module.Name<...> is left to
		// the paths below.
		if p.check(token.TokenDot) && p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Kind == token.TokenIdent && p.tokens[p.pos+2].Kind == token.TokenLt {
			if decl, tmpl := p.moduleStructTemplate(name, p.tokens[p.pos+1].Value); decl != nil {
				saved := p.pos
				p.advance() // consume '.'
				p.advance() // consume the template's name
				args, err := p.parseTypeArgList()
				if err == nil && p.check(token.TokenLBrace) {
					t, err := p.instantiateTemplate(decl, tmpl, args)
					if err != nil {
						return nil, err
					}
					p.advance() // consume '{'
					fieldNames, fieldValues, err := p.parseStructLitFields()
					if err != nil {
						return nil, err
					}
					return &ast.StructLitExpr{Pos: pos, Name: ast.StructName(t), FieldNames: fieldNames, FieldValues: fieldValues}, nil
				}
				p.pos = saved
			}
		}

		// Check for qualified call or field access: ident.something
		// Supports chaining: ident.field.field, ident.field.method(), etc.
		if p.check(token.TokenDot) {
			p.advance() // consume '.'
			memberName, err := p.expectMemberName()
			if err != nil {
				return nil, err
			}

			// Build dotted chain: keep consuming dots to handle a.b.c.method()
			// qualifiedName accumulates the dotted prefix (e.g. "req.params").
			// members accumulates the same chain as individual field names, so a
			// chain that does not end in a call can be rebuilt as nested
			// FieldAccessExpr nodes instead of being collapsed to its first segment.
			members := []string{memberName}
			for p.check(token.TokenDot) {
				p.advance() // consume '.'
				nextMember, err := p.expectMemberName()
				if err != nil {
					return nil, err
				}
				// module.Enum.Variant(...) constructs a payload variant. Taken as
				// a method call on the chain, it named a module 'v.Value' that
				// does not exist, so the enum check below handles it instead, as
				// it already does for a variant with no payload.
				if len(members) == 1 && p.check(token.TokenLParen) {
					if _, isEnum := p.moduleEnum(name, members[0], nextMember); isEnum {
						members = append(members, nextMember)
						break
					}
				}
				if p.check(token.TokenLParen) {
					// This is a method call on the chain: qualifiedName.nextMember(...)
					p.advance() // consume '('
					args, err := p.parseArgs()
					if err != nil {
						return nil, err
					}
					if err := p.expect(token.TokenRParen); err != nil {
						return nil, err
					}
					callExpr := &ast.CallExpr{Pos: pos, Module: name + "." + strings.Join(members, "."), Name: nextMember, Args: args}
					if p.lastArgNames != nil {
						callExpr.ArgNames = p.lastArgNames
						p.lastArgNames = nil
					}
					// As below: f.name.trim().toUpper() keeps going after the
					// first call instead of stopping at its closing paren.
					return p.parsePostfix(callExpr, pos)
				}
				// Not a call, continue building the chain
				members = append(members, nextMember)
			}

			// Check for a module-qualified enum variant: module.Enum.Variant.
			// An enum declared in a module registers under it, so the module
			// segment is what distinguishes two modules' `Kind` — and a stdlib
			// module's enums, registered bare, are accepted either way. Two
			// members is the only shape this can take; a longer chain is a
			// field access.
			if len(members) == 2 {
				if enumName, isEnum := p.moduleEnum(name, members[0], members[1]); isEnum {
					enumType, _ := ast.LookupEnumType(enumName)
					if args, ok, err := p.parseEnumCtorArgs(); err != nil {
						return nil, err
					} else if ok {
						return &ast.EnumCtorExpr{Pos: pos, EnumName: enumName, Variant: members[1], EnumType: enumType, Args: args}, nil
					}
					return &ast.EnumAccessExpr{Pos: pos, EnumName: enumName, Variant: members[1], EnumType: enumType}, nil
				}
			}

			// Check for module-qualified struct literal: module.StructName { field: value, ... }
			qualifiedLit := ast.QualifiedStructName(p.moduleIdentity(name), memberName)
			if !p.structNames[qualifiedLit] {
				// Not a user module's type; a stdlib module's are bare.
				qualifiedLit = memberName
			}
			if len(members) == 1 && p.structNames[qualifiedLit] && p.check(token.TokenLBrace) {
				p.advance() // consume '{'
				var fieldNames []string
				var fieldValues []ast.Expr
				if !p.check(token.TokenRBrace) {
					for {
						fn, err := p.expectIdent()
						if err != nil {
							return nil, err
						}
						if err := p.expect(token.TokenColon); err != nil {
							return nil, err
						}
						val, err := p.parseExpr(0)
						if err != nil {
							return nil, err
						}
						fieldNames = append(fieldNames, fn)
						fieldValues = append(fieldValues, val)
						if !p.match(token.TokenComma) {
							break
						}
					}
				}
				if err := p.expect(token.TokenRBrace); err != nil {
					return nil, err
				}
				return &ast.StructLitExpr{Pos: pos, Name: qualifiedLit, FieldNames: fieldNames, FieldValues: fieldValues}, nil
			}

			// If followed by '(', it's a method/qualified call
			if len(members) == 1 && p.check(token.TokenLParen) {
				p.advance() // consume '('
				args, err := p.parseArgs()
				if err != nil {
					return nil, err
				}
				if err := p.expect(token.TokenRParen); err != nil {
					return nil, err
				}
				callExpr := &ast.CallExpr{Pos: pos, Module: name, Name: memberName, Args: args}
				if p.lastArgNames != nil {
					callExpr.ArgNames = p.lastArgNames
					p.lastArgNames = nil
				}
				// Through parsePostfix so a call is not the end of the
				// expression: sb.toString().len() and a fluent chain of
				// builder steps keep parsing instead of stopping here.
				return p.parsePostfix(callExpr, pos)
			}
			// Otherwise it's a field access chain: a.b.c parses as ((a.b).c)
			var chain ast.Expr = &ast.Ident{Pos: pos, Name: name}
			for _, m := range members {
				chain = &ast.FieldAccessExpr{Pos: pos, Object: chain, Field: m}
			}
			return p.parsePostfix(chain, pos)
		}

		// Check for index or slice expression: ident[expr] or ident[start:end]
		if p.check(token.TokenLBracket) {
			p.advance() // consume '['
			// Check for [:end] form
			if p.check(token.TokenColon) {
				p.advance() // consume ':'
				var end ast.Expr
				if !p.check(token.TokenRBracket) {
					var err error
					end, err = p.parseExpr(0)
					if err != nil {
						return nil, err
					}
				}
				if err := p.expect(token.TokenRBracket); err != nil {
					return nil, err
				}
				return &ast.SliceExpr{Pos: pos, Array: &ast.Ident{Pos: pos, Name: name}, Start: nil, End: end}, nil
			}
			first, err := p.parseExpr(0)
			if err != nil {
				return nil, err
			}
			// Check for slice syntax: arr[start:end]
			if p.check(token.TokenColon) {
				p.advance() // consume ':'
				var end ast.Expr
				if !p.check(token.TokenRBracket) {
					end, err = p.parseExpr(0)
					if err != nil {
						return nil, err
					}
				}
				if err := p.expect(token.TokenRBracket); err != nil {
					return nil, err
				}
				return &ast.SliceExpr{Pos: pos, Array: &ast.Ident{Pos: pos, Name: name}, Start: first, End: end}, nil
			}
			closing := p.current()
			if err := p.expect(token.TokenRBracket); err != nil {
				return nil, err
			}
			if p.check(token.TokenLParen) && p.current().Line == closing.Line {
				return nil, p.errorf("An array element cannot be called directly yet: read it into a local first, as let f = %s[i] then f(x)", name)
			}
			return p.parsePostfix(&ast.IndexExpr{Pos: pos, Array: &ast.Ident{Pos: pos, Name: name}, Index: first}, pos)
		}

		// Check for function call
		if p.check(token.TokenLParen) {
			p.advance()
			args, err := p.parseArgs()
			if err != nil {
				return nil, err
			}
			if err := p.expect(token.TokenRParen); err != nil {
				return nil, err
			}
			// A call to a type's name is its auto-constructor, so it resolves
			// the way the type does — its own module's first. Without this a
			// module's `Response(true)` looked for a function of that name,
			// while the type was registered under the module.
			callName := name
			if p.knownTypeName(name) {
				if flat, err := p.resolveTypeName(name); err == nil {
					callName = flat
				}
			}
			callExpr := &ast.CallExpr{Pos: pos, Name: callName, Args: args}
			if p.lastArgNames != nil {
				callExpr.ArgNames = p.lastArgNames
				p.lastArgNames = nil
			}
			// As above: build().field and build().method() continue from here.
			return p.parsePostfix(callExpr, pos)
		}

		return &ast.Ident{Pos: pos, Name: name}, nil

	case token.TokenFn, token.TokenFunction:
		// Lambda expression: fn(params): returnType { body }
		return p.parseLambdaExpr()

	case token.TokenLParen:
		p.advance()
		expr, err := p.parseExpr(0)
		if err != nil {
			return nil, err
		}
		if err := p.expect(token.TokenRParen); err != nil {
			return nil, err
		}
		// A parenthesised expression is a receiver like any other:
		// (a + b).len() and (x.trim()).toUpper().
		return p.parsePostfix(expr, pos)

	default:
		return nil, p.errorf("unexpected token '%s'", tok.Value)
	}
}

func (p *Parser) parseSpawnExpr() (ast.Expr, error) {
	pos := p.nodePos()
	p.advance() // consume 'spawn'

	// spawn { body }
	if p.check(token.TokenLBrace) {
		p.advance() // consume '{'
		body, err := p.parseBlock()
		if err != nil {
			return nil, err
		}
		return &ast.SpawnExpr{Pos: pos, Body: body}, nil
	}

	// spawn fn(args) — parse a call expression
	callExpr, err := p.parseExpr(0)
	if err != nil {
		return nil, err
	}
	if _, ok := callExpr.(*ast.CallExpr); !ok {
		return nil, p.errorf("spawn expression must be followed by a block or function call")
	}
	return &ast.SpawnExpr{Pos: pos, Call: callExpr}, nil
}

func (p *Parser) parseArgs() ([]ast.Expr, error) {
	var args []ast.Expr
	var argNames []string
	hasNamedArgs := false

	if p.check(token.TokenRParen) {
		return args, nil
	}

	for {
		// Check for named argument: ident: expr
		// Lookahead: if we see TokenIdent followed by TokenColon, and the colon is NOT
		// part of a type annotation (which would need to be followed by a type keyword),
		// treat as named arg.
		if p.check(token.TokenIdent) && p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == token.TokenColon {
			// Check it's not a struct literal field (those are inside {}) or a type annotation
			// Since we're inside parseArgs (inside parens), ident: is always a named arg
			name := p.current().Value
			p.advance() // consume ident
			p.advance() // consume ':'
			expr, err := p.parseExpr(0)
			if err != nil {
				return nil, err
			}
			args = append(args, expr)
			argNames = append(argNames, name)
			hasNamedArgs = true

			if !p.match(token.TokenComma) {
				break
			}
			continue
		}

		if hasNamedArgs {
			return nil, p.errorf("positional arguments cannot follow named arguments")
		}

		expr, err := p.parseExpr(0)
		if err != nil {
			return nil, err
		}
		args = append(args, expr)
		argNames = append(argNames, "")

		if !p.match(token.TokenComma) {
			break
		}
	}

	// Only set ArgNames on the CallExpr if there are named args
	// (the caller will need to handle this)
	if hasNamedArgs {
		// Store argNames in a package-level var that the caller can pick up
		p.lastArgNames = argNames
	} else {
		p.lastArgNames = nil
	}

	return args, nil
}

func (p *Parser) parseStringInterp() (ast.Expr, error) {
	pos := p.nodePos()
	var parts []ast.Expr

	// Current token is TokenInterpStringStart
	parts = append(parts, &ast.StringLit{Pos: pos, Value: p.current().Value})
	p.advance()

	// Parse first interpolated expression
	expr, err := p.parseExpr(0)
	if err != nil {
		return nil, err
	}
	parts = append(parts, expr)

	// Parse remaining mid/end parts
	for {
		if p.check(token.TokenInterpStringMid) {
			parts = append(parts, &ast.StringLit{Pos: p.nodePos(), Value: p.current().Value})
			p.advance()
			expr, err := p.parseExpr(0)
			if err != nil {
				return nil, err
			}
			parts = append(parts, expr)
		} else if p.check(token.TokenInterpStringEnd) {
			parts = append(parts, &ast.StringLit{Pos: p.nodePos(), Value: p.current().Value})
			p.advance()
			break
		} else {
			return nil, p.errorf("expected string interpolation continuation or end, got '%s'", p.current().Value)
		}
	}

	return &ast.StringInterpExpr{Pos: pos, Parts: parts}, nil
}

func (p *Parser) parseMatchExpr() (ast.Expr, error) {
	pos := p.nodePos()
	p.advance() // consume 'match'

	if err := p.expect(token.TokenLParen); err != nil {
		return nil, err
	}

	tag, err := p.parseExpr(0)
	if err != nil {
		return nil, err
	}

	if err := p.expect(token.TokenRParen); err != nil {
		return nil, err
	}

	if err := p.expect(token.TokenLBrace); err != nil {
		return nil, err
	}

	var arms []ast.MatchArm

	for !p.check(token.TokenRBrace) && !p.atEnd() {
		armPos := p.nodePos()

		// Check for wildcard: _
		if p.check(token.TokenIdent) && p.current().Value == "_" {
			p.advance() // consume '_'
			if err := p.expect(token.TokenFatArrow); err != nil {
				return nil, err
			}
			body, err := p.parseExpr(0)
			if err != nil {
				return nil, err
			}
			arms = append(arms, ast.MatchArm{Pos: armPos, IsWildcard: true, Body: body})
		} else {
			// Parse comma-separated pattern expressions
			var patterns []ast.Expr
			for {
				pat, err := p.parseExpr(0)
				if err != nil {
					return nil, err
				}
				patterns = append(patterns, pat)
				if !p.match(token.TokenComma) {
					break
				}
				// Check if next is => (end of patterns)
				if p.check(token.TokenFatArrow) {
					break
				}
			}

			if err := p.expect(token.TokenFatArrow); err != nil {
				return nil, err
			}

			body, err := p.parseExpr(0)
			if err != nil {
				return nil, err
			}

			arms = append(arms, ast.MatchArm{Pos: armPos, Patterns: patterns, Body: body})
		}
	}

	if err := p.expect(token.TokenRBrace); err != nil {
		return nil, err
	}

	return &ast.MatchExpr{Pos: pos, Tag: tag, Arms: arms}, nil
}

func (p *Parser) parseLambdaExpr() (ast.Expr, error) {
	pos := p.nodePos()
	p.advance() // consume 'fn' or 'function'

	if err := p.expect(token.TokenLParen); err != nil {
		return nil, err
	}

	params, err := p.parseParams()
	if err != nil {
		return nil, err
	}

	if err := p.expect(token.TokenRParen); err != nil {
		return nil, err
	}

	// `fn(x: int) => x * 2`: the body is one expression and its type is the
	// lambda's return type.
	if p.check(token.TokenFatArrow) {
		arrowPos := p.nodePos()
		p.advance()
		value, err := p.parseExpr(0)
		if err != nil {
			return nil, err
		}
		body := []ast.Stmt{&ast.ReturnStmt{Pos: arrowPos, Value: value}}
		return &ast.LambdaExpr{Pos: pos, Params: params, Body: body, InferReturn: true}, nil
	}

	// Parse return type
	retType := ast.TypeVoid
	if p.match(token.TokenColon) {
		retType, err = p.parseType()
		if err != nil {
			return nil, err
		}
		if p.check(token.TokenFatArrow) {
			return nil, p.errorf("a lambda written with => takes its return type from its expression: drop the ': %s', or give it a block body", describeType(retType))
		}
	}

	// Parse body
	if err := p.expect(token.TokenLBrace); err != nil {
		return nil, err
	}

	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}

	return &ast.LambdaExpr{Pos: pos, Params: params, ReturnType: retType, Body: body}, nil
}

// parseObjectLit parses a JSON object literal: { name: "Dex", "wire-key": 1 }.
// Keys may be bare identifiers, string literals, or keywords that happen to read
// like field names — `type` and `status` are ordinary keys on the wire even
// where they are reserved words in Dex.
func (p *Parser) parseObjectLit() (ast.Expr, error) {
	pos := p.nodePos()
	if err := p.expect(token.TokenLBrace); err != nil {
		return nil, err
	}
	var keys []string
	var values []ast.Expr
	seen := map[string]bool{}
	for !p.check(token.TokenRBrace) && !p.atEnd() {
		tok := p.current()
		var key string
		switch {
		case tok.Kind == token.TokenString:
			key = tok.Value
		case tok.Kind == token.TokenIdent || tok.Value != "":
			// Any single-token spelling is accepted as a key. JSON keys are not
			// Dex identifiers, so refusing reserved words here would block
			// perfectly ordinary payloads.
			key = tok.Value
		default:
			return nil, p.errorf("expected object key, got '%s'", tok.Value)
		}
		p.advance()
		if seen[key] {
			return nil, p.errorf("duplicate key '%s' in object literal", key)
		}
		seen[key] = true
		if err := p.expect(token.TokenColon); err != nil {
			return nil, p.errorf("expected ':' after object key '%s'", key)
		}
		value, err := p.parseExpr(0)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
		values = append(values, value)
		if !p.match(token.TokenComma) {
			break
		}
	}
	if err := p.expect(token.TokenRBrace); err != nil {
		return nil, p.errorf("expected '}' to close object literal")
	}
	return &ast.ObjectLitExpr{Pos: pos, Keys: keys, Values: values}, nil
}

// parseEnumCtorArgs reads the argument list of a payload variant, if there is
// one. A variant that carries nothing is written without parentheses, so the
// absence of a '(' is what distinguishes Color.Red from Expr.Lit(5).
func (p *Parser) parseEnumCtorArgs() ([]ast.Expr, bool, error) {
	if !p.check(token.TokenLParen) {
		return nil, false, nil
	}
	p.advance() // consume '('
	var args []ast.Expr
	if !p.check(token.TokenRParen) {
		for {
			a, err := p.parseExpr(0)
			if err != nil {
				return nil, true, err
			}
			args = append(args, a)
			if !p.check(token.TokenComma) {
				break
			}
			p.advance()
		}
	}
	if err := p.expect(token.TokenRParen); err != nil {
		return nil, true, err
	}
	return args, true, nil
}

// parseStructLitFields reads `field: value, ...}` after a literal's opening
// brace, through the closing one.
func (p *Parser) parseStructLitFields() ([]string, []ast.Expr, error) {
	var fieldNames []string
	var fieldValues []ast.Expr
	if !p.check(token.TokenRBrace) {
		for {
			fn, err := p.expectIdent()
			if err != nil {
				return nil, nil, err
			}
			if err := p.expect(token.TokenColon); err != nil {
				return nil, nil, err
			}
			val, err := p.parseExpr(0)
			if err != nil {
				return nil, nil, err
			}
			fieldNames = append(fieldNames, fn)
			fieldValues = append(fieldValues, val)
			if !p.match(token.TokenComma) {
				break
			}
		}
	}
	if err := p.expect(token.TokenRBrace); err != nil {
		return nil, nil, err
	}
	return fieldNames, fieldValues, nil
}

// zeroMantissa reports whether a float literal's digits before any exponent
// are all zero. ParseFloat reports an overflow but rounds an underflow to
// zero, and 1e-400 reading as 0 is as much a different number as 1e400
// reading as +Inf, so a literal that parses to zero must be written as zero.
func zeroMantissa(lit string) bool {
	mantissa, _, _ := strings.Cut(strings.ToLower(lit), "e")
	return !strings.ContainsAny(mantissa, "123456789")
}
