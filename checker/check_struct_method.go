package checker

import (
	"github.com/ensamuel7/dex/ast"
)

// checkStructMethodCall resolves instance.method() against a struct's declared
// methods. The second result reports whether the struct has such a method at
// all, so a caller can fall through to its other options.
//
// Shared by the named-receiver path and the expression-receiver path, which
// differ only in what they can put in an error message: one has a variable name,
// the other an arbitrary expression.
func (c *Checker) checkStructMethodCall(e *ast.CallExpr, structType ast.Type, display string) (ast.Type, bool, error) {
	def := ast.GetStructDef(structType)
	if def == nil {
		return 0, false, nil
	}
	sig, ok := c.structMethods[def.Name][e.Name]
	if !ok {
		if decl := genericMethodOf(def, e.Name); decl != nil {
			t, err := c.checkGenericMethodCall(e, structType, def, decl, display)
			return t, true, err
		}
		return c.checkFieldCall(e, def, display)
	}
	e.IsMethodCall = true
	e.StructType = structType
	if err := c.bindArgs(e, sig); err != nil {
		return 0, true, err
	}
	if len(e.Args) != len(sig.Params) {
		return 0, true, c.errAt(e.Pos, "%s.%s() takes exactly %d argument(s), got %d", display, e.Name, len(sig.Params), len(e.Args))
	}
	for i, arg := range e.Args {
		if err := c.typeEmptyLiteral(arg, sig.Params[i]); err != nil {
			return 0, true, err
		}
		argType, err := c.checkExpr(arg)
		if err != nil {
			return 0, true, err
		}
		if argType != sig.Params[i] && !canAssign(sig.Params[i], argType, e.Args[i]) {
			return 0, true, c.errAt(e.Pos, "%s.%s() argument %d must be %s, got %s", display, e.Name, i+1, typeName(sig.Params[i]), typeName(argType))
		}
	}
	return sig.ReturnType, true, nil
}

// checkFieldCall calls a field holding a function value, r.handler(req). A
// method of the same name wins, as it does for a method value, so adding a
// field never changes what an existing call means.
func (c *Checker) checkFieldCall(e *ast.CallExpr, def *ast.StructDef, display string) (ast.Type, bool, error) {
	var fnType ast.Type
	found := false
	for _, f := range def.Fields {
		if f.Name == e.Name && ast.IsFuncType(f.Type) {
			fnType, found = f.Type, true
			break
		}
	}
	if !found {
		if why, ok := def.Absent[e.Name]; ok {
			return 0, true, c.errAt(e.Pos, "%s.%s: %s", display, e.Name, why)
		}
		return 0, false, nil
	}

	e.FieldCall = true
	e.StructType, _ = ast.LookupStructType(def.Name)
	params := ast.FuncTypeParams(fnType)
	if len(e.Args) != len(params) {
		return 0, true, c.errAt(e.Pos, "%s.%s() takes exactly %d argument(s), got %d", display, e.Name, len(params), len(e.Args))
	}

	for i, arg := range e.Args {
		if err := c.typeEmptyLiteral(arg, params[i]); err != nil {
			return 0, true, err
		}
		argType, err := c.checkExpr(arg)
		if err != nil {
			return 0, true, err
		}
		if argType != params[i] && !canAssign(params[i], argType, arg) {
			return 0, true, c.errAt(e.Pos, "%s.%s() argument %d must be %s, got %s", display, e.Name, i+1, typeName(params[i]), typeName(argType))
		}
	}
	return ast.FuncTypeReturn(fnType), true, nil
}
