package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// isPrimitiveRef returns true when the type is a ref wrapping a primitive type.
func isPrimitiveRef(t ast.Type) bool {
	if !ast.IsRefType(t) {
		return false
	}
	inner := ast.RefInnerType(t)
	return inner == ast.TypeInt || inner == ast.TypeLong || inner == ast.TypeDouble || inner == ast.TypeBool || inner == ast.TypeChar
}

func (g *Generator) genExpr(out *strings.Builder, expr ast.Expr) {
	switch e := expr.(type) {
	case *ast.IntLit:
		out.WriteString(fmt.Sprintf("%d", e.Value))

	case *ast.CharLit:
		switch e.Value {
		case '\'':
			out.WriteString("'\\''")
		case '\\':
			out.WriteString("'\\\\'")
		case '\n':
			out.WriteString("'\\n'")
		case '\t':
			out.WriteString("'\\t'")
		case '\r':
			// A raw carriage return inside a C char literal reads as a line end.
			out.WriteString("'\\r'")
		default:
			// A char is a byte. A NUL or another control byte written raw is
			// a stray byte in the C source, and one past 0x7f would be
			// written as its UTF-8 sequence, two bytes in one char literal.
			if e.Value < 0x20 || (e.Value >= 0x7f && e.Value <= 0xff) {
				out.WriteString(fmt.Sprintf("'\\%03o'", e.Value))
			} else {
				out.WriteString(fmt.Sprintf("'%c'", e.Value))
			}
		}

	case *ast.FloatLit:
		out.WriteString(fmt.Sprintf("%g", e.Value))

	case *ast.BoolLit:
		if e.Value {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}

	case *ast.StringLit:
		out.WriteString(g.litRef(e.Value))

	case *ast.NullLit:
		out.WriteString("NULL")

	case *ast.MutexLit:
		// Static initialiser, so it works equally as a local, a global, or a
		// designated initialiser inside a struct literal.
		out.WriteString("PTHREAD_MUTEX_INITIALIZER")

	case *ast.Ident:
		if narrowed, ok := g.narrowedVars[e.Name]; ok {
			out.WriteString(narrowed)
		} else if t, ok := g.varTypes[e.Name]; ok && isPrimitiveRef(t) {
			out.WriteString(fmt.Sprintf("(*%s)", e.Name))
		} else if _, isVar := g.varTypes[e.Name]; !isVar {
			// A top-level function named where a value is expected becomes a
			// closure with no environment.
			if fn, isFn := g.funcs[e.Name]; isFn {
				var params []ast.Type
				for _, p := range fn.Params {
					params = append(params, p.Type)
				}
				g.genFuncValue(out, e.Name, ast.FuncTypeOf(params, fn.ReturnType))
			} else {
				out.WriteString(e.Name)
			}
		} else {
			out.WriteString(e.Name)
		}

	case *ast.BinaryExpr:
		// Check if this is a null comparison
		if g.isNullComparison(e) {
			g.genNullComparison(out, e, true)
			return
		}
		// Check if this is a string operation
		if g.isStringExpr(e.Left) || g.isStringExpr(e.Right) {
			switch e.Op {
			case ast.BinAdd:
				g.genStringConcat(out, e)
				return
			case ast.BinEq, ast.BinStrictEq:
				g.genStringCompare(out, e, "==")
				return
			case ast.BinNeq, ast.BinStrictNeq:
				g.genStringCompare(out, e, "!=")
				return
			}
		}

		// The operands of a short-circuit must not be hoisted out of it: the
		// right-hand side may never be evaluated, and a hoisted declaration
		// would evaluate it anyway. See genCondition.
		if e.Op == ast.BinAnd || e.Op == ast.BinOr {
			g.genShortCircuit(out, e)
			return
		}

		// Cross-numeric operations: cast narrower operand to wider type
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
			out.WriteString("(")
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
			out.WriteString(")")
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
		out.WriteString("(")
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
		out.WriteString(")")

	case *ast.UnaryExpr:
		out.WriteString("(")
		switch e.Op {
		case ast.UnaryNeg:
			out.WriteString("-")
		case ast.UnaryNot:
			out.WriteString("!")
		}
		g.genExpr(out, e.Operand)
		out.WriteString(")")

	case *ast.IndexExpr:
		// Check if this is a map index
		arrType := g.typeOfExpr(e.Array)
		if arrType == ast.TypeJsonValue {
			// int index reads an array position, string index reads a key.
			g.genJsonValueIndex(out, e)
			break
		}
		// The indexed container is written into the output more than once — the
		// bounds check reads its length and the access reads its data — so it is
		// rendered once here and that text reused. genBorrowed leaves a plain
		// variable inline exactly as before, and hoists a container the
		// expression minted: csv.split(",")[2] indexes an array nobody else
		// holds, and without the hoist that array is never released.
		var arrBuf strings.Builder
		g.genBorrowed(&arrBuf, e.Array)
		arrC := arrBuf.String()
		if ast.IsMapType(arrType) {
			suffix := g.mapSuffix(arrType)
			out.WriteString(fmt.Sprintf("dex_map_%s_get(%s, ", suffix, arrC))
			g.genBorrowed(out, e.Index)
			out.WriteString(")")
			break
		}
		// Check if this is a struct array index
		if ast.IsStructArrayType(arrType) {
			elemType := ast.ElementType(arrType)
			elemCType := g.cType(elemType)
			out.WriteString(fmt.Sprintf("(*(%s*)dex_array_struct_get(%s, dex_checked_index(", elemCType, arrC))
			g.genExpr(out, e.Index)
			out.WriteString(fmt.Sprintf(", %s->len)))", arrC))
		} else {
			out.WriteString(fmt.Sprintf("(%s->data[dex_checked_index(", arrC))
			g.genExpr(out, e.Index)
			out.WriteString(fmt.Sprintf(", %s->len)])", arrC))
		}

	case *ast.SliceExpr:
		arrType := g.typeOfExpr(e.Array)
		var fn string
		switch arrType {
		case ast.TypeArrayInt:
			fn = "dex_array_int_slice"
		case ast.TypeArrayBool:
			fn = "dex_array_bool_slice"
		case ast.TypeArrayString:
			fn = "dex_array_string_slice"
		case ast.TypeArrayLong:
			fn = "dex_array_long_slice"
		case ast.TypeArrayDouble:
			fn = "dex_array_double_slice"
		case ast.TypeArrayChar:
			fn = "dex_array_char_slice"
		default:
			if ast.IsStructArrayType(arrType) {
				fn = "dex_array_struct_slice"
			}
		}
		subj := g.nextTemp()
		res := g.nextTemp()
		cT := g.cType(arrType)
		out.WriteString(fmt.Sprintf("({ %s %s = ", cT, subj))
		g.genExpr(out, e.Array)
		out.WriteString(fmt.Sprintf("; %s %s = %s(%s, ", cT, res, fn, subj))
		if e.Start != nil {
			g.genExpr(out, e.Start)
		} else {
			out.WriteString("0")
		}
		out.WriteString(", ")
		if e.End != nil {
			g.genExpr(out, e.End)
		} else {
			out.WriteString(subj + "->len")
		}
		out.WriteString("); ")
		if fn == "dex_array_struct_slice" {
			// The runtime copies the elements' bytes, so the slice shares every
			// string, array and enum node they point at with the array it came
			// from, and both release them. Each copied element takes its own
			// references, as a struct copied out of an array does.
			elemType := ast.StructArrayElemType(arrType)
			at := g.nextTemp()
			var retains strings.Builder
			g.emitRetainValue(&retains, " ", fmt.Sprintf("((%s*)%s->data)[%s]", g.cType(elemType), res, at), elemType)
			if retains.Len() > 0 {
				out.WriteString(fmt.Sprintf("for (int %s = 0; %s < %s->len; %s++) {%s} ",
					at, at, res, at, strings.ReplaceAll(retains.String(), "\n", "")))
			}
		}
		if g.isNewAlloc(e.Array) {
			var rel strings.Builder
			g.emitReleaseVar(&rel, "", subj, arrType)
			out.WriteString(strings.ReplaceAll(rel.String(), "\n", " "))
		}
		out.WriteString(res + "; })")

	case *ast.ArrayLitExpr:
		if e.AsJsonValue {
			g.genJsonValue(out, e)
			break
		}
		g.genArrayLitExpr(out, e)

	case *ast.ObjectLitExpr:
		g.genJsonValue(out, e)

	case *ast.StructLitExpr:
		cName := "Dex_" + e.Name
		structType, _ := ast.LookupStructType(e.Name)
		structDef := ast.GetStructDef(structType)
		guarded := g.structLitNeedsUnwindGuard(e, structDef)
		guardMark, guardTmp := "", ""
		if guarded {
			guardMark = g.nextCleanupMark()
			guardTmp = g.nextTemp()
			out.WriteString(fmt.Sprintf("({ size_t %s = _dex_cleanup_top; %s %s = ", guardMark, cName, guardTmp))
		}
		out.WriteString(fmt.Sprintf("(%s){ ", cName))
		// Track which fields are explicitly provided
		provided := make(map[string]bool, len(e.FieldNames))
		for _, fn := range e.FieldNames {
			provided[fn] = true
		}
		first := true
		// Emit explicitly provided fields
		for i, fn := range e.FieldNames {
			if !first {
				out.WriteString(", ")
			}
			first = false
			out.WriteString(fmt.Sprintf(".%s = ", fn))
			// Insert & for ref-typed fields (only if arg is not already a ref)
			var fieldType ast.Type
			if structDef != nil {
				for _, f := range structDef.Fields {
					if f.Name != fn {
						continue
					}
					fieldType = f.Type
					if ast.IsRefType(f.Type) {
						argType := g.typeOfExpr(e.FieldValues[i])
						if !ast.IsRefType(argType) {
							out.WriteString("&")
						}
					}
					break
				}
			}
			if guarded && g.structLitFieldOwned(fieldType, e.FieldValues[i]) {
				g.genGuardedFieldValue(out, fieldType, e.FieldValues[i])
				continue
			}
			// An interface-typed field takes a box the struct then owns, so
			// the coercion happens here and the struct's cleanup releases it.
			if ast.IsInterfaceType(fieldType) &&
				!ast.IsInterfaceType(g.typeOfExpr(e.FieldValues[i])) {
				g.genInterfaceValue(out, e.FieldValues[i], fieldType)
			} else if ast.IsStructOptionalType(fieldType) {
				g.genOptionalStructOwned(out, e.FieldValues[i], fieldType)
			} else if ast.IsOptionalType(fieldType) && ast.IsValueType(ast.OptionalInnerType(fieldType)) {
				g.genOptionalArg(out, e.FieldValues[i], fieldType)
			} else {
				g.genExpr(out, e.FieldValues[i])
			}
		}
		// Emit zero values for missing fields
		if structDef != nil {
			for _, f := range structDef.Fields {
				if provided[f.Name] {
					continue
				}
				if !first {
					out.WriteString(", ")
				}
				first = false
				out.WriteString(fmt.Sprintf(".%s = ", f.Name))
				g.genZeroValue(out, f.Type)
			}
		}
		out.WriteString(" }")
		if guarded {
			out.WriteString(fmt.Sprintf("; _dex_cleanup_drop_to(%s); %s; })", guardMark, guardTmp))
		}

	case *ast.FieldAccessExpr:
		if e.IsMethodValue {
			g.genMethodValueExpr(out, e)
			break
		}
		// Reading a field only borrows it, but the *subject* may have been
		// built on the spot: `parse(x).ok` returns a struct that nothing binds,
		// and a struct owns its heap fields, so without this the fields had
		// nobody to release them — one leak per call. genBorrowed already
		// knows how to hold a struct for the length of the statement; the field
		// access just has to ask it to.
		g.genBorrowed(out, e.Object)
		objType := g.typeOfExpr(e.Object)
		// Optional structs are represented as Dex_Foo*, so they dereference too.
		if ast.IsRefType(objType) || (ast.IsOptionalType(objType) && ast.IsStructType(ast.OptionalInnerType(objType))) {
			out.WriteString(fmt.Sprintf("->%s", e.Field))
		} else {
			out.WriteString(fmt.Sprintf(".%s", e.Field))
		}

	case *ast.CallExpr:
		g.genCallRefreshingUnwind(out, e)

	case *ast.SpawnExpr:
		g.genSpawnExpr(out, e)

	case *ast.ChannelExpr:
		ctyp := g.cType(e.ElemType)
		out.WriteString(fmt.Sprintf("dex_chan_new(sizeof(%s), 64, %s)", ctyp, g.chanElemCleanup(e.ElemType)))

	case *ast.EnumAccessExpr:
		// A payload enum's fieldless variant is still a box, so naming it is a
		// call rather than a constant.
		if ast.IsPayloadEnumType(e.EnumType) {
			out.WriteString(fmt.Sprintf("%s()", g.enumCtorName(e.EnumName, e.Variant)))
			break
		}
		out.WriteString(fmt.Sprintf("Dex_%s_%s", e.EnumName, e.Variant))

	case *ast.EnumCtorExpr:
		g.genEnumCtor(out, e)

	case *ast.MapLitExpr:
		if e.AsJsonValue {
			g.genJsonValue(out, e)
			break
		}
		// An empty map in expression position — a struct literal field, say —
		// is just a fresh map of the type the context supplied.
		out.WriteString(fmt.Sprintf("dex_map_%s_new()", g.mapSuffix(e.MapType)))

	case *ast.ReceiveExpr:
		// receive in expression context — should typically be handled by LetStmt
		// Generate a temp variable
		srcType := g.typeOfExpr(e.Source)
		var elemType ast.Type
		if ast.IsChanType(srcType) {
			elemType = ast.ChanElemType(srcType)
		} else if ast.IsTaskType(srcType) {
			elemType = ast.TaskReturnType(srcType)
		} else {
			elemType = ast.TypeInt
		}
		if e.Timeout != nil {
			g.genTimedReceive(out, e, elemType)
			break
		}
		if elemType == ast.TypeVoid {
			// A task that returns nothing sends a placeholder when it finishes,
			// so receiving on it waits for it and yields nothing.
			out.WriteString("({ int _recv_tmp; dex_chan_recv(")
			g.genExpr(out, e.Source)
			out.WriteString(", &_recv_tmp); (void)_recv_tmp; })")
			break
		}
		ctyp := g.cType(elemType)
		// This is for nested expressions. For let statements, genStmt handles it specially.
		out.WriteString(fmt.Sprintf("({ %s _recv_tmp; dex_chan_recv(", ctyp))
		g.genExpr(out, e.Source)
		out.WriteString(", &_recv_tmp); _recv_tmp; })")

	case *ast.StringInterpExpr:
		g.genStringInterpExpr(out, e)

	case *ast.MatchExpr:
		g.genMatchExpr(out, e)

	case *ast.LambdaExpr:
		g.genLambdaClosure(out, e)
	}
}

