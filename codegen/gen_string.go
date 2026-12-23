package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// genExprNoParen generates an expression without wrapping outer parens,
// used for if/while conditions which already provide parens.
func (g *Generator) genExprNoParen(out *strings.Builder, expr ast.Expr) {
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		if e.Op == ast.BinAnd || e.Op == ast.BinOr {
			g.genShortCircuit(out, e)
			return
		}
		// Check null comparison in no-paren context
		if g.isNullComparison(e) {
			g.genNullComparison(out, e, false)
			return
		}
		// Check string comparison in no-paren context too
		if g.isStringExpr(e.Left) || g.isStringExpr(e.Right) {
			switch e.Op {
			case ast.BinEq, ast.BinStrictEq:
				g.genStringCompare(out, e, "==")
				return
			case ast.BinNeq, ast.BinStrictNeq:
				g.genStringCompare(out, e, "!=")
				return
			}
		}
		// Cross-numeric operations in no-paren context
		if e.HasMixedTypes {
			widerType := g.widerNumericType(e.LeftType, e.RightType)
			castType := g.cType(widerType)
			if fn := g.intDivFunc(e.Op, widerType); fn != "" {
				out.WriteString(fmt.Sprintf("%s((%s)", fn, castType))
				g.genExpr(out, e.Left)
				out.WriteString(fmt.Sprintf(", (%s)", castType))
				g.genExpr(out, e.Right)
				out.WriteString(")")
				return
			}
			if e.LeftType != widerType {
				out.WriteString(fmt.Sprintf("(%s)", castType))
			}
			g.genExpr(out, e.Left)
			out.WriteString(fmt.Sprintf(" %s ", g.cBinOp(e.Op)))
			if e.Op == ast.BinDiv || e.Op == ast.BinMod {
				out.WriteString(g.nonzeroCheckFunc(widerType) + "(")
			}
			if e.RightType != widerType {
				out.WriteString(fmt.Sprintf("(%s)", castType))
			}
			g.genExpr(out, e.Right)
			if e.Op == ast.BinDiv || e.Op == ast.BinMod {
				out.WriteString(")")
			}
			return
		}
		if fn := g.intDivFunc(e.Op, g.typeOfExpr(e.Right)); fn != "" {
			out.WriteString(fn + "(")
			g.genExpr(out, e.Left)
			out.WriteString(", ")
			g.genExpr(out, e.Right)
			out.WriteString(")")
			return
		}
		g.genExpr(out, e.Left)
		out.WriteString(fmt.Sprintf(" %s ", g.cBinOp(e.Op)))
		if e.Op == ast.BinDiv || e.Op == ast.BinMod {
			rightType := g.typeOfExpr(e.Right)
			out.WriteString(g.nonzeroCheckFunc(rightType) + "(")
			g.genExpr(out, e.Right)
			out.WriteString(")")
		} else {
			g.genExpr(out, e.Right)
		}
	default:
		g.genExpr(out, expr)
	}
}

// isNullComparison checks if a binary expression is a null comparison.
func (g *Generator) isNullComparison(e *ast.BinaryExpr) bool {
	if e.Op != ast.BinEq && e.Op != ast.BinNeq {
		return false
	}
	_, leftNull := e.Left.(*ast.NullLit)
	_, rightNull := e.Right.(*ast.NullLit)
	return leftNull || rightNull
}

// genNullComparison emits a null comparison for optional types.
func (g *Generator) genNullComparison(out *strings.Builder, e *ast.BinaryExpr, withParen bool) {
	var nonNullExpr ast.Expr
	if _, ok := e.Left.(*ast.NullLit); ok {
		nonNullExpr = e.Right
	} else {
		nonNullExpr = e.Left
	}

	isEq := e.Op == ast.BinEq
	// A narrowed optional is known not to be null: the check is a constant.
	if id, ok := nonNullExpr.(*ast.Ident); ok {
		if _, narrowed := g.narrowedTypes[id.Name]; narrowed {
			if isEq {
				out.WriteString("(0)")
			} else {
				out.WriteString("(1)")
			}
			return
		}
	}

	// Determine the type of the non-null side
	nonNullType := g.typeOfExpr(nonNullExpr)

	if ast.IsOptionalType(nonNullType) {
		inner := ast.OptionalInnerType(nonNullType)
		if ast.IsValueType(inner) {
			// Value-type optional: check .has_value
			if withParen {
				out.WriteString("(")
			}
			if isEq {
				out.WriteString("!")
			}
			g.genExpr(out, nonNullExpr)
			out.WriteString(".has_value")
			if withParen {
				out.WriteString(")")
			}
			return
		}
	}
	// Heap/struct optional: check == NULL or != NULL
	if withParen {
		out.WriteString("(")
	}
	g.genBorrowed(out, nonNullExpr)
	if isEq {
		out.WriteString(" == NULL")
	} else {
		out.WriteString(" != NULL")
	}
	if withParen {
		out.WriteString(")")
	}
}

