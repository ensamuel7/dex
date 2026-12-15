package codegen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/resolve"
)

func (g *Generator) genFunction(out *strings.Builder, fn *ast.Function) {
	// Reset var tracking for this function scope
	g.strVars = make(map[string]bool)
	g.arrVars = make(map[string]ast.Type)
	g.structVars = make(map[string]ast.Type)
	g.mapVars = make(map[string]ast.Type)
	g.sbVars = make(map[string]bool)
	g.varTypes = make(map[string]ast.Type)
	g.varAnnotations = make(map[string][]string)
	g.foreachCounter = 0
	g.scopeStack = nil
	g.currentFn = fn
	g.isInLoop = false
	g.loopDepth = 0
	g.narrowedVars = make(map[string]string)
	g.narrowedTypes = make(map[string]ast.Type)
	g.narrowCount = 0
	g.fnHasDefer = containsDefer(fn.Body)

	g.registerGlobalVars()

	// Register params (not tracked in scope — callee-borrows convention)
	for _, p := range fn.Params {
		g.varTypes[p.Name] = p.Type
		if p.Type == ast.TypeString {
			g.strVars[p.Name] = true
		}
		g.registerContainerReceiver(p.Name, p.Type)
		if ast.IsMapType(p.Type) {
			g.mapVars[p.Name] = p.Type
		}
		if p.Type == ast.TypeStringBuilder {
			g.sbVars[p.Name] = true
		}
	}

	// For main(), always emit "int main" in C regardless of Dex return type
	retType := g.cType(fn.ReturnType)
	if fn.Name == "main" {
		retType = "int"
	}
	name := fn.Name

	if fn.Name == "main" && g.greenMain() {
		// The real main starts the scheduler and runs this as the first task.
		out.WriteString("static int _dex_green_body(int argc, char** argv) {\n")
		out.WriteString("    (void)argc; (void)argv;\n")
	} else if fn.Name == "main" && g.usesOsArgs {
		out.WriteString("int main(int argc, char** argv) {\n")
	} else if fn.ReturnType == ast.TypeString && len(fn.Params) == 0 {
		out.WriteString(fmt.Sprintf("%s %s(void) {\n", retType, name))
	} else {
		out.WriteString(fmt.Sprintf("%s %s(", retType, name))
		for i, p := range fn.Params {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(fmt.Sprintf("%s %s", g.cType(p.Type), p.Name))
		}
		out.WriteString(") {\n")
	}

	// The caller's statement comes back into effect when this returns, so the
	// rest of the calling statement is not charged to this function's last line.
	if g.profile && g.usesRefcount {
		out.WriteString("    DEX_PF_FRAME();\n")
	}

	// Check if function uses #[region] — emit arena setup
	fnUsesArena := g.functionUsesRegion(fn)

	// Push function-level scope
	g.pushScope()

	if fnUsesArena {
		out.WriteString("    DexArena* _arena = dex_arena_new(65536);\n")
	}

	// Where this frame's deferred calls start. Taken before the body, so every
	// exit — a return, falling off the end, or an unwind reaching a catch
	// further out — runs exactly the calls this frame registered.
	if g.fnHasDefer {
		out.WriteString("    size_t _dex_defer_base = _dex_defer_top;\n")
	}

	g.adoptChangedParams(out, fn)

	// Line-buffer stdout. C block-buffers it whenever it is not a terminal, so a
	// long-running program whose output is redirected to a file or captured by a
	// container runtime would emit nothing until 4KB had accumulated — its logs
	// would appear late, out of order with stderr, and be lost entirely on a
	// crash.
	if fn.Name == "main" {
		out.WriteString("    setvbuf(stdout, NULL, _IOLBF, 0);\n")
		out.WriteString("    char _dex_stack_mark;\n")
		out.WriteString("    dex_install_fault_handler(&_dex_stack_mark);\n")
	}

	// Handed to the os runtime before anything can call os.args().
	if fn.Name == "main" && g.usesOsArgs {
		out.WriteString("    _dex_argc = argc;\n")
		out.WriteString("    _dex_argv = argv;\n")
	}

	// Register the leak report before anything can allocate.
	if fn.Name == "main" && g.memCheck && g.usesRefcount {
		out.WriteString("    dex_mc_init();\n")
	}
	if fn.Name == "main" && g.profile && g.usesRefcount {
		out.WriteString("    dex_pf_init();\n")
	}

	// Initialize global variables at the top of main()
	if fn.Name == "main" && len(g.globalLets) > 0 {
		for i := range g.globalLets {
			g.genGlobalInit(out, &g.globalLets[i])
		}
	}

	for _, stmt := range fn.Body {
		g.genStmt(out, stmt, 1)
	}

	if fnUsesArena {
		out.WriteString("    dex_arena_destroy(_arena);\n")
	}

	// Emit deferred calls at function exit (for fall-through paths)
	g.emitDeferredCalls(out, "    ")

	// For void main(), insert cleanup + implicit return 0
	if fn.Name == "main" && fn.ReturnType == ast.TypeVoid {
		// Shut down thread pool (joins all workers, ensuring pending tasks complete)
		if g.usesConcurrency {
			out.WriteString("    dex_spawn_pool_shutdown();\n")
		}
		g.popScope(out, "    ")
		// Release global heap-typed variables
		for _, gl := range g.globalLets {
			if ast.NeedsRelease(gl.Type) {
				g.emitReleaseVar(out, "    ", gl.Name, gl.Type)
			}
		}
		out.WriteString("    return 0;\n")
	} else {
		// Pop function scope (cleanup for functions that fall through without return)
		g.popScope(out, "    ")

		g.emitUnreachableEnd(out, fn.ReturnType, fn.Body)
	}

	out.WriteString("}\n")
	if fn.Name == "main" && g.greenMain() {
		out.WriteString("\nint main(int argc, char** argv) {\n    return dex_green_main(_dex_green_body, argc, argv);\n}\n")
	}
}

