package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// genLambdaExpr generates a closure/lambda expression.
// For closures with captures, it generates an environment struct and wrapper function.
// For closures without captures, it generates a plain function pointer.
//
// The generated C representation uses function pointer typedefs.
// Since DexLang already has FuncType support, we can generate a plain function
// for lambdas without captures.
// genLambdaClosure generates a lambda as a DexClosure*, whatever it captures.
// genLambdaExpr yields a bare function name when there is nothing to capture,
// which is what an ordinary assignment wants — but a deferred call needs a
// closure in hand either way, since the defer stack holds closures.
func (g *Generator) genLambdaClosure(out *strings.Builder, e *ast.LambdaExpr) {
	if len(g.lambdaCaptures(e)) > 0 {
		g.genLambdaExpr(out, e)
		return
	}
	var name strings.Builder
	g.genLambdaExpr(&name, e)
	var params []ast.Type
	for _, p := range e.Params {
		params = append(params, p.Type)
	}
	// The thunk that ignores the environment calls this lambda, and thunks are
	// emitted ahead of lambda bodies — so it needs a prototype. Declared with
	// the closure typedefs, which come first of all.
	g.closureTypes.WriteString(fmt.Sprintf("static %s %s(%s);\n",
		g.cType(e.ReturnType), name.String(), g.paramListC(e.Params)))
	g.genFuncValue(out, name.String(), ast.FuncTypeOf(params, e.ReturnType))
}

// paramListC renders a parameter list for a prototype, with void for none.
func (g *Generator) paramListC(params []ast.Param) string {
	if len(params) == 0 {
		return "void"
	}
	var b strings.Builder
	for i, p := range params {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(fmt.Sprintf("%s %s", g.cType(p.Type), p.Name))
	}
	return b.String()
}

