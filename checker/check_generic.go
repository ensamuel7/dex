package checker

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// Generic functions are monomorphised here rather than in the parser, because
// instantiating one needs the argument types and the parser has none: at
// `max(1, 2)` only the checker knows that `1` is an int.
//
// The parser owns the template — it captured the tokens and can re-parse them
// with the type parameters bound — so the two meet at the Instantiator
// interface. The checker infers the type arguments, asks for the instantiation,
// registers its signature, appends it to the program, and rewrites the call to
// name it. The second pass over program.Functions is index-based so an appended
// function is reached and checked like any other.

// Instantiator re-parses a generic template with its type parameters bound. The
// parser implements it; nothing else needs to.
type Instantiator interface {
	// The functions returned beside the structs are those structs' methods,
	// flattened: a struct first built by this instantiation has no other way
	// to have them made.
	InstantiateFunc(name string, args []ast.Type) (*ast.Function, []ast.StructDef, []ast.Function, error)
	// InstantiateMethod builds a struct's generic method for the type
	// arguments given: the method as declared, then the functions to check
	// (the method flattened, and the methods of structs it instantiated).
	InstantiateMethod(owner *ast.StructDef, decl *ast.GenericDecl, args []ast.Type) (*ast.Function, []ast.Function, []ast.StructDef, error)
}

// SetGenerics gives the checker the generic function templates and the
// instantiator that can realise them. Called by the driver between parse and
// check; a program with no generics never calls it and pays nothing.
func (c *Checker) SetGenerics(decls []ast.GenericDecl, inst Instantiator) {
	c.instantiator = inst
	c.instantiated = make(map[string]bool)
	if len(decls) == 0 {
		return
	}
	c.genericFuncs = make(map[string]*ast.GenericDecl, len(decls))
	for i := range decls {
		c.genericFuncs[decls[i].Name] = &decls[i]
	}
}

func genericMethodOf(def *ast.StructDef, name string) *ast.GenericDecl {
	for i := range def.GenericMethods {
		if def.GenericMethods[i].Name == name && len(def.GenericMethods[i].TypeParams) > 0 {
			return &def.GenericMethods[i]
		}
	}
	return nil
}