// flattenStringConcat flattens a chain of BinaryExpr{BinAdd} nodes on strings
// into a list of leaf operands (left-to-right).
func (g *Generator) flattenStringConcat(expr ast.Expr) []ast.Expr {
	bin, ok := expr.(*ast.BinaryExpr)
	if !ok || bin.Op != ast.BinAdd || !(g.isStringExpr(bin.Left) || g.isStringExpr(bin.Right)) {
		return []ast.Expr{expr}
	}
	var result []ast.Expr
	result = append(result, g.flattenStringConcat(bin.Left)...)
	result = append(result, g.flattenStringConcat(bin.Right)...)
	return result
}

// genStringConcat generates a linearized string concatenation chain.
// It flattens nested BinAdd nodes, emits each operand that produces a +1 allocation
// into a temp variable (registered in pendingReleases), and chains dex_str_concat calls
// while releasing intermediates. Non-string operands are auto-coerced via StringBuilder.
func (g *Generator) genStringConcat(out *strings.Builder, expr *ast.BinaryExpr) {
	operands := g.flattenStringConcat(expr)

	if len(operands) < 2 {
		// Shouldn't happen, but handle defensively
		g.genExpr(out, operands[0])
		return
	}

	// Check if any operand is non-string (needs coercion)
	hasNonString := false
	for _, op := range operands {
		if !g.isStringExpr(op) {
			hasNonString = true
			break
		}
	}

	// For a simple 2-operand concat of two strings, release +1 operand temps inline
	if len(operands) == 2 && !hasNonString {
		leftNew := g.isNewAlloc(operands[0])
		rightNew := g.isNewAlloc(operands[1])
		if !leftNew && !rightNew {
			// Both borrowed — simple emit
			out.WriteString("dex_str_concat(")
			g.genExpr(out, operands[0])
			out.WriteString(", ")
			g.genExpr(out, operands[1])
			out.WriteString(")")
			return
		}
		// At least one operand is +1 — use statement-expression to release it
		out.WriteString("({ ")
		mark := g.inlineUnwindMark(out)
		lTmp := g.nextTemp()
		out.WriteString(fmt.Sprintf("DexString* %s = ", lTmp))
		g.genExpr(out, operands[0])
		out.WriteString("; ")
		if leftNew {
			g.inlineUnwindPush(out, mark, lTmp)
		}
		rTmp := g.nextTemp()
		out.WriteString(fmt.Sprintf("DexString* %s = ", rTmp))
		g.genExpr(out, operands[1])
		out.WriteString("; ")
		if rightNew {
			g.inlineUnwindPush(out, mark, rTmp)
		}
		resTmp := g.nextTemp()
		out.WriteString(fmt.Sprintf("DexString* %s = dex_str_concat(%s, %s); ", resTmp, lTmp, rTmp))
		if leftNew {
			out.WriteString(fmt.Sprintf("dex_release(%s); ", lTmp))
		}
		if rightNew {
			out.WriteString(fmt.Sprintf("dex_release(%s); ", rTmp))
		}
		g.inlineUnwindDrop(out, mark)
		out.WriteString(fmt.Sprintf("%s; })", resTmp))
		return
	}

	// For 3+ operands or coercion, use StringBuilder for efficient concatenation.
	g.usesStringBuilder = true
	g.usesString = true
	sbTmp := g.nextTemp()
	resTmp := g.nextTemp()
	out.WriteString("({ ")
	mark := g.inlineUnwindMark(out)
	out.WriteString(fmt.Sprintf("DexStringBuilder* %s = dex_sb_new(); ", sbTmp))
	g.inlineUnwindPush(out, mark, sbTmp)

	// Operands are evaluated left to right. A call whose result is hoisted to
	// the statement's prelude, as list() in list().len() is so it can be
	// released, would otherwise run before a call left in place to its left:
	// "a " + list().len() + " " + clear() + " " + list().len() read the list
	// twice before clearing it. So when two operands make calls, each one that
	// does is evaluated into the prelude, in order.
	calls := 0
	for _, op := range operands {
		if containsCall(op) {
			calls++
		}
	}
	ordered := calls >= 2 && g.hoistingEnabled()

	// Append each operand, handling both string and non-string types
	for _, op := range operands {
		if ordered && containsCall(op) {
			typ := g.typeOfExpr(op)
			if g.isStringExpr(op) || ast.IsHeapType(typ) {
				var val strings.Builder
				g.genBorrowed(&val, op)
				if g.isStringExpr(op) {
					out.WriteString(fmt.Sprintf("dex_sb_append_str(%s, %s); ", sbTmp, val.String()))
				} else {
					g.genAppendToSB(out, sbTmp, val.String(), typ)
				}
				continue
			}
			savedPrelude := g.stmtPrelude
			g.stmtPrelude = &strings.Builder{}
			var val strings.Builder
			g.genExpr(&val, op)
			nested := g.stmtPrelude.String()
			g.stmtPrelude = savedPrelude
			tmp := g.nextTemp()
			g.stmtPrelude.WriteString(nested)
			g.stmtPrelude.WriteString(fmt.Sprintf("%s %s = %s; ", g.cType(typ), tmp, val.String()))
			g.genAppendToSB(out, sbTmp, tmp, typ)
			continue
		}
		if g.isStringExpr(op) {
			tmpName := g.nextTemp()
			out.WriteString(fmt.Sprintf("DexString* %s = ", tmpName))
			g.genExpr(out, op)
			out.WriteString(fmt.Sprintf("; dex_sb_append_str(%s, %s); ", sbTmp, tmpName))
			if g.isNewAlloc(op) {
				out.WriteString(fmt.Sprintf("dex_release(%s); ", tmpName))
			}
		} else {
			typ := g.typeOfExpr(op)
			tmpName := g.nextTemp()
			out.WriteString(fmt.Sprintf("%s %s = ", g.cType(typ), tmpName))
			g.genExpr(out, op)
			out.WriteString("; ")
			g.genAppendToSB(out, sbTmp, tmpName, typ)
			// A heap operand that minted its reference is released here too.
			// Appending only reads it, and this branch is reached whenever
			// isStringExpr could not place the operand — so without this, any
			// future gap in that function silently becomes a leak rather than a
			// mis-typing.
			g.emitReleaseAppendedOperand(out, tmpName, typ, op)
		}
	}

	out.WriteString(fmt.Sprintf("DexString* %s = dex_sb_toString(%s); dex_release(%s); ", resTmp, sbTmp, sbTmp))
	g.inlineUnwindDrop(out, mark)
	out.WriteString(fmt.Sprintf("%s; })", resTmp))
}