// resolveFieldChainC converts a dotted field chain like "self.mu" to the correct
// C accessor chain, using "->" for ref/pointer types and "." for value types.
func (g *Generator) resolveFieldChainC(chain string) string {
	if !strings.Contains(chain, ".") {
		return chain
	}
	parts := strings.SplitN(chain, ".", 2)
	// A narrowed Struct? is read through its narrowed copy, as a bare name is:
	// `u.tags.len()` inside `if (u != null)` named the box pointer.
	if narrowed, ok := g.narrowedVars[parts[0]]; ok {
		return narrowed + "." + parts[1]
	}
	baseType, ok := g.varTypes[parts[0]]
	if !ok {
		return chain
	}
	if ast.IsRefType(baseType) {
		return parts[0] + "->" + parts[1]
	}
	return chain
}

// resolveFieldChainType resolves the type of a dotted field chain like "self.database".
func (g *Generator) resolveFieldChainType(chain string) ast.Type {
	if !strings.Contains(chain, ".") {
		// A bare name keeps its declared type: a method on a narrowed optional
		// is generated through the pointer, and resolving it to the inner type
		// made that `&n` of a pointer.
		if t, ok := g.varTypes[chain]; ok {
			return t
		}
		return ast.TypeVoid
	}
	parts := strings.Split(chain, ".")
	current := g.narrowedOrDeclared(parts[0])
	if current == ast.TypeVoid {
		return ast.TypeVoid
	}
	// Every segment after the first names a field of the type before it, so a
	// chain of any depth resolves the way one of length two always did.
	for _, field := range parts[1:] {
		if ast.IsRefType(current) {
			current = ast.RefInnerType(current)
		}
		if !ast.IsStructType(current) {
			return ast.TypeVoid
		}
		def := ast.GetStructDef(current)
		if def == nil {
			return ast.TypeVoid
		}
		next := ast.TypeVoid
		for _, f := range def.Fields {
			if f.Name == field {
				next = f.Type
				break
			}
		}
		if next == ast.TypeVoid {
			return ast.TypeVoid
		}
		current = next
	}
	return current
}