// emitUnreachableEnd marks the end of a body that always leaves by returning,
// throwing or calling a never function. C cannot see that through longjmp
// and warns about the missing return on every build; saying so explicitly is
// the whole fix. A body ending in a plain return needs nothing: C can see that
// one.
func (g *Generator) emitUnreachableEnd(out *strings.Builder, retType ast.Type, body []ast.Stmt) {
	if retType != ast.TypeVoid && retType != ast.TypeNever && !endsInReturn(body) && neverFallsThrough(body) {
		out.WriteString("    __builtin_unreachable();\n")
	}
}

func endsInReturn(body []ast.Stmt) bool {
	if len(body) == 0 {
		return false
	}
	_, ok := body[len(body)-1].(*ast.ReturnStmt)
	return ok
}

// neverFallsThrough reports whether a body always leaves by returning,
// throwing or calling a function declared never. A try counts when its own body and every handler do: an exception
// no handler claims is re-thrown, which does not return either.
func neverFallsThrough(body []ast.Stmt) bool {
	if len(body) == 0 {
		return false
	}
	switch last := body[len(body)-1].(type) {
	case *ast.ReturnStmt, *ast.ThrowStmt:
		return true
	case *ast.ExprStmt:
		return ast.IsNeverCall(last)
	case *ast.IfStmt:
		return len(last.Else) > 0 && neverFallsThrough(last.Then) && neverFallsThrough(last.Else)
	case *ast.BlockStmt:
		return neverFallsThrough(last.Stmts)
	case *ast.TryCatchStmt:
		if !neverFallsThrough(last.Body) {
			return false
		}
		for i := range last.Catches {
			if !neverFallsThrough(last.Catches[i].Body) {
				return false
			}
		}
		return true
	case *ast.SwitchStmt:
		if len(last.Default) == 0 {
			return false
		}
		for i := range last.Cases {
			if !neverFallsThrough(last.Cases[i].Body) {
				return false
			}
		}
		return neverFallsThrough(last.Default)
	}
	return false
}