func (g *Generator) inlineUnwindMark(out *strings.Builder) string {
	if !g.unwindTrackable(ast.TypeString) {
		return ""
	}
	mark := g.nextCleanupMark()
	out.WriteString(fmt.Sprintf("size_t %s = _dex_cleanup_top; ", mark))
	return mark
}

func (g *Generator) inlineUnwindPush(out *strings.Builder, mark, name string) {
	if mark != "" {
		out.WriteString(fmt.Sprintf("_dex_cleanup_push(%s); ", name))
	}
}

func (g *Generator) inlineUnwindDrop(out *strings.Builder, mark string) {
	if mark != "" {
		out.WriteString(fmt.Sprintf("_dex_cleanup_drop_to(%s); ", mark))
	}
}

// genAppendToSB appends a C value of the given type to a StringBuilder variable.
// Handles primitives, strings, structs, arrays, and enums.
func (g *Generator) genAppendToSB(out *strings.Builder, sbVar string, cExpr string, typ ast.Type) {
	switch typ {
	case ast.TypeInt:
		out.WriteString(fmt.Sprintf("dex_sb_append_int(%s, %s); ", sbVar, cExpr))
	case ast.TypeLong:
		out.WriteString(fmt.Sprintf("dex_sb_append_long(%s, %s); ", sbVar, cExpr))
	case ast.TypeDouble:
		out.WriteString(fmt.Sprintf("dex_sb_append_double(%s, %s); ", sbVar, cExpr))
	case ast.TypeBool:
		out.WriteString(fmt.Sprintf("dex_sb_append_bool(%s, %s); ", sbVar, cExpr))
	case ast.TypeChar:
		out.WriteString(fmt.Sprintf("dex_sb_append_char(%s, %s); ", sbVar, cExpr))
	case ast.TypeString:
		out.WriteString(fmt.Sprintf("dex_sb_append_str(%s, %s); ", sbVar, cExpr))
	default:
		if ast.IsFuncType(typ) {
			out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"<fn>\"); ", sbVar))
			return
		}
		// Auto-unwrap ref types: dereference and delegate to inner type
		if ast.IsRefType(typ) {
			innerType := ast.RefInnerType(typ)
			derefExpr := fmt.Sprintf("(*%s)", cExpr)
			g.genAppendToSB(out, sbVar, derefExpr, innerType)
			return
		}
		if ast.IsStructType(typ) {
			def := ast.GetStructDef(typ)
			if def == nil {
				out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"<struct>\"); ", sbVar))
				return
			}
			cnt := g.printCounter
			g.printCounter++
			structVar := fmt.Sprintf("_ps%d", cnt)
			cType := g.cType(typ)
			out.WriteString(fmt.Sprintf("{ %s %s = %s; ", cType, structVar, cExpr))
			out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"%s{\"); ", sbVar, def.Name))
			for i, f := range def.Fields {
				if i > 0 {
					out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \", \"); ", sbVar))
				}
				fieldExpr := fmt.Sprintf("%s.%s", structVar, f.Name)
				out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"%s: \"); ", sbVar, f.Name))
				g.genAppendToSB(out, sbVar, fieldExpr, f.Type)
			}
			out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"}\"); ", sbVar))
			out.WriteString("} ")
		} else if ast.IsArrayType(typ) {
			elemType := ast.ElementType(typ)
			cnt := g.printCounter
			g.printCounter++
			iterVar := fmt.Sprintf("_pi%d", cnt)
			arrVar := fmt.Sprintf("_pa%d", cnt)
			if ast.IsStructArrayType(typ) {
				out.WriteString(fmt.Sprintf("{ DexArrayStruct* %s = (DexArrayStruct*)%s; ", arrVar, cExpr))
			} else {
				out.WriteString(fmt.Sprintf("{ %s %s = %s; ", g.cType(typ), arrVar, cExpr))
			}
			out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"[\"); ", sbVar))
			out.WriteString(fmt.Sprintf("for (int %s = 0; %s < %s->len; %s++) { ", iterVar, iterVar, arrVar, iterVar))
			out.WriteString(fmt.Sprintf("if (%s > 0) dex_sb_append_cstr(%s, \", \"); ", iterVar, sbVar))
			elemExpr := fmt.Sprintf("%s->data[%s]", arrVar, iterVar)
			if ast.IsStructArrayType(typ) {
				elemCType := g.cType(elemType)
				elemExpr = fmt.Sprintf("*(%s*)dex_array_struct_get(%s, %s)", elemCType, arrVar, iterVar)
			}
			g.genAppendToSB(out, sbVar, elemExpr, elemType)
			out.WriteString("} ")
			out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"]\"); ", sbVar))
			out.WriteString("} ")
		} else if ast.IsPayloadEnumType(typ) {
			out.WriteString(fmt.Sprintf("%s(%s, %s); ", g.enumAppender(typ), sbVar, cExpr))
		} else if ast.IsEnumType(typ) {
			out.WriteString(fmt.Sprintf("dex_sb_append_int(%s, %s); ", sbVar, cExpr))
		} else {
			out.WriteString(fmt.Sprintf("dex_sb_append_cstr(%s, \"<unknown>\"); ", sbVar))
		}
	}
}

