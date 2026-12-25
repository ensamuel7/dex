package codegen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/resolve"
)

// spawnDoneSignal ends a task that returns nothing: receive on its handle
// waits for the task to finish, so the task sends a placeholder when it does.
// Its channel is buffered, so a handle nobody receives on never blocks it.
const spawnDoneSignal = "    { int _done = 0; dex_chan_send(_ch, &_done); }\n"

func (g *Generator) genSpawnExpr(out *strings.Builder, e *ast.SpawnExpr) {
	idx := g.spawnCounter
	g.spawnCounter++
	wrapperName := fmt.Sprintf("_dex_spawn_%d", idx)
	ctxType := fmt.Sprintf("_dex_spawn_%d_ctx", idx)

	if e.Body != nil {
		// Spawn block: spawn { body }
		// Determine captured variables from outer scope used in body
		captured := g.findCapturedVars(e.Body)
		g.emitSpawnWrapper(wrapperName, ctxType, captured, e.Body, e.ReturnType)

		// Generate call site inline (using GCC statement expression)
		retCType := g.cType(e.ReturnType)
		if retCType == "void" {
			retCType = "int" // placeholder for sizeof in fire-and-forget
		}
		out.WriteString(fmt.Sprintf("({ DexChan* _spawn_ch = dex_chan_new(sizeof(%s), 64, %s); ", retCType, g.chanElemCleanup(e.ReturnType)))
		out.WriteString(fmt.Sprintf("%s* _spawn_ctx = (%s*)malloc(sizeof(%s)); ", ctxType, ctxType, ctxType))
		out.WriteString("_spawn_ctx->_ch = _spawn_ch; dex_retain(_spawn_ch); ")
		// Every capture that holds a reference takes one, whatever its type.
		// Retaining heap types alone left an interface's box and a struct's
		// strings shared with the frame that spawned the thread, which
		// released them on its way out while the thread still read them.
		for _, cv := range captured {
			out.WriteString(fmt.Sprintf("_spawn_ctx->%s = %s; ", cv.name, cv.src))
			var ret strings.Builder
			g.emitRetainValue(&ret, "", "_spawn_ctx->"+cv.name, cv.typ)
			out.WriteString(strings.ReplaceAll(ret.String(), "\n", " "))
		}
		out.WriteString(fmt.Sprintf("dex_spawn_submit(%s, _spawn_ctx); ", wrapperName))
		out.WriteString("_spawn_ch; })")
	} else if e.Call != nil {
		// Spawn function call: spawn fn(args)
		call := e.Call.(*ast.CallExpr)
		if recv := g.spawnReceiver(call); recv != nil {
			g.genSpawnMethod(out, wrapperName, ctxType, call, recv, e.ReturnType)
			return
		}

		argTypes, coerced := g.spawnArgTypes(call)
		// Build context struct with channel + args
		g.spawnWrappers.WriteString(fmt.Sprintf("typedef struct { DexChan* _ch;"))
		for i := range call.Args {
			g.spawnWrappers.WriteString(fmt.Sprintf(" %s _a%d;", g.cType(argTypes[i]), i))
		}
		g.spawnWrappers.WriteString(fmt.Sprintf(" } %s;\n", ctxType))

		// Build wrapper function
		g.spawnWrappers.WriteString(fmt.Sprintf("void %s(void* _raw) {\n", wrapperName))
		g.spawnWrappers.WriteString(fmt.Sprintf("    %s* _ctx = (%s*)_raw;\n", ctxType, ctxType))
		g.spawnWrappers.WriteString("    DexChan* volatile _ch = _ctx->_ch;\n")
		for i := range call.Args {
			qual := ""
			if ast.IsHeapType(argTypes[i]) {
				qual = " volatile"
			}
			g.spawnWrappers.WriteString(fmt.Sprintf("    %s%s _a%d = _ctx->_a%d;\n", g.cType(argTypes[i]), qual, i, i))
		}
		g.spawnWrappers.WriteString("    free(_raw);\n")

		// Call the function
		retType := e.ReturnType
		callName := call.Name
		if call.Module != "" {
			callName = call.Module + "_" + call.Name
		}
		if retType != ast.TypeVoid {
			g.spawnWrappers.WriteString(fmt.Sprintf("    %s _ret = %s(", g.cType(retType), callName))
		} else {
			g.spawnWrappers.WriteString(fmt.Sprintf("    %s(", callName))
		}
		for i := range call.Args {
			if i > 0 {
				g.spawnWrappers.WriteString(", ")
			}
			g.spawnWrappers.WriteString(fmt.Sprintf("_a%d", i))
		}
		g.spawnWrappers.WriteString(");\n")
		if retType != ast.TypeVoid {
			g.spawnWrappers.WriteString("    dex_chan_send(_ch, &_ret);\n")
		}
		// Release heap-typed args before returning
		for i := range call.Args {
			var rel strings.Builder
			g.emitReleaseVar(&rel, "    ", fmt.Sprintf("_a%d", i), argTypes[i])
			g.spawnWrappers.WriteString(rel.String())
		}
		if retType == ast.TypeVoid {
			g.spawnWrappers.WriteString(spawnDoneSignal)
		}
		g.spawnWrappers.WriteString("    dex_release(_ch);\n")
		// void function — no return needed
		g.spawnWrappers.WriteString("}\n")

		// Generate call site
		retCType := g.cType(e.ReturnType)
		if retCType == "void" {
			retCType = "int" // use int for void tasks to have a valid sizeof
		}
		out.WriteString(fmt.Sprintf("({ DexChan* _spawn_ch = dex_chan_new(sizeof(%s), 1, %s); ", retCType, g.chanElemCleanup(e.ReturnType)))
		out.WriteString(fmt.Sprintf("%s* _spawn_ctx = (%s*)malloc(sizeof(%s)); ", ctxType, ctxType, ctxType))
		out.WriteString("_spawn_ctx->_ch = _spawn_ch; dex_retain(_spawn_ch); ")
		for i, arg := range call.Args {
			out.WriteString(fmt.Sprintf("_spawn_ctx->_a%d = ", i))
			switch {
			case coerced[i] && ast.IsInterfaceType(argTypes[i]):
				g.genInterfaceValue(out, arg, argTypes[i])
				out.WriteString("; ")
			case coerced[i] && isNullLit(arg):
				g.genOptionalArg(out, arg, argTypes[i])
				out.WriteString("; ")
			case coerced[i]:
				g.genOptionalStructOwned(out, arg, argTypes[i])
				out.WriteString("; ")
			default:
				g.genExpr(out, arg)
				out.WriteString("; ")
				g.emitRetainMovedArg(out, fmt.Sprintf("_spawn_ctx->_a%d", i), arg)
			}
		}
		out.WriteString(fmt.Sprintf("dex_spawn_submit(%s, _spawn_ctx); ", wrapperName))
		out.WriteString("_spawn_ch; })")
	}
}