func (g *Generator) genLambdaExpr(out *strings.Builder, e *ast.LambdaExpr) {
	idx := g.lambdaCounter
	g.lambdaCounter++

	// Determine captured variables from outer scope
	captured := g.lambdaCaptures(e)

	fnName := fmt.Sprintf("_dex_lambda_%d", idx)

	if len(captured) == 0 {
		// No captures — generate a simple static function
		var lw strings.Builder
		lw.WriteString(fmt.Sprintf("static %s %s(", g.cType(e.ReturnType), fnName))
		if len(e.Params) == 0 {
			lw.WriteString("void")
		} else {
			for i, p := range e.Params {
				if i > 0 {
					lw.WriteString(", ")
				}
				lw.WriteString(fmt.Sprintf("%s %s", g.cType(p.Type), p.Name))
			}
		}
		lw.WriteString(") {\n")

		// Save and restore generator state for the lambda body
		savedVarTypes := g.varTypes
		savedStrVars := g.strVars
		savedArrVars := g.arrVars
		savedStructVars := g.structVars
		g.varTypes = make(map[string]ast.Type)
		g.strVars = make(map[string]bool)
		g.arrVars = make(map[string]ast.Type)
		g.structVars = make(map[string]ast.Type)
		g.registerGlobalVars()

		for _, p := range e.Params {
			g.varTypes[p.Name] = p.Type
			if p.Type == ast.TypeString {
				g.strVars[p.Name] = true
			}
			g.registerContainerReceiver(p.Name, p.Type)
		}

		// The body's `return` belongs to the lambda, not to the function the
		// lambda is written inside, so the current signature is swapped for the
		// duration.
		//
		// Its scopes are its own as well: a `return` in the body releases what
		// the lambda declared, never the locals of the function it is written in.
		savedFn := g.currentFn
		savedScopes := g.scopeStack
		g.currentFn = &ast.Function{Name: fnName, Params: e.Params, ReturnType: e.ReturnType}
		g.scopeStack = nil
		g.pushScope()
		var bodyBuf strings.Builder
		restoreHoist := g.isolateFrame()
		savedDefer := g.fnHasDefer
		g.fnHasDefer = containsDefer(e.Body)
		if g.fnHasDefer {
			bodyBuf.WriteString("    size_t _dex_defer_base = _dex_defer_top;\n")
		}
		for _, stmt := range e.Body {
			g.genStmt(&bodyBuf, stmt, 1)
		}
		// Falling off the end is a way out too.
		g.popScope(&bodyBuf, "    ")
		g.emitUnreachableEnd(&bodyBuf, e.ReturnType, e.Body)
		g.fnHasDefer = savedDefer
		restoreHoist()
		g.scopeStack = savedScopes
		g.currentFn = savedFn
		lw.WriteString(bodyBuf.String())
		lw.WriteString("}\n")
		g.lambdaWrappers.WriteString(lw.String())

		// Restore state
		g.varTypes = savedVarTypes
		g.strVars = savedStrVars
		g.arrVars = savedArrVars
		g.structVars = savedStructVars

		// At call site, just reference the function name
		out.WriteString(fnName)
	} else {
		// Has captures — build an environment holding a copy of each captured
		// value, and a wrapper that unpacks it. This is the same shape as a
		// method value; only the contents of the environment differ.
		//
		// The environment takes a reference to every heap value it captures, so a
		// closure stays valid after the scope it was created in has gone.
		envName := fmt.Sprintf("_DexLambdaEnv_%d", idx)
		g.closureTypes.WriteString(fmt.Sprintf("typedef struct { DexObjHeader hdr;"))
		for _, cv := range captured {
			g.closureTypes.WriteString(fmt.Sprintf(" %s %s;", g.cType(cv.typ), cv.name))
		}
		g.closureTypes.WriteString(fmt.Sprintf(" } %s;\n", envName))

		destroyName := envName + "_destroy"
		g.closureWrappers.WriteString(fmt.Sprintf("static void %s(void* _p) {\n", destroyName))
		g.closureWrappers.WriteString(fmt.Sprintf("    %s* _e = (%s*)_p;\n    (void)_e;\n", envName, envName))
		for _, cv := range captured {
			var rel strings.Builder
			g.emitDestroyFields(&rel, "    ", "_e->"+cv.name, cv.typ, noOwner)
			g.closureWrappers.WriteString(rel.String())
		}
		g.closureWrappers.WriteString("}\n")

		// The wrapper reads the captures back into locals of the same names, so
		// the body generates exactly as it would have inline.
		var w strings.Builder
		w.WriteString(fmt.Sprintf("static %s %s(void* _env", g.cType(e.ReturnType), fnName))
		for _, p := range e.Params {
			w.WriteString(fmt.Sprintf(", %s %s", g.cType(p.Type), p.Name))
		}
		w.WriteString(") {\n")
		w.WriteString(fmt.Sprintf("    %s* _e = (%s*)_env;\n", envName, envName))
		for _, cv := range captured {
			w.WriteString(fmt.Sprintf("    %s %s = _e->%s;\n", g.cType(cv.typ), cv.name, cv.name))
		}

		savedVarTypes := g.varTypes
		savedStrVars := g.strVars
		savedArrVars := g.arrVars
		savedStructVars := g.structVars

		newVarTypes := make(map[string]ast.Type)
		newStrVars := make(map[string]bool)
		newArrVars := make(map[string]ast.Type)
		newStructVars := make(map[string]ast.Type)
		register := func(name string, typ ast.Type) {
			newVarTypes[name] = typ
			if typ == ast.TypeString {
				newStrVars[name] = true
			}
			// A captured or parameter `T[]?` / `S?` is a receiver once the body
			// narrows it, as registerContainerReceiver arranges elsewhere.
			if ast.IsOptionalType(typ) {
				typ = ast.OptionalInnerType(typ)
			}
			if ast.IsArrayType(typ) {
				newArrVars[name] = typ
			}
			if ast.IsStructType(typ) {
				newStructVars[name] = typ
			}
		}
		// Globals first, so a captured local or a parameter of the same name
		// shadows one; see namesGlobal.
		for name, typ := range g.globalVars {
			register(name, typ)
		}
		for _, cv := range captured {
			register(cv.name, cv.typ)
		}
		for _, p := range e.Params {
			register(p.Name, p.Type)
		}
		g.varTypes = newVarTypes
		g.strVars = newStrVars
		g.arrVars = newArrVars
		g.structVars = newStructVars

		// Captured values belong to the environment, not to this invocation, so
		// the body must not release them on the way out.
		savedScopes := g.scopeStack
		savedFn := g.currentFn
		g.currentFn = &ast.Function{Name: fnName, Params: e.Params, ReturnType: e.ReturnType}
		g.scopeStack = nil
		g.pushScope()
		var bodyBuf strings.Builder
		restoreHoist := g.isolateFrame()
		savedDefer := g.fnHasDefer
		g.fnHasDefer = containsDefer(e.Body)
		if g.fnHasDefer {
			bodyBuf.WriteString("    size_t _dex_defer_base = _dex_defer_top;\n")
		}
		for _, stmt := range e.Body {
			g.genStmt(&bodyBuf, stmt, 1)
		}
		// Falling off the end is a way out too.
		g.popScope(&bodyBuf, "    ")
		g.emitUnreachableEnd(&bodyBuf, e.ReturnType, e.Body)
		g.fnHasDefer = savedDefer
		restoreHoist()
		g.scopeStack = savedScopes
		g.currentFn = savedFn

		w.WriteString(bodyBuf.String())
		w.WriteString("}\n")
		g.closureWrappers.WriteString(w.String())

		g.varTypes = savedVarTypes
		g.strVars = savedStrVars
		g.arrVars = savedArrVars
		g.structVars = savedStructVars

		// Build the environment at the point the lambda is written.
		tmp := g.nextTemp()
		out.WriteString(fmt.Sprintf("({ %s* %s = (%s*)dex_closure_env_alloc(sizeof(%s), %s); ",
			envName, tmp, envName, envName, destroyName))
		for _, cv := range captured {
			out.WriteString(fmt.Sprintf("%s->%s = %s; ", tmp, cv.name, cv.src))
			var ret strings.Builder
			g.emitRetainValue(&ret, "", tmp+"->"+cv.name, cv.typ)
			out.WriteString(strings.ReplaceAll(ret.String(), "\n", " "))
		}
		out.WriteString(fmt.Sprintf("dex_closure_new((void*)%s, %s); })", fnName, tmp))
	}
}

func (g *Generator) lambdaCaptures(e *ast.LambdaExpr) []capturedVar {
	var out []capturedVar
	for _, cv := range g.findCapturedVars(e.Body) {
		isParam := false
		for _, p := range e.Params {
			if p.Name == cv.name {
				isParam = true
				break
			}
		}
		if !isParam {
			out = append(out, cv)
		}
	}
	return out
}