// genGlobalInit emits initialization code for a module-level let/const variable.
// The static declaration is already emitted at file scope; this just assigns the value in main().
func (g *Generator) genGlobalInit(out *strings.Builder, gl *ast.LetStmt) {
	prefix := "    "
	name := gl.Name

	// Track type info so other codegen can resolve it
	g.varTypes[name] = gl.Type
	// A const whose value was written at its declaration is already set, and C
	// forbids assigning it here.
	if g.inlinedConsts[name] {
		return
	}
	if gl.Type == ast.TypeString {
		g.strVars[name] = true
	}
	if ast.IsArrayType(gl.Type) {
		g.arrVars[name] = gl.Type
	}
	if ast.IsStructType(gl.Type) {
		g.structVars[name] = gl.Type
	}
	if ast.IsMapType(gl.Type) {
		g.mapVars[name] = gl.Type
	}
	if gl.Type == ast.TypeStringBuilder {
		g.sbVars[name] = true
	}

	// A module-level mutex carries PTHREAD_MUTEX_INITIALIZER on its declaration.
	// That macro expands to a brace initialiser, which is only valid where an
	// initialiser is expected — assigning it here would not compile.
	if _, ok := gl.Value.(*ast.MutexLit); ok {
		return
	}

	switch {
	case gl.Type == ast.TypeString:
		if strLit, ok := gl.Value.(*ast.StringLit); ok {
			out.WriteString(fmt.Sprintf("%s%s = %s;\n", prefix, name, g.litRef(strLit.Value)))
		} else {
			out.WriteString(fmt.Sprintf("%s%s = ", prefix, name))
			g.genExpr(out, gl.Value)
			out.WriteString(";\n")
		}
	case ast.IsMapType(gl.Type):
		if _, ok := gl.Value.(*ast.MapLitExpr); ok {
			suffix := g.mapSuffix(gl.Type)
			out.WriteString(fmt.Sprintf("%s%s = dex_map_%s_new();\n", prefix, name, suffix))
		} else {
			out.WriteString(fmt.Sprintf("%s%s = ", prefix, name))
			g.genExpr(out, gl.Value)
			out.WriteString(";\n")
		}
	case ast.IsArrayType(gl.Type):
		if arrLit, ok := gl.Value.(*ast.ArrayLitExpr); ok {
			if ast.IsStructArrayType(gl.Type) {
				elemType := ast.ElementType(gl.Type)
				elemCType := g.cType(elemType)
				cleanupFn := g.structArrayCleanupFunc(elemType)
				out.WriteString(fmt.Sprintf("%s%s = dex_array_struct_new(sizeof(%s), %s);\n", prefix, name, elemCType, cleanupFn))
				for _, elem := range arrLit.Elems {
					out.WriteString(prefix)
					g.genStructArrayLitElem(out, name, elemType, elem)
					out.WriteString("\n")
				}
			} else {
				cNewFn := g.arrayNewFunc(gl.Type)
				out.WriteString(fmt.Sprintf("%s%s = %s();\n", prefix, name, cNewFn))
				for _, elem := range arrLit.Elems {
					out.WriteString(prefix)
					g.genArrayLitElem(out, name, gl.Type, elem)
					out.WriteString("\n")
				}
			}
		} else {
			out.WriteString(fmt.Sprintf("%s%s = ", prefix, name))
			g.genExpr(out, gl.Value)
			out.WriteString(";\n")
		}
	default:
		out.WriteString(fmt.Sprintf("%s%s = ", prefix, name))
		g.genExpr(out, gl.Value)
		out.WriteString(";\n")
	}
}