func (g *Generator) emitSpawnWrapper(wrapperName, ctxType string, captured []capturedVar, body []ast.Stmt, retType ast.Type) {
	// Build context struct
	g.spawnWrappers.WriteString("typedef struct { DexChan* _ch;")
	for _, cv := range captured {
		g.spawnWrappers.WriteString(fmt.Sprintf(" %s %s;", g.cType(cv.typ), cv.name))
	}
	g.spawnWrappers.WriteString(fmt.Sprintf(" } %s;\n", ctxType))

	// Build wrapper function
	var sw strings.Builder
	sw.WriteString(fmt.Sprintf("void %s(void* _raw) {\n", wrapperName))
	sw.WriteString(fmt.Sprintf("    %s* _ctx = (%s*)_raw;\n", ctxType, ctxType))
	sw.WriteString("    DexChan* volatile _ch = _ctx->_ch;\n")
	for _, cv := range captured {
		sw.WriteString(fmt.Sprintf("    %s %s = _ctx->%s;\n", g.cType(cv.typ), cv.name, cv.name))
	}
	sw.WriteString("    free(_raw);\n")

	// The body runs on another thread, in a function of its own, so its
	// locals are its own scope's: registered in the enclosing function's,
	// they were released there, where they do not exist.
	savedScopes := g.scopeStack
	restoreHoist := g.isolateFrame()
	restoreVars := g.bindCaptures(captured)
	g.scopeStack = nil
	g.pushScope()
	var bodyBuf strings.Builder
	for _, stmt := range body {
		g.genStmt(&bodyBuf, stmt, 1)
	}
	g.popScope(&bodyBuf, "    ")
	g.scopeStack = savedScopes
	restoreVars()
	restoreHoist()
	sw.WriteString(bodyBuf.String())
	// The context holds a reference to every capture (taken at the call
	// site), released here once the body is done with it.
	for _, cv := range captured {
		var rel strings.Builder
		g.emitReleaseVar(&rel, "    ", cv.name, cv.typ)
		sw.WriteString(rel.String())
	}
	if retType == ast.TypeVoid {
		sw.WriteString(spawnDoneSignal)
	}
	sw.WriteString("    dex_release(_ch);\n")
	g.spawnWrappers.WriteString(sw.String())
	g.spawnWrappers.WriteString("}\n")
}