// genExprAsString emits code producing a DexString* from any expression,
// using a temporary StringBuilder for non-string types.
func (g *Generator) genExprAsString(out *strings.Builder, expr ast.Expr) {
	typ := g.typeOfExpr(expr)
	if typ == ast.TypeString {
		g.genExpr(out, expr)
		return
	}
	g.usesStringBuilder = true
	g.usesString = true
	sbTmp := g.nextTemp()
	valTmp := g.nextTemp()
	resTmp := g.nextTemp()
	out.WriteString("({ ")
	mark := g.inlineUnwindMark(out)
	out.WriteString(fmt.Sprintf("DexStringBuilder* %s = dex_sb_new(); ", sbTmp))
	g.inlineUnwindPush(out, mark, sbTmp)
	out.WriteString(fmt.Sprintf("%s %s = ", g.cType(typ), valTmp))
	g.genExpr(out, expr)
	out.WriteString("; ")
	g.genAppendToSB(out, sbTmp, valTmp, typ)
	g.emitReleaseAppendedOperand(out, valTmp, typ, expr)
	out.WriteString(fmt.Sprintf("DexString* %s = dex_sb_toString(%s); dex_release(%s); ", resTmp, sbTmp, sbTmp))
	g.inlineUnwindDrop(out, mark)
	out.WriteString(fmt.Sprintf("%s; })", resTmp))
}