// genStmt emits one statement. Declarations and assignments are generated into a
// side buffer first so that any temporaries hoisted while evaluating the
// right-hand side can be declared before the statement and released after it —
// a block would put the declared variable out of scope, so the two halves are
// emitted around the statement rather than wrapped about it.
func (g *Generator) genStmt(out *strings.Builder, stmt ast.Stmt, indent int) {
	g.emitSiteMarker(out, stmt, indent)
	switch stmt.(type) {
	case *ast.LetStmt, *ast.AssignStmt, *ast.FieldAssignStmt, *ast.IndexAssignStmt, *ast.SendStmt:
	case *ast.ReturnStmt:
		// A return hoists too, but its releases have to land before the return
		// rather than after it, so the ReturnStmt case emits them itself.
		prefix := strings.Repeat("    ", indent)
		savedPrelude, savedTemps := g.stmtPrelude, g.stmtTemps
		g.beginStmtHoist()
		var body strings.Builder
		g.genStmtInner(&body, stmt, indent)
		g.emitHoistPrelude(out, prefix)
		out.WriteString(body.String())
		g.stmtPrelude, g.stmtTemps = savedPrelude, savedTemps
		return
	default:
		g.genStmtInner(out, stmt, indent)
		return
	}

	prefix := strings.Repeat("    ", indent)
	savedPrelude, savedTemps := g.stmtPrelude, g.stmtTemps
	g.beginStmtHoist()
	depth := len(g.scopeStack)
	declared, scopeMark := 0, ""
	if depth > 0 {
		declared, scopeMark = len(g.scopeStack[depth-1].vars), g.scopeStack[depth-1].mark
	}
	var body strings.Builder
	g.genStmtInner(&body, stmt, indent)
	g.emitHoistPrelude(out, prefix)
	out.WriteString(body.String())
	dropsTemps := g.stmtTempMark != ""
	g.emitHoistReleases(out, prefix)
	if dropsTemps {
		g.reregisterScopeVars(out, prefix, depth, declared, scopeMark)
	}
	// An assignment replaced what the variable held, and released it. Every
	// branch of the assignment leaves the new value in the variable, so the
	// cleanup entry is pointed at it here — once, rather than in each of them.
	if assign, ok := stmt.(*ast.AssignStmt); ok {
		g.emitUnwindSlotUpdate(out, prefix, assign.Name)
	}
	g.stmtPrelude, g.stmtTemps = savedPrelude, savedTemps
}

func (g *Generator) reregisterScopeVars(out *strings.Builder, prefix string, depth, declared int, scopeMark string) {
	if depth == 0 || len(g.scopeStack) != depth {
		return
	}
	scope := g.scopeStack[depth-1]
	if len(scope.vars) == declared {
		return
	}
	if scopeMark == "" && scope.mark != "" {
		out.WriteString(fmt.Sprintf("%s%s = _dex_cleanup_top;\n", prefix, scope.mark))
	}
	for _, sv := range scope.vars[declared:] {
		switch {
		case ast.IsInterfaceType(sv.typ):
			g.emitReregistration(out, prefix, sv.slot, sv.name+"._obj")
		case ast.IsStructOptionalType(sv.typ):
			held, _ := unwindHeld(sv.name, sv.typ)
			g.emitReregistration(out, prefix, sv.slot, held)
		case g.unwindTrackable(sv.typ):
			g.emitReregistration(out, prefix, sv.slot, sv.name)
		case ast.IsStructType(sv.typ):
			keys := make([]string, 0, len(sv.fieldSlots))
			for key := range sv.fieldSlots {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if held, ok := unwindHeld(sv.name+"."+key, fieldPathType(sv.typ, key)); ok {
					g.emitReregistration(out, prefix, sv.fieldSlots[key], held)
				}
			}
		}
	}
}

func (g *Generator) emitReregistration(out *strings.Builder, prefix, slot, value string) {
	if slot == "" {
		out.WriteString(fmt.Sprintf("%s_dex_cleanup_push(%s);\n", prefix, value))
		return
	}
	out.WriteString(fmt.Sprintf("%s%s = _dex_cleanup_push(%s);\n", prefix, slot, value))
}