func (g *Generator) spawnReceiver(call *ast.CallExpr) ast.Expr {
	if call.Recv != nil {
		return call.Recv
	}
	if call.Module == "" {
		return nil
	}
	parts := strings.Split(call.Module, ".")
	if _, ok := g.varTypes[parts[0]]; !ok {
		return nil
	}
	var recv ast.Expr = &ast.Ident{Pos: call.Pos, Name: parts[0]}
	for _, field := range parts[1:] {
		recv = &ast.FieldAccessExpr{Pos: call.Pos, Object: recv, Field: field}
	}
	return recv
}

func (g *Generator) genSpawnMethod(out *strings.Builder, wrapperName, ctxType string, call *ast.CallExpr, recv ast.Expr, retType ast.Type) {
	values := append([]ast.Expr{recv}, call.Args...)
	recvType := g.typeOfExpr(recv)
	captured := []capturedVar{{name: "_recv", typ: recvType}}
	params := g.spawnMethodParams(recvType, call.Name)
	args := make([]ast.Expr, len(call.Args))
	for i, arg := range call.Args {
		name := fmt.Sprintf("_a%d", i)
		typ := g.typeOfExpr(arg)
		if isNullLit(arg) && i < len(params) {
			typ = params[i]
		}
		captured = append(captured, capturedVar{name: name, typ: typ})
		args[i] = &ast.Ident{Pos: call.Pos, Name: name}
	}
	inner := *call
	inner.Module, inner.Recv, inner.Args = "_recv", nil, args
	var body []ast.Stmt
	if retType == ast.TypeVoid {
		body = []ast.Stmt{&ast.ExprStmt{Pos: call.Pos, Expr: &inner}}
	} else {
		body = []ast.Stmt{&ast.SendStmt{Pos: call.Pos, Value: &inner}}
	}
	g.emitSpawnWrapper(wrapperName, ctxType, captured, body, retType)

	retCType := g.cType(retType)
	if retCType == "void" {
		retCType = "int" // use int for void tasks to have a valid sizeof
	}
	out.WriteString(fmt.Sprintf("({ DexChan* _spawn_ch = dex_chan_new(sizeof(%s), 1, %s); ", retCType, g.chanElemCleanup(retType)))
	out.WriteString(fmt.Sprintf("%s* _spawn_ctx = (%s*)malloc(sizeof(%s)); ", ctxType, ctxType, ctxType))
	out.WriteString("_spawn_ctx->_ch = _spawn_ch; dex_retain(_spawn_ch); ")
	for i, cv := range captured {
		target := "_spawn_ctx->" + cv.name
		out.WriteString(target + " = ")
		if isNullLit(values[i]) {
			g.genOptionalArg(out, values[i], cv.typ)
			out.WriteString("; ")
			continue
		}
		g.genExpr(out, values[i])
		out.WriteString("; ")
		g.emitRetainMovedArg(out, target, values[i])
	}
	out.WriteString(fmt.Sprintf("dex_spawn_submit(%s, _spawn_ctx); ", wrapperName))
	out.WriteString("_spawn_ch; })")
}

func (g *Generator) spawnMethodParams(recvType ast.Type, name string) []ast.Type {
	if def := ast.GetStructDef(recvType); def != nil {
		for _, m := range def.Methods {
			if m.Name == name {
				types := make([]ast.Type, len(m.Params))
				for i, p := range m.Params {
					types[i] = p.Type
				}
				return types
			}
		}
		return nil
	}
	return g.interfaceMethodParams(recvType, name)
}

func isNullLit(e ast.Expr) bool {
	_, ok := e.(*ast.NullLit)
	return ok
}

type capturedVar struct {
	name string
	typ  ast.Type
	src  string
}

// A narrowed optional is captured as its inner value, read from the C local
// the null check bound. That local belongs to the enclosing function, so the
// body, which runs in a function of its own, sees an ordinary non-optional
// variable instead.
func (g *Generator) captureOf(name string, typ ast.Type) capturedVar {
	cv := capturedVar{name: name, typ: typ, src: name}
	if inner, ok := g.narrowedTypes[name]; ok {
		cv.typ = inner
		if local, ok := g.narrowedVars[name]; ok {
			cv.src = local
		}
	}
	return cv
}

// findCapturedVars identifies variables referenced in spawn body that are defined in the outer scope.
func (g *Generator) findCapturedVars(body []ast.Stmt) []capturedVar {
	var result []capturedVar
	// Sorted, so a closure's environment has the same layout on every build.
	free := resolve.FreeNames(body)
	names := make([]string, 0, len(free))
	for name := range free {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if g.namesGlobal(name) {
			continue
		}
		if typ, ok := g.varTypes[name]; ok {
			result = append(result, g.captureOf(name, typ))
		}
	}
	return result
}