// narrowedOrDeclared is the type a field chain starts from: the inner type of
// an optional a null check has narrowed, otherwise the declared one. A chain
// starting at a narrowed `c: C?` read C? and found no fields, so
// c.name.trim() lost its receiver and compiled to a bare trim().
func (g *Generator) narrowedOrDeclared(name string) ast.Type {
	if t, ok := g.narrowedTypes[name]; ok {
		return t
	}
	if t, ok := g.varTypes[name]; ok {
		return t
	}
	return ast.TypeVoid
}

// fieldChainC renders a dotted receiver — "cmd.action" — as the C that reads it,
// so a method call on a field emits the same access an expression would.
func (g *Generator) fieldChainC(chain string) string {
	parts := strings.Split(chain, ".")
	var expr ast.Expr = &ast.Ident{Name: parts[0]}
	for _, field := range parts[1:] {
		expr = &ast.FieldAccessExpr{Object: expr, Field: field}
	}
	var out strings.Builder
	g.genExpr(&out, expr)
	return out.String()
}

// genStringCompare generates a string equality test.
//
// When an operand allocates — `s.trim() == want`, a concatenation, an
// interpolation — the comparison only reads the bytes and nobody else owns the
// result, so it has to be released here. It is done inside a statement
// expression rather than by hoisting into the enclosing statement for two
// reasons, and the second one is the important one:
//
// A condition is not a statement. `if` and `while` generate their condition
// with no prelude to hoist into, so a minted operand there was simply leaked —
// one object per evaluation, which in a loop is one per iteration.
//
// Hoisting out of a condition would also break short-circuiting. In
// `if (!s.isEmpty() && s.substring(0, 1) == "a")` the right-hand operand must
// not be evaluated when the left is false, and a hoisted declaration ahead of
// the `if` evaluates it unconditionally — turning a leak into a crash. A
// statement expression evaluates exactly where it stands, so the guard still
// guards.
func (g *Generator) genStringCompare(out *strings.Builder, e *ast.BinaryExpr, op string) {
	leftOwned := !isStringLiteral(e.Left) && g.isNewAlloc(e.Left)
	rightOwned := !isStringLiteral(e.Right) && g.isNewAlloc(e.Right)
	neg := ""
	if op == "!=" {
		neg = "!"
	}

	if !leftOwned && !rightOwned {
		out.WriteString("(" + neg + g.stringEqExpr(g.stringOperand(e.Left), g.stringOperand(e.Right)) + ")")
		return
	}

	out.WriteString("({ ")
	left, right := "", ""
	if leftOwned {
		left = g.nextTemp()
		out.WriteString(fmt.Sprintf("DexString* %s = ", left))
		g.genExpr(out, e.Left)
		out.WriteString("; ")
	} else {
		left = g.stringOperand(e.Left)
	}
	if rightOwned {
		right = g.nextTemp()
		out.WriteString(fmt.Sprintf("DexString* %s = ", right))
		g.genExpr(out, e.Right)
		out.WriteString("; ")
	} else {
		right = g.stringOperand(e.Right)
	}

	result := g.nextTemp()
	out.WriteString(fmt.Sprintf("_Bool %s = %s%s; ", result, neg, g.stringEqExpr(left, right)))
	if leftOwned {
		out.WriteString(fmt.Sprintf("dex_release(%s); ", left))
	}
	if rightOwned {
		out.WriteString(fmt.Sprintf("dex_release(%s); ", right))
	}
	out.WriteString(fmt.Sprintf("%s; })", result))
}