// containsDefer reports whether a body registers any deferred call of its own.
// A defer inside a lambda belongs to that lambda's frame, not this one, so the
// walk stops at nested bodies.
func containsDefer(body []ast.Stmt) bool {
	found := false
	for _, stmt := range body {
		resolve.VisitStmtInFrame(stmt, func(st ast.Stmt) {
			if _, ok := st.(*ast.DeferStmt); ok {
				found = true
			}
		}, nil)
	}
	return found
}

// emitSiteMarker records the .dx position of the statement about to be
// generated, so that an allocation made while it runs can be reported against
// it. Only mem-check and profile builds emit anything: DEX_AT is a no-op macro
// otherwise, but the marker is also pure noise in the C that DEX_KEEP_C leaves
// behind, so it is left out entirely rather than emitted and compiled away.
func (g *Generator) emitSiteMarker(out *strings.Builder, stmt ast.Stmt, indent int) {
	if !g.siteMarkers() {
		return
	}
	pos := ast.StmtPos(stmt)
	if pos.Line == 0 {
		return
	}
	file := pos.File
	if file == "" {
		file = "<unknown>"
	}
	out.WriteString(fmt.Sprintf("%sDEX_AT(%s);\n",
		strings.Repeat("    ", indent),
		cStringLit(fmt.Sprintf("%s:%d", file, pos.Line))))
}

// cStringLit quotes a string for emission as a C literal.
func cStringLit(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\n':
			b.WriteString("\\n")
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// registerGlobalVars makes the module-level variables resolvable by name in the
// body about to be generated: a function, or a lambda, which reaches a global
// where it lives rather than through a captured copy.
func (g *Generator) registerGlobalVars() {
	for name, typ := range g.globalVars {
		g.varTypes[name] = typ
		if typ == ast.TypeString {
			g.strVars[name] = true
		}
		if ast.IsArrayType(typ) {
			g.arrVars[name] = typ
		}
		if ast.IsStructType(typ) {
			g.structVars[name] = typ
		}
		if ast.IsMapType(typ) {
			g.mapVars[name] = typ
		}
		if typ == ast.TypeStringBuilder {
			g.sbVars[name] = true
		}
	}
}

// adoptChangedParams gives the function its own reference to each parameter it
// changes. Parameters are borrowed: the caller keeps its reference and releases
// it afterwards. Assigning one, or a field of a struct one, released what the
// caller still held, so the caller then read and released freed memory; and the
// value assigned was never released. A parameter that is changed takes its own
// references on entry and is released like a local on every way out.
func (g *Generator) adoptChangedParams(out *strings.Builder, fn *ast.Function) {
	for _, p := range fn.Params {
		if p.Name == "self" || ast.IsRefType(p.Type) || !ast.NeedsRelease(p.Type) {
			continue
		}
		isStruct := ast.IsStructType(p.Type)
		if !isStruct && p.Type != ast.TypeString && !ast.IsArrayType(p.Type) && !ast.IsMapType(p.Type) {
			continue
		}
		if !g.isReassigned(p.Name) && !(isStruct && fieldAssigned(fn.Body, p.Name)) {
			continue
		}
		if isStruct {
			g.emitRetainBorrowedStructFields(out, "    ", p.Name, p.Type)
		} else {
			out.WriteString(fmt.Sprintf("    dex_retain(%s);\n", p.Name))
		}
		g.registerScopeVar(out, "    ", p.Name, p.Type)
	}
}

// fieldAssigned reports whether body assigns a field of name, directly or
// through nested fields (name.a = .., name.a.b = ..).
func fieldAssigned(body []ast.Stmt, name string) bool {
	found := false
	resolve.VisitStmts(body, func(st ast.Stmt) {
		fa, ok := st.(*ast.FieldAssignStmt)
		if !ok {
			return
		}
		obj := fa.Object
		for {
			switch o := obj.(type) {
			case *ast.Ident:
				if o.Name == name {
					found = true
				}
				return
			case *ast.FieldAccessExpr:
				obj = o.Object
				continue
			}
			return
		}
	}, func(ast.Expr) {})
	return found
}