// checkGenericMethodCall resolves recv.m(args) against a generic method: the
// type arguments are inferred from the call as a generic function's are, the
// instantiation is built once per struct and type arguments, and the call is
// renamed to it.
func (c *Checker) checkGenericMethodCall(e *ast.CallExpr, structType ast.Type, def *ast.StructDef, decl *ast.GenericDecl, display string) (ast.Type, error) {
	template := funcSig{}
	for _, p := range decl.Params {
		template.Params = append(template.Params, p.Type)
		template.ParamNames = append(template.ParamNames, p.Name)
		template.DefaultValues = append(template.DefaultValues, p.DefaultValue)
	}
	if err := c.bindArgs(e, template); err != nil {
		return 0, err
	}
	if len(e.Args) != len(decl.Params) {
		return 0, c.errAt(e.Pos, "%s.%s() takes exactly %d argument(s), got %d", display, decl.Name, len(decl.Params), len(e.Args))
	}

	argTypes := make([]ast.Type, len(e.Args))
	for i, arg := range e.Args {
		if !mentionsTypeParam(decl.Params[i].Type) {
			if err := c.typeEmptyLiteral(arg, decl.Params[i].Type); err != nil {
				return 0, err
			}
		} else if err := c.refuseUntypedEmptyArray(display+"."+decl.Name, arg, decl.Params[i].Type, i); err != nil {
			return 0, err
		}
		t, err := c.checkExpr(arg)
		if err != nil {
			return 0, err
		}
		argTypes[i] = t
	}

	binding := make(map[string]ast.Type, len(decl.TypeParams))
	for i, p := range decl.Params {
		if err := c.unifyTypeParam(e, decl, p.Type, argTypes[i], i, binding); err != nil {
			return 0, err
		}
	}
	args := make([]ast.Type, len(decl.TypeParams))
	for i, tp := range decl.TypeParams {
		bound, ok := binding[tp]
		if !ok {
			return 0, c.errAt(e.Pos,
				"cannot infer type parameter %s of %s.%s() from the arguments; it appears in no parameter's type",
				tp, display, decl.Name)
		}
		args[i] = bound
	}

	flat := genericFlatName(decl.Name, args)
	if _, done := c.structMethods[def.Name][flat]; !done {
		if c.instantiator == nil {
			return 0, c.errAt(e.Pos, "internal error: no instantiator for generic method '%s'", decl.Name)
		}
		method, fns, newStructs, err := c.instantiator.InstantiateMethod(def, decl, args)
		if err != nil {
			return 0, c.errAt(e.Pos, "instantiating %s.%s<%s>: %v", display, decl.Name, typeArgList(args), err)
		}
		sig := funcSig{ReturnType: method.ReturnType, IsPrivate: method.IsPrivate}
		for _, p := range method.Params {
			sig.Params = append(sig.Params, p.Type)
			sig.ParamNames = append(sig.ParamNames, p.Name)
			sig.DefaultValues = append(sig.DefaultValues, p.DefaultValue)
		}
		for _, sd := range newStructs {
			c.registerStructDef(sd)
		}
		c.pendingStructs = append(c.pendingStructs, newStructs...)
		if c.structMethods[def.Name] == nil {
			c.structMethods[def.Name] = map[string]funcSig{}
		}
		c.structMethods[def.Name][flat] = sig
		for _, fn := range fns {
			c.registerFuncSig(fn)
			c.pending = append(c.pending, fn)
		}
	}

	sig := c.structMethods[def.Name][flat]
	e.Name = flat
	e.IsMethodCall = true
	e.StructType = structType
	for i, arg := range e.Args {
		if argTypes[i] != sig.Params[i] && !canAssign(sig.Params[i], argTypes[i], arg) {
			return 0, c.errAt(e.Pos, "%s.%s() argument %d must be %s, got %s", display, decl.Name, i+1, typeName(sig.Params[i]), typeName(argTypes[i]))
		}
	}
	return sig.ReturnType, nil
}

// isGenericFunc reports whether a bare name refers to a generic template.
func (c *Checker) isGenericFunc(name string) bool {
	if c.genericFuncs == nil {
		return false
	}
	_, ok := c.genericFuncs[name]
	return ok
}