// isStringExpr checks if an expression is known to produce a string type.
func (g *Generator) isStringExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.StringLit:
		return true
	case *ast.CallExpr:
		// Polymorphic return type: uses ResolvedType if set
		if e.ResolvedType != 0 {
			return e.ResolvedType == ast.TypeString
		}
		// Map method calls: get() on a map with string values
		if e.Module != "" {
			if mapType, ok := g.mapVars[e.Module]; ok {
				if e.Name == "get" {
					return ast.MapValueType(mapType) == ast.TypeString
				}
				return false
			}
			// Field chain map access (e.g., self.myMap.get("key"))
			if strings.Contains(e.Module, ".") {
				chainType := g.resolveFieldChainType(e.Module)
				if ast.IsMapType(chainType) {
					if e.Name == "get" {
						return ast.MapValueType(chainType) == ast.TypeString
					}
					return false
				}
			}
		}
		// StringBuilder methods that return strings
		if e.Module != "" && g.sbVars[e.Module] {
			return e.Name == "toString"
		}
		// String methods that return strings. The receiver may be a dotted field
		// path as well as a plain variable — self.tag.toUpper() inside a method —
		// which is the shape the map case above already handles. Missing it here
		// made the operand look non-string, and the non-string append path has no
		// release, so `return tag.toUpper() + "/" + x` leaked one string a call.
		if e.Module != "" {
			recvIsString := g.isStringVar(e.Module)
			if !recvIsString && strings.Contains(e.Module, ".") {
				recvIsString = g.resolveFieldChainType(e.Module) == ast.TypeString
			}
			if recvIsString {
				switch e.Name {
				case "toLower", "toUpper", "trim", "substring", "replace":
					return true
				}
				return false
			}
		}
		// A user module's function, as typeOfExpr finds it. Missing it made
		// `str.plain(1) == str.plain(1)` compare the two pointers and leak both.
		if e.Module != "" && g.userModules[e.Module] {
			if fn, ok := g.funcs[e.Module+"_"+e.Name]; ok {
				return fn.ReturnType == ast.TypeString
			}
		}
		// Check stdlib functions
		if e.Module != "" {
			funcDef, ok := g.lookupFunc(e.Module, e.Name)
			if ok {
				return funcDef.ReturnType == ast.TypeString
			}
			return false
		}
		// User-defined functions
		if fn, ok := g.funcs[e.Name]; ok {
			return fn.ReturnType == ast.TypeString
		}
	case *ast.Ident:
		return g.strVars[e.Name]
	case *ast.IndexExpr:
		// Check if indexing a map with string values
		if ident, ok := e.Array.(*ast.Ident); ok {
			if mapType, ok := g.mapVars[ident.Name]; ok {
				return ast.MapValueType(mapType) == ast.TypeString
			}
			if arrType, ok := g.arrVars[ident.Name]; ok {
				return arrType == ast.TypeArrayString
			}
		}
		return false
	case *ast.SliceExpr:
		return false // slice returns an array, not a string
	case *ast.BinaryExpr:
		if e.Op == ast.BinAdd {
			return g.isStringExpr(e.Left) || g.isStringExpr(e.Right)
		}
	case *ast.FieldAccessExpr:
		return g.typeOfExpr(e) == ast.TypeString
	case *ast.StringInterpExpr:
		return true
	}
	return false
}

// genPrintArray generates C code to print an array as [elem, elem, ...].
func (g *Generator) genPrintArray(out *strings.Builder, expr ast.Expr, arrType ast.Type, newline bool) {
	elemType := ast.ElementType(arrType)
	cnt := g.printCounter
	g.printCounter++
	iterVar := fmt.Sprintf("_pi%d", cnt)

	out.WriteString("do { ")

	// Store the array pointer in a temp variable
	arrVar := fmt.Sprintf("_pa%d", cnt)
	if ast.IsStructArrayType(arrType) {
		out.WriteString(fmt.Sprintf("DexArrayStruct* %s = (DexArrayStruct*)", arrVar))
	} else {
		out.WriteString(fmt.Sprintf("%s %s = ", g.cType(arrType), arrVar))
	}
	// Borrowed, so an array a call made only to be printed is released after.
	g.genBorrowed(out, expr)
	out.WriteString("; ")

	out.WriteString("printf(\"[\"); ")
	out.WriteString(fmt.Sprintf("for (int %s = 0; %s < %s->len; %s++) { ", iterVar, iterVar, arrVar, iterVar))
	out.WriteString(fmt.Sprintf("if (%s > 0) printf(\", \"); ", iterVar))

	// Generate print for each element
	elemExpr := fmt.Sprintf("%s->data[%s]", arrVar, iterVar)
	if ast.IsStructArrayType(arrType) {
		elemCType := g.cType(elemType)
		elemExpr = fmt.Sprintf("*(%s*)dex_array_struct_get(%s, %s)", elemCType, arrVar, iterVar)
	}
	g.genPrintElem(out, elemExpr, elemType)
	out.WriteString("; ")

	out.WriteString("} ")
	if newline {
		out.WriteString("printf(\"]\\n\"); ")
	} else {
		out.WriteString("printf(\"]\"); ")
	}
	out.WriteString("} while(0)")
}