func (g *Generator) stringOperand(expr ast.Expr) string {
	if lit, ok := expr.(*ast.StringLit); ok {
		return cQuote(lit.Value)
	}
	var b strings.Builder
	g.genBorrowed(&b, expr)
	return b.String()
}

func (g *Generator) stringEqExpr(left, right string) string {
	leftLit := strings.HasPrefix(left, "\"")
	rightLit := strings.HasPrefix(right, "\"")
	switch {
	case leftLit && rightLit:
		return fmt.Sprintf("(sizeof(%s) == sizeof(%s) && memcmp(%s, %s, sizeof(%s)) == 0)", left, right, left, right, left)
	case rightLit:
		return fmt.Sprintf("dex_str_eq_lit(%s, %s, sizeof(%s) - 1)", left, right, right)
	case leftLit:
		return fmt.Sprintf("dex_str_eq_lit(%s, %s, sizeof(%s) - 1)", right, left, left)
	}
	return fmt.Sprintf("dex_str_eq(%s, %s)", left, right)
}

func isStringLiteral(expr ast.Expr) bool {
	_, ok := expr.(*ast.StringLit)
	return ok
}

// genStringData generates the raw C string (->data) for use in strcmp etc.
// The consumer only reads the bytes, so an operand that allocates is hoisted to a
// statement-scoped temporary and released once the statement is done; reading
// ->data off an unowned temporary would otherwise leak it.
func (g *Generator) genStringData(out *strings.Builder, expr ast.Expr) {
	if lit, ok := expr.(*ast.StringLit); ok {
		// String literals: just emit the C string literal directly for strcmp
		out.WriteString(cQuote(lit.Value))
		return
	}
	g.genBorrowed(out, expr)
	out.WriteString("->data")
}