// namesGlobal reports whether name, inside the function being generated, means
// a module-level variable rather than a local or a parameter.
//
// A global is not captured. The closure reaches it where it lives, as the
// function it was written in does; a copy would see none of the writes made
// after the closure was built, and a copied mutex is a different mutex, so
// `defer mu.unlock()` released a lock nobody held and left the real one locked
// for good.
//
// A local of the same name shadows the global, so any declaration of the name
// in the function, anywhere in it, keeps the capture. That is conservative: a
// local declared in a sibling block captures where the global was meant. It
// errs toward the behaviour every closure had before.
func (g *Generator) namesGlobal(name string) bool {
	if _, ok := g.globalVars[name]; !ok {
		return false
	}
	if g.currentFn == nil {
		return true
	}
	for _, p := range g.currentFn.Params {
		if p.Name == name {
			return false
		}
	}
	return !resolve.DeclaredInFrame(g.currentFn.Body)[name]
}

func (g *Generator) emitRetainMovedArg(out *strings.Builder, target string, arg ast.Expr) {
	t := g.typeOfExpr(arg)
	if ast.IsStructType(t) || ast.IsPayloadEnumType(t) {
		g.emitRetainPushedStructFields(out, target, t, arg)
		return
	}
	if !g.borrowsHeapValue(arg) {
		return
	}
	var ret strings.Builder
	g.emitRetainValue(&ret, "", target, t)
	out.WriteString(strings.ReplaceAll(ret.String(), "\n", " "))
}

// bindCaptures types each capture as the body sees it, which differs from the
// enclosing frame for a narrowed optional.
func (g *Generator) bindCaptures(captured []capturedVar) func() {
	varTypes, strVars, arrVars, structVars := copyMap(g.varTypes), copyMap(g.strVars), copyMap(g.arrVars), copyMap(g.structVars)
	for _, cv := range captured {
		g.varTypes[cv.name] = cv.typ
		delete(g.strVars, cv.name)
		delete(g.arrVars, cv.name)
		delete(g.structVars, cv.name)
		if cv.typ == ast.TypeString {
			g.strVars[cv.name] = true
		}
		g.registerContainerReceiver(cv.name, cv.typ)
	}
	return func() {
		g.varTypes, g.strVars, g.arrVars, g.structVars = varTypes, strVars, arrVars, structVars
	}
}

func copyMap[K comparable, V any](m map[K]V) map[K]V {
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Narrowing is cleared too: the locals a null check bound are the enclosing
// function's, and a captured name is rebound in the body's own frame.
func (g *Generator) isolateFrame() func() {
	narrowing := g.saveNarrowing()
	g.narrowedVars, g.narrowedTypes = make(map[string]string), make(map[string]ast.Type)
	prelude, temps, registered, mark := g.stmtPrelude, g.stmtTemps, g.stmtTempsRegistered, g.stmtTempMark
	tryDepth, inLoop, loopDepth, loopTryDepth := g.tryDepth, g.isInLoop, g.loopDepth, g.loopTryDepth
	g.stmtPrelude, g.stmtTemps, g.stmtTempsRegistered, g.stmtTempMark = nil, nil, false, ""
	g.tryDepth, g.isInLoop, g.loopDepth, g.loopTryDepth = 0, false, 0, 0
	return func() {
		g.restoreNarrowing(narrowing)
		g.stmtPrelude, g.stmtTemps, g.stmtTempsRegistered, g.stmtTempMark = prelude, temps, registered, mark
		g.tryDepth, g.isInLoop, g.loopDepth, g.loopTryDepth = tryDepth, inLoop, loopDepth, loopTryDepth
	}
}

func (g *Generator) spawnArgTypes(call *ast.CallExpr) ([]ast.Type, []bool) {
	types := make([]ast.Type, len(call.Args))
	coerced := make([]bool, len(call.Args))
	var params []ast.Param
	if fn, ok := g.funcs[call.Name]; ok && call.Module == "" {
		params = fn.Params
	}
	for i, arg := range call.Args {
		types[i] = g.typeOfExpr(arg)
		if i >= len(params) {
			continue
		}
		pt := params[i].Type
		if ast.IsInterfaceType(pt) && !ast.IsInterfaceType(types[i]) {
			types[i], coerced[i] = pt, true
		} else if ast.IsStructOptionalType(pt) && !ast.IsOptionalType(types[i]) {
			types[i], coerced[i] = pt, true
		} else if _, isNull := arg.(*ast.NullLit); isNull && ast.IsOptionalType(pt) {
			types[i], coerced[i] = pt, true
		}
	}
	return types, coerced
}