// genPrintElem generates C code to print a single element given as a C expression string.
func (g *Generator) genPrintElem(out *strings.Builder, cExpr string, typ ast.Type) {
	if ast.IsFuncType(typ) {
		out.WriteString("printf(\"<fn>\")")
		return
	}
	if ast.IsArrayType(typ) {
		// Nested array: recurse
		elemType := ast.ElementType(typ)
		cnt := g.printCounter
		g.printCounter++
		iterVar := fmt.Sprintf("_pi%d", cnt)
		arrVar := fmt.Sprintf("_pa%d", cnt)

		if ast.IsStructArrayType(typ) {
			out.WriteString(fmt.Sprintf("{ DexArrayStruct* %s = (DexArrayStruct*)%s; ", arrVar, cExpr))
		} else {
			out.WriteString(fmt.Sprintf("{ %s %s = %s; ", g.cType(typ), arrVar, cExpr))
		}
		out.WriteString("printf(\"[\"); ")
		out.WriteString(fmt.Sprintf("for (int %s = 0; %s < %s->len; %s++) { ", iterVar, iterVar, arrVar, iterVar))
		out.WriteString(fmt.Sprintf("if (%s > 0) printf(\", \"); ", iterVar))

		innerExpr := fmt.Sprintf("%s->data[%s]", arrVar, iterVar)
		if ast.IsStructArrayType(typ) {
			innerCType := g.cType(elemType)
			innerExpr = fmt.Sprintf("*(%s*)dex_array_struct_get(%s, %s)", innerCType, arrVar, iterVar)
		}
		g.genPrintElem(out, innerExpr, elemType)
		out.WriteString("; ")

		out.WriteString("} printf(\"]\"); }")
		return
	}
	if ast.IsStructType(typ) {
		// Nested struct: recurse
		def := ast.GetStructDef(typ)
		if def == nil {
			out.WriteString(fmt.Sprintf("printf(\"%%d\", %s)", cExpr))
			return
		}
		cnt := g.printCounter
		g.printCounter++
		structVar := fmt.Sprintf("_ps%d", cnt)
		cType := g.cType(typ)
		out.WriteString(fmt.Sprintf("{ %s %s = %s; ", cType, structVar, cExpr))
		out.WriteString(fmt.Sprintf("printf(\"%s{\"); ", def.Name))
		for i, f := range def.Fields {
			if i > 0 {
				out.WriteString("printf(\", \"); ")
			}
			fieldExpr := fmt.Sprintf("%s.%s", structVar, f.Name)
			out.WriteString(fmt.Sprintf("printf(\"%s: \"); ", f.Name))
			g.genPrintElem(out, fieldExpr, f.Type)
			out.WriteString("; ")
		}
		out.WriteString("printf(\"}\"); }")
		return
	}
	// Primitive types
	switch typ {
	case ast.TypeChar:
		out.WriteString(fmt.Sprintf("printf(\"%%c\", %s)", cExpr))
	case ast.TypeInt:
		out.WriteString(fmt.Sprintf("printf(\"%%d\", %s)", cExpr))
	case ast.TypeLong:
		out.WriteString(fmt.Sprintf("printf(\"%%ld\", %s)", cExpr))
	case ast.TypeDouble:
		out.WriteString(fmt.Sprintf("printf(\"%%f\", %s)", cExpr))
	case ast.TypeString:
		out.WriteString(fmt.Sprintf("printf(\"%%s\", (%s) ? (%s)->data : \"\")", cExpr, cExpr))
	case ast.TypeBool:
		out.WriteString(fmt.Sprintf("printf(\"%%s\", (%s) ? \"true\" : \"false\")", cExpr))
	default:
		// enums and other integer-like types
		out.WriteString(fmt.Sprintf("printf(\"%%d\", %s)", cExpr))
	}
}

