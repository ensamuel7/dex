package checker

import (
	"fmt"

	"github.com/ensamuel7/dex/ast"
)

// checkForwards validates each `forward f()` and records the function a
// module's unknown calls go to. It runs once every signature is registered.
func (c *Checker) checkForwards(forwards []ast.ForwardDecl) {
	for _, fd := range forwards {
		flat := ast.QualifiedStructName(fd.Module, fd.Name)
		if c.isGenericFunc(flat) {
			c.addError(c.errAt(fd.Pos, "cannot forward to %s(): it is generic", fd.Name))
			continue
		}
		sig, ok := c.funcs[flat]
		if !ok {
			c.addError(c.errAt(fd.Pos, "forward names '%s', which is not a function of this module", fd.Name))
			continue
		}
		if len(sig.Params) != 0 {
			c.addError(c.errAt(fd.Pos, "cannot forward to %s(): it takes %d parameter(s), and a forwarded call passes none", fd.Name, len(sig.Params)))
			continue
		}
		if forwardTarget(sig.ReturnType) == nil {
			c.addError(c.errAt(fd.Pos, "cannot forward to %s(): it returns %s, which has no methods", fd.Name, typeName(sig.ReturnType)))
			continue
		}
		c.forwards[fd.Module] = flat
	}
}

// forwardTarget is the struct a forwarded call's method is looked up on.
func forwardTarget(t ast.Type) *ast.StructDef {
	if ast.IsRefType(t) {
		t = ast.RefInnerType(t)
	}
	if !ast.IsStructType(t) || ast.IsArrayType(t) {
		return nil
	}
	return ast.GetStructDef(t)
}

// forwardCall rewrites M.name(args) as M.f().name(args) when M declares
// `forward f()` and nothing of its own called name. The call is rewritten in
// place, so codegen, lint and every later pass see an ordinary chained call.
// It reports whether it rewrote, and when it did not, an error naming f() if
// f's result is why nothing was found.
func (c *Checker) forwardCall(e *ast.CallExpr) (bool, error) {
	flat, ok := c.forwards[e.Module]
	if !ok || c.moduleOwnsName(e.Module, e.Name) {
		return false, nil
	}
	sig := c.funcs[flat]
	def := forwardTarget(sig.ReturnType)
	if _, ok := c.structMethods[def.Name][e.Name]; !ok && genericMethodOf(def, e.Name) == nil {
		target := flat[len(e.Module)+1:]
		return false, fmt.Errorf("module '%s' has no function '%s', and %s() returns %s, which has no method '%s'",
			e.ModuleShown(), e.Name, target, typeName(sig.ReturnType), e.Name)
	}
	e.Recv = &ast.CallExpr{Pos: e.Pos, Module: e.Module, Name: flat[len(e.Module)+1:]}
	e.Module = ""
	return true, nil
}

// moduleOwnsName reports whether a user module declares a top-level function,
// variable or type called name, any of which wins over forwarding.
func (c *Checker) moduleOwnsName(module, name string) bool {
	flat := module + "_" + name
	if _, ok := c.funcs[flat]; ok {
		return true
	}
	if c.isGenericFunc(flat) {
		return true
	}
	if _, ok := c.resolve(flat); ok {
		return true
	}
	if _, ok := ast.LookupStructType(flat); ok {
		return true
	}
	if _, ok := ast.LookupEnumType(flat); ok {
		return true
	}
	_, ok := ast.LookupInterfaceType(flat)
	return ok
}