// genArrayLitExpr builds an array literal in expression position — a struct
// literal field, a call argument, a return value. The let-statement path fills
// the backing storage directly; here the array has to be a value, so it is
// built inside a statement expression.
func (g *Generator) genArrayLitExpr(out *strings.Builder, e *ast.ArrayLitExpr) {
	arrType := ast.ArrayTypeOf(e.ElemType)
	if ast.IsStructType(e.ElemType) || ast.IsStructArrayType(arrType) {
		arrType = ast.StructArrayTypeOf(e.ElemType)
		elemCType := g.cType(e.ElemType)
		tmp := g.nextTemp()
		out.WriteString("({ ")
		mark := g.inlineUnwindMark(out)
		out.WriteString(fmt.Sprintf("DexArrayStruct* %s = dex_array_struct_new(sizeof(%s), %s); ",
			tmp, elemCType, g.structArrayCleanupFunc(e.ElemType)))
		g.inlineUnwindPush(out, mark, tmp)
		for _, elem := range e.Elems {
			g.genStructArrayLitElem(out, tmp, e.ElemType, elem)
			out.WriteString(" ")
		}
		g.inlineUnwindDrop(out, mark)
		out.WriteString(fmt.Sprintf("%s; })", tmp))
		return
	}

	tmp := g.nextTemp()
	out.WriteString("({ ")
	mark := g.inlineUnwindMark(out)
	out.WriteString(fmt.Sprintf("%s %s = %s(); ", g.cType(arrType), tmp, g.arrayNewFunc(arrType)))
	g.inlineUnwindPush(out, mark, tmp)
	for _, elem := range e.Elems {
		g.genArrayLitElem(out, tmp, arrType, elem)
		out.WriteString(" ")
	}
	g.inlineUnwindDrop(out, mark)
	out.WriteString(fmt.Sprintf("%s; })", tmp))
}