// genPrintStruct generates C code to print a struct as Name{field: value, ...}.
func (g *Generator) genPrintStruct(out *strings.Builder, expr ast.Expr, structType ast.Type, newline bool) {
	def := ast.GetStructDef(structType)
	if def == nil {
		out.WriteString("printf(\"<unknown struct>\")")
		return
	}
	cnt := g.printCounter
	g.printCounter++
	structVar := fmt.Sprintf("_ps%d", cnt)
	cType := g.cType(structType)

	out.WriteString("do { ")
	// If expr is a ref type (&Struct), dereference the pointer
	exprType := g.typeOfExpr(expr)
	if ast.IsRefType(exprType) {
		out.WriteString(fmt.Sprintf("%s %s = *(", cType, structVar))
		g.genExpr(out, expr)
		out.WriteString("); ")
	} else {
		out.WriteString(fmt.Sprintf("%s %s = ", cType, structVar))
		g.genBorrowed(out, expr)
		out.WriteString("; ")
	}

	out.WriteString(fmt.Sprintf("printf(\"%s{\"); ", def.Name))
	for i, f := range def.Fields {
		if i > 0 {
			out.WriteString("printf(\", \"); ")
		}
		fieldExpr := fmt.Sprintf("%s.%s", structVar, f.Name)
		out.WriteString(fmt.Sprintf("printf(\"%s: \"); ", f.Name))
		g.genPrintElem(out, fieldExpr, f.Type)
		out.WriteString("; ")
	}
	if newline {
		out.WriteString("printf(\"}\\n\"); ")
	} else {
		out.WriteString("printf(\"}\"); ")
	}
	out.WriteString("} while(0)")
}

// genZeroValue emits the C zero value for a DexLang type.
// int/long/char → 0, double → 0.0, bool → 0, string → dex_string_from_lit(""),
// structs → recursive zero-init, arrays/other pointers → NULL.
func (g *Generator) genZeroValue(out *strings.Builder, typ ast.Type) {
	switch typ {
	case ast.TypeInt, ast.TypeChar:
		out.WriteString("0")
	case ast.TypeLong:
		out.WriteString("0L")
	case ast.TypeDouble:
		out.WriteString("0.0")
	case ast.TypeBool:
		out.WriteString("0")
	case ast.TypeString:
		out.WriteString(g.litRef(""))
	case ast.TypeMutex:
		out.WriteString("PTHREAD_MUTEX_INITIALIZER")
	case ast.TypeJsonValue:
		// A zero json.Value is the JSON null, so reading an unset field behaves
		// the same as reading an absent key.
		out.WriteString("dex_jv_null()")
	default:
		if ast.IsStructType(typ) {
			def := ast.GetStructDef(typ)
			if def == nil {
				out.WriteString("((" + g.cType(typ) + "){ 0 })")
				return
			}
			cName := "Dex_" + def.Name
			out.WriteString(fmt.Sprintf("(%s){ ", cName))
			for i, f := range def.Fields {
				if i > 0 {
					out.WriteString(", ")
				}
				out.WriteString(fmt.Sprintf(".%s = ", f.Name))
				g.genZeroValue(out, f.Type)
			}
			out.WriteString(" }")
			return
		}
		// Arrays, optionals, and other pointer types: NULL
		out.WriteString("NULL")
	}
}

// genStringInterpExpr generates code for string interpolation: "Hello, ${name}!"
// This desugars to StringBuilder-based concatenation.
func (g *Generator) genStringInterpExpr(out *strings.Builder, e *ast.StringInterpExpr) {
	// Collect all parts as a flat list for genAppendToSB
	// Use statement expression: ({ ... })
	sbName := fmt.Sprintf("_interp_sb_%d", g.tempCounter)
	resultName := fmt.Sprintf("_interp_result_%d", g.tempCounter)
	g.tempCounter++

	out.WriteString("({ ")
	mark := g.inlineUnwindMark(out)
	out.WriteString(fmt.Sprintf("DexStringBuilder* %s = dex_sb_new(); ", sbName))
	g.inlineUnwindPush(out, mark, sbName)

	for _, part := range e.Parts {
		if strLit, ok := part.(*ast.StringLit); ok {
			if strLit.Value != "" {
				// By length, so a NUL in the literal does not end it.
				lit := cQuote(strLit.Value)
				out.WriteString(fmt.Sprintf("dex_sb_append_n(%s, %s, sizeof(%s) - 1); ", sbName, lit, lit))
			}
		} else {
			// Expression part — use genAppendToSB
			partType := g.typeOfExpr(part)
			g.genAppendExprToSB(out, sbName, part, partType)
			out.WriteString("; ")
		}
	}

	out.WriteString(fmt.Sprintf("DexString* %s = dex_sb_toString(%s); ", resultName, sbName))
	out.WriteString(fmt.Sprintf("dex_release(%s); ", sbName))
	g.inlineUnwindDrop(out, mark)
	out.WriteString(fmt.Sprintf("%s; })", resultName))
}