// checkGenericCall resolves a call to a generic function: infer the type
// arguments from the call, instantiate, and rewrite the call to name the
// instantiation. The return value is the instantiation's return type.
func (c *Checker) checkGenericCall(e *ast.CallExpr) (ast.Type, error) {
	decl := c.genericFuncs[e.Name]
	// Trailing parameters left out take their defaults before inference, so
	// a default is checked, and can bind a type parameter, like an argument.
	for len(e.Args) < len(decl.Params) && decl.Params[len(e.Args)].DefaultValue != nil {
		e.Args = append(e.Args, decl.Params[len(e.Args)].DefaultValue)
	}
	if len(e.Args) != len(decl.Params) {
		return 0, c.errAt(e.Pos, "%s() takes exactly %d argument(s), got %d",
			displayGeneric(decl), len(decl.Params), len(e.Args))
	}

	argTypes := make([]ast.Type, len(e.Args))
	for i, arg := range e.Args {
		// A parameter of a concrete type gives an empty literal its type, as
		// it does for any call: `bindings: json.Value = {}`.
		if !mentionsTypeParam(decl.Params[i].Type) {
			if err := c.typeEmptyLiteral(arg, decl.Params[i].Type); err != nil {
				return 0, err
			}
		} else if err := c.refuseUntypedEmptyArray(displayGeneric(decl), arg, decl.Params[i].Type, i); err != nil {
			return 0, err
		}
		t, err := c.checkExpr(arg)
		if err != nil {
			return 0, err
		}
		argTypes[i] = t
	}

	binding := make(map[string]ast.Type, len(decl.TypeParams))
	for i, p := range decl.Params {
		if err := c.unifyTypeParam(e, decl, p.Type, argTypes[i], i, binding); err != nil {
			return 0, err
		}
	}

	args := make([]ast.Type, len(decl.TypeParams))
	for i, tp := range decl.TypeParams {
		bound, ok := binding[tp]
		if !ok {
			// Nothing in the parameter list mentions it, so no argument can
			// pin it down. Saying which one is the difference between a fixable
			// message and a puzzle.
			return 0, c.errAt(e.Pos,
				"cannot infer type parameter %s of %s() from the arguments; it appears in no parameter's type",
				tp, displayGeneric(decl))
		}
		args[i] = bound
	}

	flat, err := c.instantiateFunc(e.Pos, decl, args)
	if err != nil {
		return 0, err
	}

	// From here the call is an ordinary call to a concrete function.
	e.Name = flat
	sig, ok := c.funcs[flat]
	if !ok {
		return 0, c.errAt(e.Pos, "internal error: instantiating %s did not register %s", decl.Name, flat)
	}
	for i, arg := range e.Args {
		if argTypes[i] != sig.Params[i] && !canAssign(sig.Params[i], argTypes[i], arg) {
			return 0, c.errAt(e.Pos, "%s() argument %d must be %s, got %s",
				flat, i+1, typeName(sig.Params[i]), typeName(argTypes[i]))
		}
	}
	return sig.ReturnType, nil
}

// refuseUntypedEmptyArray reports `[]` passed where a type parameter is to be
// learned: an empty literal has no element to learn it from, and the generic
// message about empty literals would not say what to write instead.
func (c *Checker) refuseUntypedEmptyArray(callee string, arg ast.Expr, paramType ast.Type, idx int) error {
	lit, ok := arg.(*ast.ArrayLitExpr)
	if !ok || len(lit.Elems) > 0 || lit.Targeted || lit.ElemType != 0 {
		return nil
	}
	return c.errAt(lit.Pos, "cannot infer the type arguments of %s() from argument %d, an empty array: declare it first, as `let xs: %s = []` with the type parameters written out, and pass that",
		callee, idx+1, typeName(paramType))
}

// unifyTypeParam matches a parameter's declared type against the argument's,
// binding any type parameter it meets. It descends through arrays and
// optionals, so `fn first<T>(xs: T[]): T` infers T from an int[].
func (c *Checker) unifyTypeParam(e *ast.CallExpr, decl *ast.GenericDecl, paramType, argType ast.Type, idx int, binding map[string]ast.Type) error {
	// `b: Box<T>` given a Box<int>: T is what the instance was built with.
	if app, ok := ast.GenericAppOf(paramType); ok {
		def := ast.GetStructDef(argType)
		if def == nil || def.InstanceOf != app.Template || len(def.InstanceArgs) != len(app.Args) {
			return nil
		}
		for i := range app.Args {
			if err := c.unifyTypeParam(e, decl, app.Args[i], def.InstanceArgs[i], idx, binding); err != nil {
				return err
			}
		}
		return nil
	}

	switch {
	case ast.IsTypeParamType(paramType):
		name := ast.TypeParamName(paramType)
		if bound, ok := binding[name]; ok {
			if bound != argType && !canAssign(bound, argType, e.Args[idx]) {
				return c.errAt(e.Pos,
					"%s() binds %s to %s from an earlier argument, but argument %d is %s",
					displayGeneric(decl), name, typeName(bound), idx+1, typeName(argType))
			}
			return nil
		}
		if argType == ast.TypeVoid || argType == ast.TypeNull {
			return c.errAt(e.Pos,
				"cannot infer type parameter %s of %s() from argument %d, which is %s",
				name, displayGeneric(decl), idx+1, typeName(argType))
		}
		binding[name] = argType
		return nil

	case ast.IsArrayType(paramType) && ast.IsArrayType(argType):
		return c.unifyTypeParam(e, decl, ast.ElementType(paramType), ast.ElementType(argType), idx, binding)

	case ast.IsOptionalType(paramType) && ast.IsOptionalType(argType):
		return c.unifyTypeParam(e, decl, ast.OptionalInnerType(paramType), ast.OptionalInnerType(argType), idx, binding)

	// `guard: fn(Request): C?` given a function: C is whatever that function
	// takes or returns in the same place.
	case ast.IsFuncType(paramType) && ast.IsFuncType(argType):
		pp, ap := ast.FuncTypeParams(paramType), ast.FuncTypeParams(argType)
		if len(pp) != len(ap) {
			return nil
		}
		for i := range pp {
			if err := c.unifyTypeParam(e, decl, pp[i], ap[i], idx, binding); err != nil {
				return err
			}
		}
		return c.unifyTypeParam(e, decl, ast.FuncTypeReturn(paramType), ast.FuncTypeReturn(argType), idx, binding)

	default:
		// A concrete parameter type: nothing to infer, and the argument check
		// after instantiation reports a mismatch.
		return nil
	}
}

