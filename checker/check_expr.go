package checker

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

func (c *Checker) checkExpr(expr ast.Expr) (ast.Type, error) {
	call, isCall := expr.(*ast.CallExpr)
	if !isCall {
		return c.checkExprKind(expr)
	}
	t, err := c.checkExprKind(expr)
	if err == nil && len(call.ArgNames) > 0 {
		return 0, c.errAt(call.Pos, "%s() does not take named arguments; only a function or method declared in Dex does", callDisplayName(call))
	}
	if err == nil && t == ast.TypeNever {
		// A never call produces no value, so the only place it can stand is
		// a statement of its own, where it ends the block like a throw.
		if expr != c.stmtCall {
			return 0, c.errAt(call.Pos, "%s() never returns, so it has no value; call it as a statement", callDisplayName(call))
		}
		call.Never = true
	}
	return t, err
}

// neverValue refuses a never function named as a value: a function type
// cannot say never, so the call through it would claim to return.
func (c *Checker) neverValue(pos ast.Pos, name string) error {
	return c.errAt(pos, "'%s' never returns and cannot be used as a function value; call it directly", name)
}

func callDisplayName(e *ast.CallExpr) string {
	if e.Module != "" {
		return e.Module + "." + e.Name
	}
	return e.Name
}

func (c *Checker) checkExprKind(expr ast.Expr) (ast.Type, error) {
	switch e := expr.(type) {
	case *ast.IntLit:
		return ast.TypeInt, nil

	case *ast.FloatLit:
		return ast.TypeDouble, nil

	case *ast.BoolLit:
		return ast.TypeBool, nil

	case *ast.StringLit:
		return ast.TypeString, nil

	case *ast.NullLit:
		return ast.TypeNull, nil

	case *ast.MutexLit:
		return ast.TypeMutex, nil

	case *ast.CharLit:
		return ast.TypeChar, nil

	case *ast.Ident:
		typ, ok := c.resolve(e.Name)
		if !ok {
			// Check if it's a function reference
			if sig, found := c.funcs[e.Name]; found {
				if sig.ReturnType == ast.TypeNever {
					return 0, c.neverValue(e.Pos, e.Name)
				}
				return ast.FuncTypeOf(sig.Params, sig.ReturnType), nil
			}
			// `self` resolves only inside a method, where the receiver parameter
			// carries that name. Outside one it is not a misspelling of
			// anything, so say what it actually is.
			if e.Name == "self" {
				return 0, c.errAt(e.Pos, "'self' is only available inside a struct method; a module-level value is reached by its own name")
			}
			return 0, c.errAt(e.Pos, "undefined variable '%s'", e.Name)
		}
		return typ, nil

	case *ast.BinaryExpr:
		leftType, err := c.checkExpr(e.Left)
		if err != nil {
			return 0, err
		}
		// The right of `&&` runs only when the left was true, the right of `||`
		// only when it was false, so what that settles narrows it.
		var rightType ast.Type
		if e.Op == ast.BinAnd || e.Op == ast.BinOr {
			c.pushScope()
			c.narrowAll(c.nonNullWhen(e.Left, e.Op == ast.BinAnd))
			rightType, err = c.checkExpr(e.Right)
			c.popScope()
		} else {
			rightType, err = c.checkExpr(e.Right)
		}
		if err != nil {
			return 0, err
		}
		// Auto-unwrap primitive refs for arithmetic/comparison
		if ast.IsRefType(leftType) && ast.IsValueType(ast.RefInnerType(leftType)) {
			leftType = ast.RefInnerType(leftType)
		}
		if ast.IsRefType(rightType) && ast.IsValueType(ast.RefInnerType(rightType)) {
			rightType = ast.RefInnerType(rightType)
		}

		switch e.Op {
		case ast.BinAdd:
			if leftType == ast.TypeString && rightType == ast.TypeString {
				return ast.TypeString, nil
			}
			if isNumericType(leftType) && isNumericType(rightType) {
				return c.arithResultType(e, leftType, rightType)
			}
			// String coercion: string + T or T + string
			if (leftType == ast.TypeString && isStringifiable(rightType)) ||
				(rightType == ast.TypeString && isStringifiable(leftType)) {
				return ast.TypeString, nil
			}
			return 0, c.errAt(e.Pos, "'+' requires matching numeric or string operands")

		case ast.BinSub, ast.BinMul, ast.BinDiv:
			if !isNumericType(leftType) || !isNumericType(rightType) {
				return 0, c.errAt(e.Pos, "arithmetic operators require numeric operands")
			}
			return c.arithResultType(e, leftType, rightType)

		case ast.BinMod:
			if (leftType != ast.TypeChar && leftType != ast.TypeInt && leftType != ast.TypeLong) ||
				(rightType != ast.TypeChar && rightType != ast.TypeInt && rightType != ast.TypeLong) {
				return 0, c.errAt(e.Pos, "'%%' requires char, int, or long operands")
			}
			return c.arithResultType(e, leftType, rightType)

		case ast.BinEq, ast.BinNeq:
			// A null check on an optional that an earlier check has narrowed is
			// redundant, not wrong: it was written against the declared type,
			// and narrowing must never turn a program that compiled into one
			// that does not.
			if c.isNarrowedNullCheck(e) {
				return ast.TypeBool, nil
			}
			// Allow null comparisons with optional types
			if leftType == ast.TypeNull && ast.IsOptionalType(rightType) {
				e.LeftType = leftType
				e.RightType = rightType
				return ast.TypeBool, nil
			}
			if rightType == ast.TypeNull && ast.IsOptionalType(leftType) {
				e.LeftType = leftType
				e.RightType = rightType
				return ast.TypeBool, nil
			}
			if leftType == rightType {
				return ast.TypeBool, nil
			}
			if isNumericType(leftType) && isNumericType(rightType) {
				e.LeftType = leftType
				e.RightType = rightType
				e.HasMixedTypes = true
				return ast.TypeBool, nil
			}
			return 0, c.errAt(e.Pos, "equality operators require matching types, or both numeric")

		case ast.BinStrictEq, ast.BinStrictNeq:
			if leftType != rightType {
				return 0, c.errAt(e.Pos, "strict equality requires matching types")
			}
			return ast.TypeBool, nil

		case ast.BinLt, ast.BinGt, ast.BinLte, ast.BinGte:
			if !isNumericType(leftType) || !isNumericType(rightType) {
				return 0, c.errAt(e.Pos, "comparison operators require numeric operands")
			}
			if leftType != rightType {
				e.LeftType = leftType
				e.RightType = rightType
				e.HasMixedTypes = true
			}
			return ast.TypeBool, nil

		case ast.BinAnd, ast.BinOr:
			if leftType != ast.TypeBool || rightType != ast.TypeBool {
				return 0, c.errAt(e.Pos, "logical operators require bool operands")
			}
			return ast.TypeBool, nil
		}

		return 0, c.errAt(e.Pos, "unknown binary operator")

	case *ast.UnaryExpr:
		operandType, err := c.checkExpr(e.Operand)
		if err != nil {
			return 0, err
		}
		// Auto-unwrap primitive refs for unary operations
		if ast.IsRefType(operandType) && ast.IsValueType(ast.RefInnerType(operandType)) {
			operandType = ast.RefInnerType(operandType)
		}

		switch e.Op {
		case ast.UnaryNeg:
			if !isNumericType(operandType) {
				return 0, c.errAt(e.Pos, "unary '-' requires numeric operand")
			}
			return operandType, nil
		case ast.UnaryNot:
			if operandType != ast.TypeBool {
				return 0, c.errAt(e.Pos, "unary '!' requires bool operand")
			}
			return ast.TypeBool, nil
		}

		return 0, c.errAt(e.Pos, "unknown unary operator")

	case *ast.ObjectLitExpr:
		// An object literal is always a json.Value: it is the only object literal
		// the language has, so it needs no annotation even when nested.
		// Marked before checking: `{ items: [{ id: 1 }] }` checked its array as a
		// typed one first, found no array type of json.Value, and said void.
		for i, v := range e.Values {
			if err := c.markJsonValue(v); err != nil {
				return 0, err
			}
			vt, err := c.checkExpr(v)
			if err != nil {
				return 0, err
			}
			if !isJsonEncodable(vt) {
				return 0, c.errAt(e.Pos, "value for key '%s' is %s, which has no JSON representation", e.Keys[i], typeName(vt))
			}
		}
		return ast.TypeJsonValue, nil

	case *ast.ArrayLitExpr:
		if e.AsJsonValue {
			// Built as a JSON array, so the elements are free to differ in type.
			for _, elem := range e.Elems {
				if err := c.markJsonValue(elem); err != nil {
					return 0, err
				}
				et, err := c.checkExpr(elem)
				if err != nil {
					return 0, err
				}
				if !isJsonEncodable(et) {
					return 0, c.errAt(e.Pos, "array element is %s, which has no JSON representation", typeName(et))
				}
			}
			return ast.TypeJsonValue, nil
		}
		if len(e.Elems) == 0 {
			// A target type may already have been supplied, as for map literals.
			if e.Targeted || e.ElemType != 0 {
				if ast.IsStructType(e.ElemType) {
					return ast.StructArrayTypeOf(e.ElemType), nil
				}
				return ast.ArrayTypeOf(e.ElemType), nil
			}
			return 0, c.errAt(e.Pos, "cannot infer type of empty array literal")
		}
		firstType, err := c.checkExpr(e.Elems[0])
		if err != nil {
			return 0, err
		}
		for i := 1; i < len(e.Elems); i++ {
			t, err := c.checkExpr(e.Elems[i])
			if err != nil {
				return 0, err
			}
			if t != firstType && ast.IsFuncType(firstType) {
				return 0, c.errAt(e.Pos, "array elements must be the same type: expected %s, got %s at index %d; every function in one array takes and returns the same types", typeName(firstType), typeName(t), i)
			}
			if t != firstType {
				return 0, c.errAt(e.Pos, "array elements must be the same type: expected %s, got %s at index %d (annotate the target as json.Value for a mixed array)", typeName(firstType), typeName(t), i)
			}
		}
		e.ElemType = firstType
		return ast.ArrayTypeOf(firstType), nil

	case *ast.IndexExpr:
		arrType, err := c.checkExpr(e.Array)
		if err != nil {
			return 0, err
		}
		if arrType == ast.TypeJsonValue {
			// v[0] indexes an array, v["k"] a key. Both yield a json.Value, so a
			// path can be walked without stopping to say what shape it is.
			idxType, err := c.checkExpr(e.Index)
			if err != nil {
				return 0, err
			}
			if idxType != ast.TypeInt && idxType != ast.TypeString {
				return 0, c.errAt(e.Pos, "json.Value index must be int or string, got %s", typeName(idxType))
			}
			return ast.TypeJsonValue, nil
		}
		if ast.IsMapType(arrType) {
			idxType, err := c.checkExpr(e.Index)
			if err != nil {
				return 0, err
			}
			keyType := ast.MapKeyType(arrType)
			if idxType != keyType {
				return 0, c.errAt(e.Pos, "map key must be %s, got %s", typeName(keyType), typeName(idxType))
			}
			return ast.MapValueType(arrType), nil
		}
		if !ast.IsArrayType(arrType) {
			return 0, c.errAt(e.Pos, "index operator requires an array or map type, got %s", typeName(arrType))
		}
		idxType, err := c.checkExpr(e.Index)
		if err != nil {
			return 0, err
		}
		if idxType != ast.TypeInt {
			return 0, c.errAt(e.Pos, "array index must be int, got %s", typeName(idxType))
		}
		return ast.ElementType(arrType), nil

	case *ast.SliceExpr:
		arrType, err := c.checkExpr(e.Array)
		if err != nil {
			return 0, err
		}
		if !ast.IsArrayType(arrType) {
			return 0, c.errAt(e.Pos, "slice operator requires an array type, got %s", typeName(arrType))
		}
		if e.Start != nil {
			startType, err := c.checkExpr(e.Start)
			if err != nil {
				return 0, err
			}
			if startType != ast.TypeInt {
				return 0, c.errAt(e.Pos, "slice start must be int, got %s", typeName(startType))
			}
		}
		if e.End != nil {
			endType, err := c.checkExpr(e.End)
			if err != nil {
				return 0, err
			}
			if endType != ast.TypeInt {
				return 0, c.errAt(e.Pos, "slice end must be int, got %s", typeName(endType))
			}
		}
		return arrType, nil

	case *ast.StructLitExpr:
		t, ok := ast.LookupStructType(e.Name)
		if !ok {
			return 0, c.errAt(e.Pos, "unknown struct type '%s'", e.Name)
		}
		def := ast.GetStructDef(t)
		if len(e.FieldNames) > len(def.Fields) {
			return 0, c.errAt(e.Pos, "struct '%s' has %d fields, got %d", ast.DisplayStructName(e.Name), len(def.Fields), len(e.FieldNames))
		}
		for i, fn := range e.FieldNames {
			// Find the field in the definition
			found := false
			for _, f := range def.Fields {
				if f.Name == fn {
					// A literal with no type of its own takes the field's type,
					// the same way a `let` with an annotation supplies one.
					if err := c.applyTargetType(e.FieldValues[i], f.Type); err != nil {
						return 0, err
					}
					valType, err := c.checkExpr(e.FieldValues[i])
					if err != nil {
						return 0, err
					}
					if !canAssign(f.Type, valType, e.FieldValues[i]) {
						return 0, c.errAt(e.Pos, "field '%s' of struct '%s': expected %s, got %s", fn, ast.DisplayStructName(e.Name), typeName(f.Type), typeName(valType))
					}
					found = true
					break
				}
			}
			if !found {
				return 0, c.errAt(e.Pos, "struct '%s' has no field '%s'%s", ast.DisplayStructName(e.Name), fn, didYouMean(fn, fieldNames(def)))
			}
		}
		return t, nil

	case *ast.FieldAccessExpr:
		objType, err := c.checkExpr(e.Object)
		if err != nil {
			return 0, err
		}
		// Unwrap ref type for field access
		if ast.IsRefType(objType) {
			objType = ast.RefInnerType(objType)
		}
		if !ast.IsStructType(objType) {
			return 0, c.errAt(e.Pos, "field access requires a struct type, got %s", typeName(objType))
		}
		def := ast.GetStructDef(objType)
		for _, f := range def.Fields {
			if f.Name == e.Field {
				return f.Type, nil
			}
		}
		// Not a field — a method named without calling it is a method value: the
		// method bound to this receiver, usable anywhere a function value is.
		if methods, ok := c.structMethods[def.Name]; ok {
			if sig, found := methods[e.Field]; found {
				if sig.ReturnType == ast.TypeNever {
					return 0, c.neverValue(e.Pos, e.Field)
				}
				e.IsMethodValue = true
				e.StructType = objType
				return ast.FuncTypeOf(sig.Params, sig.ReturnType), nil
			}
		}
		if why, ok := def.Absent[e.Field]; ok {
			display := ast.DisplayStructName(def.Name)
			if id, isIdent := e.Object.(*ast.Ident); isIdent {
				display = id.Name
			}
			return 0, c.errAt(e.Pos, "%s.%s: %s", display, e.Field, why)
		}
		return 0, c.errAt(e.Pos, "struct '%s' has no field or method '%s'%s", ast.DisplayStructName(def.Name), e.Field, didYouMean(e.Field, c.memberNames(def)))

	case *ast.SpawnExpr:
		if e.Body != nil {
			// Check for captured variables with restricted annotations
			spawnUsed := make(map[string]bool)
			spawnDefined := make(map[string]bool)
			collectReferencedVars(e.Body, spawnUsed, spawnDefined)
			for name := range spawnUsed {
				if spawnDefined[name] {
					continue
				}
				annots := c.resolveAnnotations(name)
				if ast.HasAnnotation(annots, ast.AnnotOwned) {
					return 0, c.errAt(e.Pos, "cannot capture #[owned] variable '%s' in spawn block (would alias ownership)", name)
				}
				if ast.HasAnnotation(annots, ast.AnnotNoEscape) {
					return 0, c.errAt(e.Pos, "cannot capture #[noEscape] variable '%s' in spawn block (may escape scope)", name)
				}
				if ast.HasAnnotation(annots, ast.AnnotRegion) {
					return 0, c.errAt(e.Pos, "cannot capture #[region] variable '%s' in spawn block (region-bound, may escape scope)", name)
				}
			}

			c.pushScope()
			sendType := ast.TypeVoid
			for _, stmt := range e.Body {
				if err := c.checkStmt(stmt, ast.TypeVoid); err != nil {
					return 0, err
				}
				if ss, ok := stmt.(*ast.SendStmt); ok && ss.Target == nil {
					t, err := c.checkExpr(ss.Value)
					if err != nil {
						return 0, err
					}
					sendType = t
				}
			}
			c.popScope()
			e.ReturnType = sendType
			return ast.TaskTypeOf(sendType), nil
		}
		if e.Call != nil {
			call, ok := e.Call.(*ast.CallExpr)
			if !ok {
				return 0, c.errAt(e.Pos, "spawn expression must be a function call")
			}
			retType, err := c.checkExpr(call)
			if err != nil {
				return 0, err
			}
			e.ReturnType = retType
			return ast.TaskTypeOf(retType), nil
		}
		return 0, c.errAt(e.Pos, "spawn expression must have a body or function call")

	case *ast.ChannelExpr:
		return ast.ChanTypeOf(e.ElemType), nil

	case *ast.EnumAccessExpr:
		def := ast.GetEnumDef(e.EnumType)
		if def == nil {
			return 0, c.errAt(e.Pos, "unknown enum type '%s'", e.EnumName)
		}
		found := false
		for _, v := range def.Variants {
			if v == e.Variant {
				found = true
				break
			}
		}
		if !found {
			return 0, c.errAt(e.Pos, "enum '%s' has no variant '%s'", e.EnumName, e.Variant)
		}
		// A variant that carries fields cannot be named without them: the
		// value would have a tag and no payload to go with it.
		if fields, _ := def.VariantPayload(e.Variant); len(fields) > 0 {
			return 0, c.errAt(e.Pos, "enum variant '%s.%s' carries %d value(s); write %s.%s(...)",
				ast.DisplayStructName(e.EnumName), e.Variant, len(fields),
				ast.DisplayStructName(e.EnumName), e.Variant)
		}
		return e.EnumType, nil

	case *ast.EnumCtorExpr:
		def := ast.GetEnumDef(e.EnumType)
		if def == nil {
			return 0, c.errAt(e.Pos, "unknown enum type '%s'", e.EnumName)
		}
		fields, ok := def.VariantPayload(e.Variant)
		if !ok {
			return 0, c.errAt(e.Pos, "enum '%s' has no variant '%s'", ast.DisplayStructName(e.EnumName), e.Variant)
		}
		if len(fields) == 0 {
			return 0, c.errAt(e.Pos, "enum variant '%s.%s' carries nothing; write it without parentheses",
				ast.DisplayStructName(e.EnumName), e.Variant)
		}
		if len(e.Args) != len(fields) {
			return 0, c.errAt(e.Pos, "enum variant '%s.%s' takes %d value(s), got %d",
				ast.DisplayStructName(e.EnumName), e.Variant, len(fields), len(e.Args))
		}
		for i, arg := range e.Args {
			if err := c.typeEmptyLiteral(arg, fields[i]); err != nil {
				return 0, err
			}
			at, err := c.checkExpr(arg)
			if err != nil {
				return 0, err
			}
			if at != fields[i] && !canAssign(fields[i], at, arg) {
				return 0, c.errAt(e.Pos, "enum variant '%s.%s' value %d must be %s, got %s",
					ast.DisplayStructName(e.EnumName), e.Variant, i+1, typeName(fields[i]), typeName(at))
			}
		}
		return e.EnumType, nil

	case *ast.StringInterpExpr:
		// Each non-string part must be stringifiable
		for _, part := range e.Parts {
			if _, ok := part.(*ast.StringLit); ok {
				continue
			}
			partType, err := c.checkExpr(part)
			if err != nil {
				return 0, err
			}
			if partType != ast.TypeString && !isStringifiable(partType) {
				return 0, c.errAt(e.Pos, "interpolated expression must be stringifiable, got %s", typeName(partType))
			}
		}
		return ast.TypeString, nil

	case *ast.MatchExpr:
		tagType, err := c.checkExpr(e.Tag)
		if err != nil {
			return 0, err
		}
		if len(e.Arms) == 0 {
			return 0, c.errAt(e.Pos, "match expression must have at least one arm")
		}
		hasWildcard := false
		var resultType ast.Type
		for i, arm := range e.Arms {
			if arm.IsWildcard {
				hasWildcard = true
			} else {
				for _, pat := range arm.Patterns {
					patType, err := c.checkExpr(pat)
					if err != nil {
						return 0, err
					}
					if !canAssign(tagType, patType, pat) && patType != tagType {
						return 0, c.errAt(arm.Pos, "match pattern type %s does not match tag type %s", typeName(patType), typeName(tagType))
					}
				}
			}
			bodyType, err := c.checkExpr(arm.Body)
			if err != nil {
				return 0, err
			}
			if i == 0 {
				resultType = bodyType
			} else if bodyType != resultType {
				return 0, c.errAt(arm.Pos, "match arm body type %s does not match first arm type %s", typeName(bodyType), typeName(resultType))
			}
		}
		if !hasWildcard {
			return 0, c.errAt(e.Pos, "match expression must have a wildcard '_' arm for exhaustiveness")
		}
		e.Type = resultType
		return resultType, nil

	case *ast.LambdaExpr:
		// Check for captured variables with restricted annotations
		used := make(map[string]bool)
		defined := make(map[string]bool)
		for _, p := range e.Params {
			defined[p.Name] = true
		}
		collectReferencedVars(e.Body, used, defined)
		for name := range used {
			if defined[name] {
				continue
			}
			// This is a captured variable — check its annotations
			annots := c.resolveAnnotations(name)
			if ast.HasAnnotation(annots, ast.AnnotOwned) {
				return 0, c.errAt(e.Pos, "cannot capture #[owned] variable '%s' in closure (would alias ownership)", name)
			}
			if ast.HasAnnotation(annots, ast.AnnotNoEscape) {
				return 0, c.errAt(e.Pos, "cannot capture #[noEscape] variable '%s' in closure (may escape scope)", name)
			}
			if ast.HasAnnotation(annots, ast.AnnotRegion) {
				return 0, c.errAt(e.Pos, "cannot capture #[region] variable '%s' in closure (region-bound, may escape scope)", name)
			}
		}

		// Push scope and define params
		c.pushScope()
		var paramTypes []ast.Type
		for _, p := range e.Params {
			c.define(p.Name, p.Type)
			paramTypes = append(paramTypes, p.Type)
		}
		if e.InferReturn {
			err := c.inferLambdaReturn(e)
			c.popScope()
			if err != nil {
				return 0, err
			}
			return ast.FuncTypeOf(paramTypes, e.ReturnType), nil
		}
		// Check body
		for _, stmt := range e.Body {
			if err := c.checkStmt(stmt, e.ReturnType); err != nil {
				c.popScope()
				return 0, err
			}
		}
		c.popScope()
		return ast.FuncTypeOf(paramTypes, e.ReturnType), nil

	case *ast.MapLitExpr:
		if e.AsJsonValue {
			// `{}` where a json.Value is expected is the empty JSON object.
			return ast.TypeJsonValue, nil
		}
		// A target type may already have been supplied — by a let annotation, or
		// by the field this literal initialises.
		if ast.IsMapType(e.MapType) {
			return e.MapType, nil
		}
		return 0, c.errAt(e.Pos, "cannot infer type of empty map literal")

	case *ast.ReceiveExpr:
		srcType, err := c.checkExpr(e.Source)
		if err != nil {
			return 0, err
		}
		var elem ast.Type
		switch {
		case ast.IsChanType(srcType):
			elem = ast.ChanElemType(srcType)
		case ast.IsTaskType(srcType):
			elem = ast.TaskReturnType(srcType)
		default:
			return 0, c.errAt(e.Pos, "receive() requires a channel or task handle, got %s", typeName(srcType))
		}
		if e.Timeout == nil {
			return elem, nil
		}
		return c.checkTimedReceive(e, elem)

	case *ast.CallExpr:
		// Method call on an arbitrary receiver expression — parsed[0].asInt(),
		// sb.toString().len(), a fluent builder chain. The named-receiver path
		// below does the same work for a bare variable; the method checkers take
		// the receiver's name only to put it in their error messages, so the
		// same ones serve both and "<expression>" stands in for the name.
		if e.Recv != nil {
			recvType, err := c.checkExpr(e.Recv)
			if err != nil {
				return 0, err
			}
			if ast.IsRefType(recvType) {
				recvType = ast.RefInnerType(recvType)
			}
			// Codegen needs the result type on every one of these: the receiver
			// is an expression, so it is evaluated into a temp whose type has to
			// be declared, and released there if the expression minted it.
			const exprName = "<expression>"
			switch {
			case recvType == ast.TypeJsonValue:
				ret, err := c.checkJsonValueMethod(e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				e.ResolvedType = ret
				return ret, nil
			case recvType == ast.TypeString:
				ret, err := c.checkStringMethod(exprName, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				e.ResolvedType = ret
				return ret, nil
			case recvType == ast.TypeStringBuilder:
				ret, err := c.checkStringBuilderMethod(exprName, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				e.ResolvedType = ret
				return ret, nil
			case ast.IsArrayType(recvType):
				ret, err := c.checkArrayMethod(exprName, recvType, e.Name, e.Args)
				if err != nil {
					return 0, c.errAt(e.Pos, "%s", err)
				}
				e.ResolvedType = ret
				return ret, nil
			case ast.IsMapType(recvType):
				ret, err := c.checkMapMethod(exprName, recvType, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				e.ResolvedType = ret
				return ret, nil
			case ast.IsInterfaceType(recvType):
				// An interface read out of a container or returned by a call —
				// gs[0].greet(). The receiver names the only methods it can
				// have, so there is nothing to fall through to.
				ret, err := c.checkInterfaceMethodCall(e, recvType, exprName)
				if err != nil {
					return 0, err
				}
				e.ResolvedType = ret
				return ret, nil
			case ast.IsStructType(recvType) && !ast.IsArrayType(recvType):
				// A method on the struct a previous link returned — the fluent
				// case, q.table("x").limit(25).
				if ret, found, err := c.checkStructMethodCall(e, recvType, typeName(recvType)); found {
					if err != nil {
						return 0, err
					}
					e.ResolvedType = ret
					return ret, nil
				}
				return 0, c.errAt(e.Pos, "%s has no method '%s'%s", typeName(recvType), e.Name, didYouMean(e.Name, c.methodNames(ast.GetStructDef(recvType))))
			}
			return 0, c.errAt(e.Pos, "cannot call method '%s' on a %s expression; assign it to a variable first", e.Name, typeName(recvType))
		}

		// Qualified call: module.func()
		if e.Module != "" {
			// Check if module is actually a variable (array method call)
			varType, isVar := c.resolve(e.Module)
			if isVar && ast.IsArrayType(varType) {
				retType, err := c.checkArrayMethod(e.Module, varType, e.Name, e.Args)
				if err != nil {
					return 0, c.errAt(e.Pos, "%s", err)
				}
				return retType, nil
			}

			// Check if module is a map variable (map method call)
			if isVar && ast.IsMapType(varType) {
				retType, err := c.checkMapMethod(e.Module, varType, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				return retType, nil
			}

			// Check if module is a json.Value variable
			if isVar && varType == ast.TypeJsonValue {
				retType, err := c.checkJsonValueMethod(e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				e.ResolvedType = retType
				return retType, nil
			}

			// Check if module is a string variable (string method call)
			if isVar && varType == ast.TypeString {
				retType, err := c.checkStringMethod(e.Module, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				return retType, nil
			}

			// Check if module is a mutex variable (mutex method call)
			if isVar && varType == ast.TypeMutex {
				switch e.Name {
				case "lock":
					if len(e.Args) != 0 {
						return 0, c.errAt(e.Pos, "mutex.lock() takes no arguments, got %d", len(e.Args))
					}
					return ast.TypeVoid, nil
				case "unlock":
					if len(e.Args) != 0 {
						return 0, c.errAt(e.Pos, "mutex.unlock() takes no arguments, got %d", len(e.Args))
					}
					return ast.TypeVoid, nil
				default:
					return 0, c.errAt(e.Pos, "mutex has no method '%s'", e.Name)
				}
			}

			// Check if module is a StringBuilder variable (StringBuilder method call)
			if isVar && varType == ast.TypeStringBuilder {
				retType, err := c.checkStringBuilderMethod(e.Module, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				return retType, nil
			}

			// Resolve dotted field access: self.database -> look up field type.
			// Each segment after the first names a field of the type before it, so
			// a chain of any depth resolves the same way.
			// A path whose head is a value but which names a field that does not
			// exist is reported as that, where it would otherwise fall through to
			// "module 'self.vlas' is not imported".
			var missingField error
			if !isVar && strings.Contains(e.Module, ".") {
				parts := strings.Split(e.Module, ".")
				current, baseOk := c.resolve(parts[0])
				for _, fieldName := range parts[1:] {
					if !baseOk {
						break
					}
					if ast.IsRefType(current) {
						current = ast.RefInnerType(current)
					}
					if !ast.IsStructType(current) {
						baseOk = false
						break
					}
					structDef := ast.GetStructDef(current)
					if structDef == nil {
						baseOk = false
						break
					}
					found := false
					for _, field := range structDef.Fields {
						if field.Name == fieldName {
							current = field.Type
							found = true
							break
						}
					}
					if !found {
						missingField = c.errAt(e.Pos, "struct '%s' has no field '%s'%s", ast.DisplayStructName(structDef.Name), fieldName, didYouMean(fieldName, fieldNames(structDef)))
						baseOk = false
						break
					}
				}
				if baseOk {
					varType = current
					isVar = true
				}
			}

			// Unwrap ref type for method calls
			if isVar && ast.IsRefType(varType) {
				varType = ast.RefInnerType(varType)
			}
			// Array method call on dotted field (e.g. post.views.len())
			if isVar && ast.IsArrayType(varType) {
				retType, err := c.checkArrayMethod(e.Module, varType, e.Name, e.Args)
				if err != nil {
					return 0, err
				}
				return retType, nil
			}
			// Map method call on dotted field (e.g. req.params.get("id"))
			if isVar && ast.IsMapType(varType) {
				retType, err := c.checkMapMethod(e.Module, varType, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				return retType, nil
			}
			// json.Value method call on dotted field (e.g. msg.payload.asInt())
			if isVar && varType == ast.TypeJsonValue {
				retType, err := c.checkJsonValueMethod(e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				e.ResolvedType = retType
				return retType, nil
			}
			// String method call on dotted field (e.g. req.path.len())
			if isVar && varType == ast.TypeString {
				retType, err := c.checkStringMethod(e.Module, e.Name, e.Args, e.Pos)
				if err != nil {
					return 0, err
				}
				return retType, nil
			}
			// Mutex method call on dotted field (e.g. self.mu.lock())
			if isVar && varType == ast.TypeMutex {
				switch e.Name {
				case "lock":
					if len(e.Args) != 0 {
						return 0, c.errAt(e.Pos, "mutex.lock() takes no arguments, got %d", len(e.Args))
					}
					return ast.TypeVoid, nil
				case "unlock":
					if len(e.Args) != 0 {
						return 0, c.errAt(e.Pos, "mutex.unlock() takes no arguments, got %d", len(e.Args))
					}
					return ast.TypeVoid, nil
				default:
					return 0, c.errAt(e.Pos, "mutex has no method '%s'", e.Name)
				}
			}
			// Struct method call: instance.method()
			if isVar && ast.IsStructType(varType) {
				if ret, found, err := c.checkStructMethodCall(e, varType, e.Module); found {
					return ret, err
				}
				// A variable is never a module, so the module paths below can only
				// misreport it as an unimported one.
				if !c.userModules[e.Module] {
					if _, isModule := c.imports[e.Module]; !isModule {
						def := ast.GetStructDef(varType)
						return 0, c.errAt(e.Pos, "%s has no method '%s'%s", typeName(varType), e.Name, didYouMean(e.Name, c.methodNames(def)))
					}
				}
			}

			// Interface method call: dispatched through the value's vtable.
			// Without this a method call on an interface-typed parameter fell
			// through to the module-qualified path and was reported as an
			// unimported module named after the variable.
			if isVar && ast.IsInterfaceType(varType) {
				return c.checkInterfaceMethodCall(e, varType, e.Module)
			}

			// Constructor call from user module: module.StructName(args). The
			// type is registered under the module that declares it, so that
			// spelling is tried first; a stdlib module's are registered bare.
			if c.userModules[e.Module] {
				ctorName := ast.QualifiedStructName(e.Module, e.Name)
				if _, known := c.structConstructors[ctorName]; !known {
					ctorName = e.Name
				}
				if ctorParams, ok := c.structConstructors[ctorName]; ok {
					e.IsConstructor = true
					e.Name = ctorName
					structType, stOk := ast.LookupStructType(ctorName)
					if !stOk {
						return 0, c.errAt(e.Pos, "unknown struct type '%s'", ast.DisplayStructName(ctorName))
					}
					e.StructType = structType
					if len(e.Args) != len(ctorParams) {
						return 0, c.errAt(e.Pos, "%s() constructor takes exactly %d argument(s), got %d", e.Name, len(ctorParams), len(e.Args))
					}
					for i, arg := range e.Args {
						if err := c.typeEmptyLiteral(arg, ctorParams[i]); err != nil {
							return 0, err
						}
						argType, err := c.checkExpr(arg)
						if err != nil {
							return 0, err
						}
						if !canAssign(ctorParams[i], argType, arg) {
							return 0, c.errAt(e.Pos, "%s() constructor argument %d must be %s, got %s", e.Name, i+1, typeName(ctorParams[i]), typeName(argType))
						}
					}
					return structType, nil
				}
			}

			// User module call: module.func() → look up prefixed name
			if c.userModules[e.Module] {
				prefixedName := e.Module + "_" + e.Name
				sig, ok := c.funcs[prefixedName]
				if !ok && c.isGenericFunc(prefixedName) {
					if c.genericFuncs[prefixedName].IsPrivate {
						return 0, c.errAt(e.Pos, "function '%s' in module '%s' is private", e.Name, e.ModuleShown())
					}
					// From here it is the module's template called by its flat
					// name, which the bare-call path instantiates.
					e.Module, e.Name = "", prefixedName
					return c.checkGenericCall(e)
				}
				if !ok {
					forwarded, err := c.forwardCall(e)
					if forwarded {
						return c.checkExpr(e)
					}
					if err != nil {
						return 0, c.errAt(e.Pos, "%s", err)
					}
					return 0, c.errAt(e.Pos, "undefined function '%s' in module '%s'", e.Name, e.ModuleShown())
				}
				if sig.IsPrivate {
					return 0, c.errAt(e.Pos, "function '%s' in module '%s' is private", e.Name, e.ModuleShown())
				}
				if err := c.bindArgs(e, sig); err != nil {
					return 0, err
				}
				if len(e.Args) != len(sig.Params) {
					return 0, c.errAt(e.Pos, "%s.%s() takes exactly %d argument(s), got %d", e.Module, e.Name, len(sig.Params), len(e.Args))
				}
				for i, arg := range e.Args {
					if err := c.typeEmptyLiteral(arg, sig.Params[i]); err != nil {
						return 0, err
					}
					argType, err := c.checkExpr(arg)
					if err != nil {
						return 0, err
					}
					if argType != sig.Params[i] && !canAssign(sig.Params[i], argType, e.Args[i]) {
						return 0, c.errAt(e.Pos, "%s.%s() argument %d must be %s, got %s", e.Module, e.Name, i+1, typeName(sig.Params[i]), typeName(argType))
					}
				}
				return sig.ReturnType, nil
			}

			mod, ok := c.imports[e.Module]
			if !ok {
				if missingField != nil {
					return 0, missingField
				}
				return 0, c.errAt(e.Pos, "module '%s' is not imported", e.ModuleShown())
			}

			if t, handled, err := c.checkStdlibCall(e, mod); handled {
				return t, err
			}

			funcDef, ok := mod.Funcs[e.Name]
			if !ok {
				return 0, c.errAt(e.Pos, "undefined function '%s' in module '%s'", e.Name, e.ModuleShown())
			}
			if len(e.Args) != len(funcDef.Params) {
				return 0, c.errAt(e.Pos, "%s.%s() takes exactly %d argument(s), got %d", e.Module, e.Name, len(funcDef.Params), len(e.Args))
			}
			for i, arg := range e.Args {
				if ast.IsRefType(funcDef.Params[i]) {
					if err := c.checkOutArg(e, i, funcDef.Params[i]); err != nil {
						return 0, err
					}
					continue
				}
				if err := c.typeEmptyLiteral(arg, funcDef.Params[i]); err != nil {
					return 0, err
				}
				argType, err := c.checkExpr(arg)
				if err != nil {
					return 0, err
				}
				if argType != funcDef.Params[i] && !canAssign(funcDef.Params[i], argType, e.Args[i]) {
					return 0, c.errAt(e.Pos, "%s.%s() argument %d must be %s, got %s", e.Module, e.Name, i+1, typeName(funcDef.Params[i]), typeName(argType))
				}
			}
			return funcDef.ReturnType, nil
		}

		// Built-in: assert(condition: bool)
		if e.Name == "assert" {
			if len(e.Args) != 1 {
				return 0, c.errAt(e.Pos, "assert() takes exactly 1 argument, got %d", len(e.Args))
			}
			argType, err := c.checkExpr(e.Args[0])
			if err != nil {
				return 0, err
			}
			if argType != ast.TypeBool {
				return 0, c.errAt(e.Pos, "assert() argument must be bool, got %s", typeName(argType))
			}
			return ast.TypeVoid, nil
		}

		// Built-in: close(channel)
		if e.Name == "close" {
			if len(e.Args) != 1 {
				return 0, c.errAt(e.Pos, "close() takes exactly 1 argument, got %d", len(e.Args))
			}
			argType, err := c.checkExpr(e.Args[0])
			if err != nil {
				return 0, err
			}
			if !ast.IsChanType(argType) {
				return 0, c.errAt(e.Pos, "close() argument must be a channel, got %s", typeName(argType))
			}
			return ast.TypeVoid, nil
		}

		// Check if calling through a function-typed variable (indirect call)
		if varType, ok := c.resolve(e.Name); ok && ast.IsFuncType(varType) {
			fnParams := ast.FuncTypeParams(varType)
			fnReturn := ast.FuncTypeReturn(varType)
			if len(e.Args) != len(fnParams) {
				return 0, c.errAt(e.Pos, "function variable '%s' expects %d arguments, got %d", e.Name, len(fnParams), len(e.Args))
			}
			for i, arg := range e.Args {
				if err := c.typeEmptyLiteral(arg, fnParams[i]); err != nil {
					return 0, err
				}
				argType, err := c.checkExpr(arg)
				if err != nil {
					return 0, err
				}
				if argType != fnParams[i] {
					return 0, c.errAt(e.Pos, "argument %d of '%s': expected %s, got %s%s", i+1, e.Name, typeName(fnParams[i]), typeName(argType), explainMismatch(fnParams[i], argType))
				}
			}
			return fnReturn, nil
		}

		// Built-in StringBuilder constructor
		if e.Name == "StringBuilder" && e.Module == "" {
			if len(e.Args) != 0 {
				return 0, c.errAt(e.Pos, "StringBuilder() takes no arguments")
			}
			return ast.TypeStringBuilder, nil
		}

		// Unqualified constructor call: StructName(args)
		if ctorParams, hasCtor := c.structConstructors[e.Name]; hasCtor {
			e.IsConstructor = true
			structType, stOk := ast.LookupStructType(e.Name)
			if !stOk {
				return 0, c.errAt(e.Pos, "unknown struct type '%s'", e.Name)
			}
			e.StructType = structType
			if len(e.Args) != len(ctorParams) {
				return 0, c.errAt(e.Pos, "%s() constructor takes exactly %d argument(s), got %d", e.Name, len(ctorParams), len(e.Args))
			}
			for i, arg := range e.Args {
				if err := c.typeEmptyLiteral(arg, ctorParams[i]); err != nil {
					return 0, err
				}
				argType, err := c.checkExpr(arg)
				if err != nil {
					return 0, err
				}
				if !canAssign(ctorParams[i], argType, arg) {
					return 0, c.errAt(e.Pos, "%s() constructor argument %d must be %s, got %s", e.Name, i+1, typeName(ctorParams[i]), typeName(argType))
				}
			}
			return structType, nil
		}

		// A call to a generic function: the type arguments are inferred from
		// the arguments here and the call is rewritten to name the
		// instantiation, so everything below sees an ordinary function.
		//
		// Tested before c.funcs: a template registers no signature, and a
		// previous instantiation registered one under its mangled name rather
		// than under the template's.
		if c.isGenericFunc(e.Name) {
			return c.checkGenericCall(e)
		}

		// Unqualified call: user-defined function
		sig, ok := c.funcs[e.Name]
		if !ok {
			if conv, ok := typeConversions[e.Name]; ok {
				return 0, c.errAt(e.Pos, "undefined function '%s': a conversion to %s is %s", e.Name, e.Name, conv)
			}
			return 0, c.errAt(e.Pos, "undefined function '%s'", e.Name)
		}
		if err := c.bindArgs(e, sig); err != nil {
			return 0, err
		}
		if len(e.Args) != len(sig.Params) {
			return 0, c.errAt(e.Pos, "function '%s' expects %d arguments, got %d", e.Name, len(sig.Params), len(e.Args))
		}
		for i, arg := range e.Args {
			if err := c.typeEmptyLiteral(arg, sig.Params[i]); err != nil {
				return 0, err
			}
			argType, err := c.checkExpr(arg)
			if err != nil {
				return 0, err
			}
			if argType != sig.Params[i] && !canAssign(sig.Params[i], argType, arg) {
				return 0, c.errAt(e.Pos, "argument %d of '%s': expected %s, got %s%s", i+1, e.Name, typeName(sig.Params[i]), typeName(argType), explainMismatch(sig.Params[i], argType))
			}
		}
		return sig.ReturnType, nil

	default:
		return 0, fmt.Errorf("unknown expression type")
	}
}

// checkTimedReceive types receive(ch, timeoutMs): it gives the element as an
// optional, null when nothing arrived in time, so the element must be one an
// optional can hold.
func (c *Checker) checkTimedReceive(e *ast.ReceiveExpr, elem ast.Type) (ast.Type, error) {
	t, err := c.checkExpr(e.Timeout)
	if err != nil {
		return 0, err
	}
	if t != ast.TypeInt {
		return 0, c.errAt(e.Pos, "receive()'s timeout is a number of milliseconds, an int, got %s", typeName(t))
	}
	if !timedReceiveElemSupported(elem) {
		what := typeName(elem)
		if elem == ast.TypeVoid {
			what = "nothing (the task returns nothing)"
		}
		return 0, c.errAt(e.Pos, "receive() with a timeout gives T?, null when nothing arrives in time, and cannot give one for %s", what)
	}
	return ast.OptionalTypeOf(elem), nil
}

func timedReceiveElemSupported(t ast.Type) bool {
	switch t {
	case ast.TypeInt, ast.TypeBool, ast.TypeLong, ast.TypeDouble, ast.TypeChar:
		return true
	}
	if ast.IsOptionalType(t) || ast.IsEnumType(t) || ast.IsInterfaceType(t) {
		return false
	}
	return ast.IsStructType(t) || ast.IsHeapType(t)
}

// inferLambdaReturn checks `fn(...) => expr` in the scope holding its
// parameters: the expression's type is the lambda's return type. A void
// expression makes a void lambda, so its body becomes a statement. Once done the
// lambda is an ordinary one, and checking it again checks it as such.
func (c *Checker) inferLambdaReturn(e *ast.LambdaExpr) error {
	ret := e.Body[0].(*ast.ReturnStmt)
	if ident, ok := ret.Value.(*ast.Ident); ok {
		annots := c.resolveAnnotations(ident.Name)
		if ast.HasAnnotation(annots, ast.AnnotNoEscape) || ast.HasAnnotation(annots, ast.AnnotRegion) {
			return c.errAt(ret.Pos, "cannot return #[noEscape] or #[region] variable '%s'", ident.Name)
		}
	}
	outer := c.stmtCall
	c.stmtCall = ret.Value
	t, err := c.checkExpr(ret.Value)
	c.stmtCall = outer
	if err != nil {
		return err
	}
	switch t {
	case ast.TypeNull:
		return c.errAt(ret.Pos, "cannot infer a lambda's return type from null: give it a block body with a return type, as fn(): T? { return null }")
	case ast.TypeVoid, ast.TypeNever:
		e.Body = []ast.Stmt{&ast.ExprStmt{Pos: ret.Pos, Expr: ret.Value}}
		e.ReturnType = ast.TypeVoid
	default:
		e.ReturnType = t
	}
	e.InferReturn = false
	return nil
}

// typeConversions names the conversion a call spelled like a type would have
// meant. int(x) parses as a call, because a function may be named int, so a
// program reaching for a cast is told where the conversion is.
var typeConversions = map[string]string{
	"int": "num.toInt(x)", "long": "num.toLong(x)", "double": "num.toDouble(x)",
	"char": "num.toChar(x)", "string": "x as string",
}