// genAppendExprToSB appends an expression's value to a StringBuilder.
func (g *Generator) genAppendExprToSB(out *strings.Builder, sbName string, expr ast.Expr, typ ast.Type) {
	switch typ {
	case ast.TypeString:
		if g.isNewAlloc(expr) {
			tmp := g.nextTemp()
			out.WriteString(fmt.Sprintf("{ DexString* %s = ", tmp))
			g.genExpr(out, expr)
			out.WriteString(fmt.Sprintf("; dex_sb_append_str(%s, %s); dex_release(%s); }", sbName, tmp, tmp))
			break
		}
		out.WriteString(fmt.Sprintf("dex_sb_append_str(%s, ", sbName))
		g.genExpr(out, expr)
		out.WriteString(")")
	case ast.TypeInt:
		out.WriteString(fmt.Sprintf("dex_sb_append_int(%s, ", sbName))
		g.genExpr(out, expr)
		out.WriteString(")")
	case ast.TypeLong:
		out.WriteString(fmt.Sprintf("dex_sb_append_long(%s, ", sbName))
		g.genExpr(out, expr)
		out.WriteString(")")
	case ast.TypeDouble:
		out.WriteString(fmt.Sprintf("dex_sb_append_double(%s, ", sbName))
		g.genExpr(out, expr)
		out.WriteString(")")
	case ast.TypeBool:
		// dex_sb_append_bool rather than a ternary over two cstr appends: the
		// ternary form emitted the expression twice, so an interpolated call
		// ran twice.
		out.WriteString(fmt.Sprintf("dex_sb_append_bool(%s, ", sbName))
		g.genExpr(out, expr)
		out.WriteString(")")
	case ast.TypeChar:
		out.WriteString(fmt.Sprintf("dex_sb_append_char(%s, ", sbName))
		g.genExpr(out, expr)
		out.WriteString(")")
	default:
		// For other types, use genExprAsString and append
		out.WriteString("{ DexString* _interp_tmp = ")
		g.genExprAsString(out, expr)
		out.WriteString(fmt.Sprintf("; dex_sb_append_str(%s, _interp_tmp); dex_release(_interp_tmp); }", sbName))
	}
}

func (g *Generator) emitReleaseAppendedOperand(out *strings.Builder, tmp string, typ ast.Type, expr ast.Expr) {
	if !ast.NeedsRelease(typ) {
		return
	}
	var rel strings.Builder
	if ast.IsStructType(typ) {
		if g.borrowsHeapValue(expr) {
			return
		}
		if _, _, isLit := structAssignments(expr); isLit {
			g.emitRetainStructLitFields(&rel, "", tmp, typ, expr)
		}
	} else if !g.isNewAlloc(expr) {
		return
	}
	g.emitReleaseVar(&rel, "", tmp, typ)
	out.WriteString(strings.ReplaceAll(rel.String(), "\n", " "))
}

func (g *Generator) enumAppender(typ ast.Type) string {
	ed := ast.GetEnumDef(typ)
	name := "dex_enum_" + ed.Name + "_append"
	if g.enumAppenders[name] {
		return name
	}
	if g.enumAppenders == nil {
		g.enumAppenders = make(map[string]bool)
	}
	g.enumAppenders[name] = true
	fmt.Fprintf(&g.enumAppenderProtos, "static void %s(DexStringBuilder* _sb, Dex_%s* _e);\n", name, ed.Name)
	var body strings.Builder
	fmt.Fprintf(&body, "static void %s(DexStringBuilder* _sb, Dex_%s* _e) {\n", name, ed.Name)
	body.WriteString("    switch (_e->tag) {\n")
	for i, v := range ed.Variants {
		fmt.Fprintf(&body, "        case %s: ", g.enumTagName(ed.Name, v))
		fields := ed.Payloads[i]
		if len(fields) == 0 {
			fmt.Fprintf(&body, "dex_sb_append_cstr(_sb, %q); break;\n", v)
			continue
		}
		fmt.Fprintf(&body, "dex_sb_append_cstr(_sb, %q); ", v+"(")
		for j, ft := range fields {
			if j > 0 {
				body.WriteString("dex_sb_append_cstr(_sb, \", \"); ")
			}
			g.genAppendToSB(&body, "_sb", fmt.Sprintf("_e->u.v_%s.f%d", v, j), ft)
		}
		body.WriteString("dex_sb_append_cstr(_sb, \")\"); break;\n")
	}
	body.WriteString("        default: break;\n    }\n}\n")
	g.enumAppenderBodies.WriteString(body.String())
	return name
}