// instantiateFunc realises one instantiation, once. The flat name is the
// identity: a second call with the same type arguments reuses the function
// already built, which is what keeps `max(1,2)` and `max(3,4)` one function.
func (c *Checker) instantiateFunc(pos ast.Pos, decl *ast.GenericDecl, args []ast.Type) (string, error) {
	flat := genericFlatName(decl.Name, args)
	if c.instantiated[flat] {
		return flat, nil
	}
	if c.instantiator == nil {
		return "", c.errAt(pos, "internal error: no instantiator for generic '%s'", decl.Name)
	}

	fn, newStructs, methods, err := c.instantiator.InstantiateFunc(decl.Name, args)
	if err != nil {
		return "", c.errAt(pos, "instantiating %s<%s>: %v", displayGeneric(decl), typeArgList(args), err)
	}
	// Marked before the body is checked: a recursive generic calls itself with
	// the same type arguments, and without this that recursion never bottoms
	// out — it would instantiate forever.
	c.instantiated[flat] = true

	c.registerFuncSig(*fn)
	c.pending = append(c.pending, *fn)
	// Registered now, not when the pending list drains: the call that caused
	// this, wrap("hi").get(), is checked before then and needs the methods.
	for _, sd := range newStructs {
		c.registerStructDef(sd)
	}
	c.pendingStructs = append(c.pendingStructs, newStructs...)
	for _, m := range methods {
		c.registerFuncSig(m)
		c.pending = append(c.pending, m)
	}
	return flat, nil
}

// genericFlatName mirrors the parser's mangling. The two have to agree, because
// one names the function and the other looks it up.
func genericFlatName(name string, args []ast.Type) string {
	var b strings.Builder
	b.WriteString(name)
	for _, a := range args {
		b.WriteString("_")
		b.WriteString(typeMangleForName(a))
	}
	return b.String()
}

func typeMangleForName(t ast.Type) string {
	switch t {
	case ast.TypeInt:
		return "int"
	case ast.TypeBool:
		return "bool"
	case ast.TypeString:
		return "string"
	case ast.TypeLong:
		return "long"
	case ast.TypeDouble:
		return "double"
	case ast.TypeChar:
		return "char"
	case ast.TypeVoid:
		return "void"
	}
	switch {
	case ast.IsArrayType(t):
		return typeMangleForName(ast.ElementType(t)) + "arr"
	case ast.IsOptionalType(t):
		return typeMangleForName(ast.OptionalInnerType(t)) + "opt"
	case ast.IsStructType(t):
		return ast.StructName(t)
	case ast.IsEnumType(t):
		return ast.EnumName(t)
	case ast.IsInterfaceType(t):
		return ast.InterfaceName(t)
	}
	return "t"
}

func typeArgList(args []ast.Type) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = typeName(a)
	}
	return strings.Join(parts, ", ")
}