// genTimedReceive is receive(ch, ms): the received value, which the receive
// minted, moves into the optional, and a timeout gives the optional's null.
func (g *Generator) genTimedReceive(out *strings.Builder, e *ast.ReceiveExpr, elem ast.Type) {
	opt := ast.OptionalTypeOf(elem)
	val, res := g.nextTemp(), g.nextTemp()
	out.WriteString(fmt.Sprintf("({ %s %s; %s %s; if (dex_chan_recv_for(", g.cType(elem), val, g.cType(opt), res))
	g.genExpr(out, e.Source)
	out.WriteString(fmt.Sprintf(", &%s, ", val))
	g.genExpr(out, e.Timeout)
	out.WriteString(")) { ")
	switch {
	case ast.IsStructType(elem):
		out.WriteString(fmt.Sprintf("%s = %s(%s); } else { %s = NULL; }", res, optBoxName(ast.StructName(elem)), val, res))
	case ast.IsValueType(elem):
		out.WriteString(fmt.Sprintf("%s = (%s){ 1, %s }; } else { %s = (%s){ 0 }; }", res, g.cType(opt), val, res, g.cType(opt)))
	default:
		out.WriteString(fmt.Sprintf("%s = %s; } else { %s = NULL; }", res, val, res))
	}
	out.WriteString(fmt.Sprintf(" %s; })", res))
}