// registerFuncSig records a function's signature, the same way the first pass
// does for a function that was written out.
func (c *Checker) registerFuncSig(fn ast.Function) {
	var paramTypes []ast.Type
	var paramNames []string
	var defaultValues []ast.Expr
	for _, p := range fn.Params {
		paramTypes = append(paramTypes, p.Type)
		paramNames = append(paramNames, p.Name)
		defaultValues = append(defaultValues, p.DefaultValue)
	}
	c.funcs[fn.Name] = funcSig{
		Params:        paramTypes,
		ParamNames:    paramNames,
		DefaultValues: defaultValues,
		ReturnType:    fn.ReturnType,
		IsPrivate:     fn.IsPrivate,
	}
}

// A type parameter must never reach codegen: it has no C representation, so one
// that survived is a hole in instantiation rather than a program error. This is
// the net that says so plainly instead of emitting `void`.
func (c *Checker) rejectTypeParams(fn ast.Function) {
	for _, p := range fn.Params {
		if ast.IsTypeParamType(p.Type) {
			c.addError(fmt.Errorf("internal error: parameter '%s' of '%s' kept the type parameter %s after instantiation",
				p.Name, fn.Name, ast.TypeParamName(p.Type)))
		}
	}
	if ast.IsTypeParamType(fn.ReturnType) {
		c.addError(fmt.Errorf("internal error: the return type of '%s' kept the type parameter %s after instantiation",
			fn.Name, ast.TypeParamName(fn.ReturnType)))
	}
}

// registerStructDef records a struct's constructor and method signatures. The
// struct-validation pass does this for every struct written out; an
// instantiation arrives after that pass has run, so it registers here.
func (c *Checker) registerStructDef(sd ast.StructDef) {
	if len(sd.ConstructorParams) > 0 {
		var paramTypes []ast.Type
		for _, cp := range sd.ConstructorParams {
			paramTypes = append(paramTypes, cp.Type)
		}
		c.structConstructors[sd.Name] = paramTypes
	}
	if len(sd.Methods) == 0 {
		return
	}
	methods := make(map[string]funcSig, len(sd.Methods))
	for _, m := range sd.Methods {
		var mParamTypes []ast.Type
		var mParamNames []string
		var mDefaults []ast.Expr
		for _, p := range m.Params {
			mParamTypes = append(mParamTypes, p.Type)
			mParamNames = append(mParamNames, p.Name)
			mDefaults = append(mDefaults, p.DefaultValue)
		}
		methods[m.Name] = funcSig{
			Params:        mParamTypes,
			ParamNames:    mParamNames,
			DefaultValues: mDefaults,
			ReturnType:    m.ReturnType,
			IsPrivate:     m.IsPrivate,
		}
	}
	c.structMethods[sd.Name] = methods
}

// displayGeneric is a template's name as its caller wrote it: a module's is
// merged as route_guarded and written route.guarded.
func displayGeneric(decl *ast.GenericDecl) string {
	if decl.Module != "" {
		return decl.Module + "." + strings.TrimPrefix(decl.Name, decl.Module+"_")
	}
	return decl.Name
}

// mentionsTypeParam reports whether a parameter type still names a type
// parameter anywhere, and so has nothing concrete to give an argument.
func mentionsTypeParam(t ast.Type) bool {
	if _, ok := ast.GenericAppOf(t); ok {
		return true
	}
	switch {
	case ast.IsTypeParamType(t):
		return true
	case ast.IsArrayType(t):
		return mentionsTypeParam(ast.ElementType(t))
	case ast.IsOptionalType(t):
		return mentionsTypeParam(ast.OptionalInnerType(t))
	case ast.IsFuncType(t):
		for _, p := range ast.FuncTypeParams(t) {
			if mentionsTypeParam(p) {
				return true
			}
		}
		return mentionsTypeParam(ast.FuncTypeReturn(t))
	}
	return false
}
