package codegen

import (
	"fmt"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// extractNullCheckCodegen detects null comparison patterns in conditions for codegen narrowing.
func extractNullCheckCodegen(cond ast.Expr) (string, bool) {
	binExpr, ok := cond.(*ast.BinaryExpr)
	if !ok {
		return "", false
	}
	if binExpr.Op != ast.BinEq && binExpr.Op != ast.BinNeq {
		return "", false
	}
	if ident, ok := binExpr.Left.(*ast.Ident); ok {
		if _, ok := binExpr.Right.(*ast.NullLit); ok {
			return ident.Name, binExpr.Op == ast.BinNeq
		}
	}
	if _, ok := binExpr.Left.(*ast.NullLit); ok {
		if ident, ok := binExpr.Right.(*ast.Ident); ok {
			return ident.Name, binExpr.Op == ast.BinNeq
		}
	}
	return "", false
}

// nonNullWhenCodegen mirrors the checker's nonNullWhen: the variables a
// condition proves are not null when it evaluates to `outcome`, remembered per
// node so a long `&&` chain stays linear.
func (g *Generator) nonNullWhenCodegen(cond ast.Expr, outcome bool) []string {
	key := nullFactKey{cond, outcome}
	if names, ok := g.nullFacts[key]; ok {
		return names
	}
	var names []string
	switch e := cond.(type) {
	case *ast.UnaryExpr:
		if e.Op == ast.UnaryNot {
			names = g.nonNullWhenCodegen(e.Operand, !outcome)
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case ast.BinAnd:
			if outcome {
				names = joinNames(g.nonNullWhenCodegen(e.Left, true), g.nonNullWhenCodegen(e.Right, true))
			}
		case ast.BinOr:
			if !outcome {
				names = joinNames(g.nonNullWhenCodegen(e.Left, false), g.nonNullWhenCodegen(e.Right, false))
			}
		case ast.BinEq, ast.BinNeq:
			if name, isNotNull := extractNullCheckCodegen(e); name != "" && isNotNull == outcome {
				names = []string{name}
			}
		}
	}
	if g.nullFacts == nil {
		g.nullFacts = make(map[nullFactKey][]string)
	}
	g.nullFacts[key] = names
	return names
}

type nullFactKey struct {
	cond    ast.Expr
	outcome bool
}

// A fresh slice, so a remembered answer is never appended to in place.
func joinNames(a, b []string) []string {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]string, 0, len(a)+len(b))
	return append(append(out, a...), b...)
}

func (g *Generator) emitNarrowings(out *strings.Builder, prefix string, names []string) {
	for _, name := range names {
		if _, done := g.narrowedTypes[name]; done {
			continue
		}
		g.emitNarrowing(out, prefix, name)
	}
}

// Narrowing is lexical: a block's narrowed names end with the block, as the C
// locals holding them do. pushScope saves, popScope restores.
type narrowState struct {
	vars  map[string]string
	types map[string]ast.Type
}

func (g *Generator) saveNarrowing() narrowState {
	st := narrowState{vars: make(map[string]string, len(g.narrowedVars)), types: make(map[string]ast.Type, len(g.narrowedTypes))}
	for k, v := range g.narrowedVars {
		st.vars[k] = v
	}
	for k, v := range g.narrowedTypes {
		st.types[k] = v
	}
	return st
}

func (g *Generator) restoreNarrowing(st narrowState) {
	g.narrowedVars = st.vars
	g.narrowedTypes = st.types
}

// emitNarrowing emits a narrowed variable declaration for an optional variable
// and registers it in the narrowedVars map so genExpr uses the narrowed name.
func (g *Generator) emitNarrowing(out *strings.Builder, prefix, varName string) {
	varType, ok := g.varTypes[varName]
	if !ok || !ast.IsOptionalType(varType) {
		return
	}
	inner := ast.OptionalInnerType(varType)
	if ast.IsValueType(inner) {
		narrowedName := g.nextNarrowName(varName)
		out.WriteString(fmt.Sprintf("%s%s %s = %s.value;\n", prefix, g.cType(inner), narrowedName, varName))
		g.narrowedVars[varName] = narrowedName
		g.narrowedTypes[varName] = inner
		return
	}
	if ast.IsStructType(inner) {
		// Optional structs are Dex_Foo* — bind a value copy so everything
		// downstream (field access, encode, calls) sees a plain struct.
		narrowedName := g.nextNarrowName(varName)
		out.WriteString(fmt.Sprintf("%s%s %s = *%s;\n", prefix, g.cType(inner), narrowedName, varName))
		g.narrowedVars[varName] = narrowedName
		g.narrowedTypes[varName] = inner
		return
	}
	// Heap types (string, array, struct array) keep the same C variable — the
	// pointer is already the value — but the narrowed *type* still matters so
	// method calls and field access resolve against the inner type.
	g.narrowedTypes[varName] = inner
}

// Unique per function: two guards on one variable in one block each bind
// their own local, where one name would be a C redefinition.
func (g *Generator) nextNarrowName(varName string) string {
	g.narrowCount++
	return fmt.Sprintf("_narrow_%s_%d", varName, g.narrowCount)
}

// genForInit generates the init part of a for loop (no trailing semicolon).
func (g *Generator) genForInit(out *strings.Builder, stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.LetStmt:
		g.varTypes[s.Name] = s.Type
		if s.Type == ast.TypeString {
			g.strVars[s.Name] = true
		}
		if ast.IsArrayType(s.Type) {
			g.arrVars[s.Name] = s.Type
		}
		out.WriteString(fmt.Sprintf("%s %s = ", g.cType(s.Type), s.Name))
		g.genExpr(out, s.Value)
	case *ast.AssignStmt:
		out.WriteString(fmt.Sprintf("%s = ", s.Name))
		g.genExpr(out, s.Value)
	}
}

// genForPost generates the post part of a for loop (no trailing semicolon).
func (g *Generator) genForPost(out *strings.Builder, stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.IncrementStmt:
		if t, ok := g.varTypes[s.Name]; ok && isPrimitiveRef(t) {
			out.WriteString(fmt.Sprintf("(*%s)++", s.Name))
		} else {
			out.WriteString(fmt.Sprintf("%s++", s.Name))
		}
	case *ast.DecrementStmt:
		if t, ok := g.varTypes[s.Name]; ok && isPrimitiveRef(t) {
			out.WriteString(fmt.Sprintf("(*%s)--", s.Name))
		} else {
			out.WriteString(fmt.Sprintf("%s--", s.Name))
		}
	case *ast.CompoundAssignStmt:
		if t, ok := g.varTypes[s.Name]; ok && isPrimitiveRef(t) {
			out.WriteString(fmt.Sprintf("(*%s) %s= ", s.Name, g.cBinOp(s.Op)))
		} else {
			out.WriteString(fmt.Sprintf("%s %s= ", s.Name, g.cBinOp(s.Op)))
		}
		g.genExpr(out, s.Value)
	case *ast.AssignStmt:
		if isPrimitiveRef(g.varTypes[s.Name]) {
			out.WriteString(fmt.Sprintf("(*%s) = ", s.Name))
		} else {
			out.WriteString(fmt.Sprintf("%s = ", s.Name))
		}
		g.genExpr(out, s.Value)
	}
}

// exprToString renders an expression to a string (for use in foreach).
func (g *Generator) exprToString(expr ast.Expr) string {
	var buf strings.Builder
	g.genExpr(&buf, expr)
	return buf.String()
}

// isNewAlloc returns true if the expression produces a +1 ref (new allocation).
// Variable references are borrowed (not +1).
func (g *Generator) isNewAlloc(expr ast.Expr) bool {
	// json.Value has its own ownership rules: indexing a document mints a
	// reference where indexing an array only borrows one, and its literals build
	// a fresh document.
	if g.typeOfExpr(expr) == ast.TypeJsonValue {
		return g.jsonValueOwned(expr)
	}
	switch expr.(type) {
	case *ast.EnumCtorExpr:
		return true // a variant is built in a fresh box
	case *ast.EnumAccessExpr:
		// Naming a payload enum's fieldless variant allocates a box too: it is
		// a constructor call, not a constant, even though it reads like one.
		// A plain enum is still an integer and still allocates nothing.
		return ast.IsPayloadEnumType(g.typeOfExpr(expr))
	case *ast.Ident:
		// Naming a top-level function where a value is expected mints a fresh
		// closure over no environment, so it is an allocation despite reading
		// like a variable.
		if g.isFuncValueIdent(expr) {
			return true
		}
		return false // borrowed reference
	case *ast.FieldAccessExpr:
		// Reading a field borrows it, but naming a method builds a fresh closure
		// over the receiver.
		if fa, isField := expr.(*ast.FieldAccessExpr); isField && fa.IsMethodValue {
			return true
		}
		return false // borrowed from struct field
	case *ast.IndexExpr:
		return g.isMapHeapRead(expr)
	case *ast.SliceExpr:
		return true // slice produces a new array (+1 ref)
	case *ast.StringLit:
		return true // dex_string_from_lit produces +1
	case *ast.CallExpr:
		return true // function calls produce +1
	case *ast.BinaryExpr:
		return true // concat produces +1
	case *ast.ReceiveExpr:
		return true // channel receive produces +1
	case *ast.StringInterpExpr:
		return true // interpolation produces +1
	case *ast.MatchExpr:
		return true // match produces a new value
	case *ast.ArrayLitExpr, *ast.MapLitExpr, *ast.ObjectLitExpr:
		return true // a literal container is freshly allocated (+1)
	case *ast.LambdaExpr:
		return true
	default:
		return false // conservative: assume borrowed to avoid premature free
	}
}

// genArrayLitElem fills one slot of an array literal, and is the only place
// that decides who owns the element.
//
// It emits a push rather than writing `arr->data[i]` directly, which is what
// the three array-literal sites used to do. That shape was wrong twice over:
//
//	Ownership. The array's destructor releases every slot, so an element the
//	literal only borrowed — a variable, a struct field, an index — was
//	released once by the array and again by whoever actually owned it.
//	`let argv: string[] = ["find", dir]` freed the caller's `dir`, and the
//	damage surfaced as a SIGBUS in unrelated code several calls later.
//
//	Capacity. A fresh array has room for eight, and a literal with more
//	elements than that wrote past the allocation.
//
// push grows the array and retains what it is handed, so an expression that
// minted a reference has to give it back afterwards. isNewAlloc is the single
// source of truth for which expressions those are.
func (g *Generator) genArrayLitElem(out *strings.Builder, arrVar string, arrType ast.Type, elem ast.Expr) {
	pushFn := g.arrayPushFunc(arrType)
	if arrType != ast.TypeArrayString {
		// Every other element type is a value: nothing to own, nothing to free.
		out.WriteString(fmt.Sprintf("%s(%s, ", pushFn, arrVar))
		g.genExpr(out, elem)
		out.WriteString(");")
		return
	}
	tmp := g.nextTemp()
	out.WriteString(fmt.Sprintf("{ DexString* %s = ", tmp))
	g.genExpr(out, elem)
	out.WriteString(fmt.Sprintf("; %s(%s, %s);", pushFn, arrVar, tmp))
	if g.isNewAlloc(elem) {
		out.WriteString(fmt.Sprintf(" dex_release(%s);", tmp))
	}
	out.WriteString(" }")
}

// alwaysExitsCodegen mirrors the checker's alwaysExits: does this statement list
// unconditionally leave the enclosing block?
func alwaysExitsCodegen(stmts []ast.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch last := stmts[len(stmts)-1].(type) {
	case *ast.ReturnStmt, *ast.ThrowStmt, *ast.BreakStmt, *ast.ContinueStmt:
		return true
	case *ast.IfStmt:
		return last.Else != nil && alwaysExitsCodegen(last.Then) && alwaysExitsCodegen(last.Else)
	}
	return ast.IsNeverCall(stmts[len(stmts)-1])
}

// --- Statement-scoped owned temporaries ---
//
// An expression like s.toUpper() returns a +1 reference. When the value is
// stored, the storer takes it over; when it is only read — printed, or passed to
// something that borrows — nobody owns it and it leaks. These hoist it into a
// temporary released at the end of the statement.

func (g *Generator) beginStmtHoist() {
	g.stmtPrelude = &strings.Builder{}
	g.stmtTemps = nil
}

// Disabled where a hoisted declaration has nowhere to go.
func (g *Generator) hoistingEnabled() bool {
	return g.stmtPrelude != nil
}

// For a consumer that only borrows: a minted reference is bound to a
// statement-scoped temporary instead.
func (g *Generator) genBorrowed(out *strings.Builder, expr ast.Expr) {
	t := g.typeOfExpr(expr)
	if !g.hoistingEnabled() {
		g.genExpr(out, expr)
		return
	}
	// Produced here rather than borrowed from somewhere that still owns it. A
	// struct built on the spot owns its heap fields, so it is hoisted too.
	var owned bool
	switch {
	case ast.IsHeapType(t), ast.IsHeapOptionalType(t), ast.IsStructOptionalType(t):
		owned = g.isNewAlloc(expr)
	case ast.IsStructType(t) && ast.NeedsRelease(t), ast.IsInterfaceType(t):
		owned = !g.borrowsHeapValue(expr)
	}
	if !owned {
		g.genExpr(out, expr)
		return
	}
	// Generated against a fresh prelude so anything it hoists in turn is declared
	// before this declaration rather than spliced into the middle of it.
	savedPrelude := g.stmtPrelude
	g.stmtPrelude = &strings.Builder{}
	var exprBuf strings.Builder
	g.genExpr(&exprBuf, expr)
	nested := g.stmtPrelude.String()
	g.stmtPrelude = savedPrelude

	tmp := g.nextTemp()
	g.stmtPrelude.WriteString(nested)
	g.stmtPrelude.WriteString(fmt.Sprintf("%s %s = %s; ", g.cType(t), tmp, exprBuf.String()))
	// A struct literal copies borrowed heap fields without retaining them, and
	// the temporary's release would drop a reference it never owned.
	if _, _, isLit := structAssignments(expr); isLit && ast.IsStructType(t) {
		var retains strings.Builder
		g.emitRetainStructLitFields(&retains, "", tmp, t, expr)
		g.stmtPrelude.WriteString(strings.ReplaceAll(strings.TrimRight(retains.String(), "\n"), "\n", " "))
		if retains.Len() > 0 {
			g.stmtPrelude.WriteString(" ")
		}
	}
	g.registerTempForUnwind(g.stmtPrelude, tmp, t)
	g.stmtTemps = append(g.stmtTemps, scopeVar{name: tmp, typ: t})
	out.WriteString(tmp)
}

// Wraps a generated statement in a block declaring and releasing its hoists.
//
// The test is on the prelude rather than on the temporaries because the two no
// longer imply each other. genBorrowed only ever hoists something it also has to
// release, so for a long time "has declarations" and "has releases" were the
// same question. An expression method receiver broke that: it is hoisted so it
// is evaluated exactly once, but a receiver read out of an array or a field was
// only borrowed and must not be released. Keying off the temporaries dropped
// those declarations on the floor and emitted a statement referring to a
// variable that was never declared.
func (g *Generator) emitWithHoists(out *strings.Builder, prefix, stmt string) {
	if g.stmtPrelude == nil || (g.stmtPrelude.Len() == 0 && len(g.stmtTemps) == 0) {
		out.WriteString(prefix + stmt)
		g.stmtPrelude = nil
		g.stmtTemps = nil
		return
	}
	mark := ""
	if g.stmtTempsRegistered {
		mark = g.nextCleanupMark()
	}
	out.WriteString(prefix + "{ ")
	if mark != "" {
		out.WriteString(fmt.Sprintf("size_t %s = _dex_cleanup_top; ", mark))
	}
	out.WriteString(g.stmtPrelude.String() + strings.TrimRight(stmt, "\n") + " ")
	for i := len(g.stmtTemps) - 1; i >= 0; i-- {
		var rel strings.Builder
		g.emitReleaseVar(&rel, "", g.stmtTemps[i].name, g.stmtTemps[i].typ)
		out.WriteString(strings.ReplaceAll(strings.TrimRight(rel.String(), "\n"), "\n", " ") + " ")
	}
	if mark != "" {
		out.WriteString(fmt.Sprintf("_dex_cleanup_drop_to(%s); ", mark))
	}
	out.WriteString("}\n")
	g.stmtPrelude = nil
	g.stmtTemps = nil
	g.stmtTempsRegistered = false
}

// genCondition generates an `if` or `while` condition, releasing anything the
// condition itself minted.
//
// A condition is not a statement, so there is no prelude for genBorrowed to
// hoist into: a minted operand or argument there used to be leaked once per
// evaluation, which in a loop is once per iteration. The hoists are therefore
// emitted inside a statement expression wrapping the condition rather than
// ahead of it, which matters twice over. A `while` re-evaluates its condition,
// and a statement expression is re-evaluated with it, where a declaration
// placed before the loop would not be. And a release that happens inside the
// condition cannot be skipped by a `return` or a `break` in the body.
//
// Hoisting is suspended inside `&&` and `||`, because the whole point of those
// is that their right-hand side may not be evaluated at all. In
// `if (!s.isEmpty() && s.substring(0, 1) == "a")` the substring must not run on
// an empty string, and a hoisted declaration would run it unconditionally —
// turning a leak into a crash.
func (g *Generator) genCondition(out *strings.Builder, cond ast.Expr) {
	savedPrelude := g.stmtPrelude
	savedTemps := g.stmtTemps
	savedRegistered := g.stmtTempsRegistered
	g.stmtPrelude = &strings.Builder{}
	g.stmtTemps = nil
	g.stmtTempsRegistered = false

	var condBuf strings.Builder
	g.genExprNoParen(&condBuf, cond)

	prelude := g.stmtPrelude.String()
	temps := g.stmtTemps
	registered := g.stmtTempsRegistered
	g.stmtPrelude = savedPrelude
	g.stmtTemps = savedTemps
	g.stmtTempsRegistered = savedRegistered

	if prelude == "" && len(temps) == 0 {
		out.WriteString(condBuf.String())
		return
	}

	result := g.nextTemp()
	mark := ""
	if registered {
		mark = g.nextCleanupMark()
	}
	out.WriteString("({ ")
	if mark != "" {
		out.WriteString(fmt.Sprintf("size_t %s = _dex_cleanup_top; ", mark))
	}
	out.WriteString(prelude)
	out.WriteString(fmt.Sprintf("_Bool %s = (%s); ", result, condBuf.String()))
	for i := len(temps) - 1; i >= 0; i-- {
		var rel strings.Builder
		g.emitReleaseVar(&rel, "", temps[i].name, temps[i].typ)
		out.WriteString(strings.ReplaceAll(strings.TrimRight(rel.String(), "\n"), "\n", " ") + " ")
	}
	if mark != "" {
		out.WriteString(fmt.Sprintf("_dex_cleanup_drop_to(%s); ", mark))
	}
	out.WriteString(fmt.Sprintf("%s; })", result))
}

func (g *Generator) genShortCircuit(out *strings.Builder, e *ast.BinaryExpr) {
	out.WriteString("(")
	g.genCondition(out, e.Left)
	out.WriteString(fmt.Sprintf(" %s ", g.cBinOp(e.Op)))
	// The right-hand side runs only once the left has settled what it proves
	// (true for &&, false for ||), so an optional it checked is narrowed there:
	// bound inside the operand, where it exists only if the operand runs.
	saved := g.saveNarrowing()
	var decls strings.Builder
	g.emitNarrowings(&decls, "", g.nonNullWhenCodegen(e.Left, e.Op == ast.BinAnd))
	var right strings.Builder
	g.genCondition(&right, e.Right)
	g.restoreNarrowing(saved)
	if decls.Len() == 0 {
		out.WriteString(right.String())
	} else {
		result := g.nextTemp()
		out.WriteString(fmt.Sprintf("({ %s_Bool %s = (%s); %s; })",
			strings.ReplaceAll(decls.String(), "\n", " "), result, right.String(), result))
	}
	out.WriteString(")")
}

// For a statement that must not be wrapped in a block — a `let`, whose variable
// has to stay in scope. Pair with emitHoistReleases.
func (g *Generator) emitHoistPrelude(out *strings.Builder, prefix string) {
	if g.stmtPrelude == nil || g.stmtPrelude.Len() == 0 {
		g.stmtTempMark = ""
		return
	}
	// No block to scope the mark to, so it is declared alongside the statement.
	// emitHoistReleases drops to it once the releases have run.
	if g.stmtTempMark != "" {
		out.WriteString(fmt.Sprintf("%ssize_t %s = _dex_cleanup_top;\n", prefix, g.stmtTempMark))
		g.stmtTempMark = ""
	} else if g.stmtTempsRegistered {
		g.stmtTempMark = g.nextCleanupMark()
		out.WriteString(fmt.Sprintf("%ssize_t %s = _dex_cleanup_top;\n", prefix, g.stmtTempMark))
	}
	out.WriteString(prefix + g.stmtPrelude.String() + "\n")
}

// The prelude is left in place: a return emits its releases while generating its
// body, but its declarations are written ahead of that body.
func (g *Generator) emitHoistReleases(out *strings.Builder, prefix string) {
	for i := len(g.stmtTemps) - 1; i >= 0; i-- {
		// emitReleaseVar rather than a bare release: a hoisted struct is freed by
		// releasing each of its heap fields, not the struct itself.
		g.emitReleaseVar(out, prefix, g.stmtTemps[i].name, g.stmtTemps[i].typ)
	}
	if g.stmtTempMark != "" {
		g.emitCleanupRestore(out, prefix, g.stmtTempMark)
		g.stmtTempMark = ""
	} else if g.stmtTempsRegistered && g.stmtPrelude != nil && g.stmtPrelude.Len() > 0 {
		g.stmtTempMark = g.nextCleanupMark()
		g.emitCleanupRestore(out, prefix, g.stmtTempMark)
	}
	g.stmtTempsRegistered = false
	g.stmtTemps = nil
}

// Such a literal needs a retain even in a function with nothing to clean up.
// structHasReleasableField reports whether a struct carries any reference
// counted field, directly or through a nested struct.
//
// It asks in advance what emitRetainBorrowedStructFields answers by emitting
// nothing, so that returning a struct of plain data is not rewritten into a
// temporary for the sake of a retain that would not be written.
func (g *Generator) structHasReleasableField(structType ast.Type) bool {
	def := ast.GetStructDef(structType)
	if def == nil {
		return false
	}
	for _, f := range def.Fields {
		if !ast.NeedsRelease(f.Type) {
			continue
		}
		// A nested struct needs release only if something inside it does, so
		// this recurses the way the emitter does rather than stopping here.
		if ast.IsStructType(f.Type) {
			if g.structHasReleasableField(f.Type) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

func (g *Generator) structLitBorrowsHeapField(structType ast.Type, lit ast.Expr) bool {
	def := ast.GetStructDef(structType)
	if def == nil {
		return false
	}
	names, values, ok := structAssignments(lit)
	if !ok {
		return false
	}
	fieldTypes := make(map[string]ast.Type, len(def.Fields))
	for _, f := range def.Fields {
		fieldTypes[f.Name] = f.Type
	}
	for i, name := range names {
		if i >= len(values) {
			break
		}
		ft, ok := fieldTypes[name]
		if !ok {
			continue
		}
		val := values[i]
		// **This recurses.** A nested struct is not a heap type, so asking
		// IsHeapType about it answered no and the whole literal was declared
		// to borrow nothing — while emitRetainStructLitFields, which does
		// recurse, was never called to find out otherwise.
		//
		//	return Outer { inner: Inner { label: label }, n: 1 }
		//
		// took no reference to the caller's string, and the scope released it:
		// the returned Outer carried a freed label, and comparing it failed
		// against the value it was built from.
		if _, _, isLit := structAssignments(val); isLit && ast.IsStructType(ft) {
			if g.structLitBorrowsHeapField(ft, val) {
				return true
			}
			continue
		}
		if !g.borrowsHeapValue(val) {
			continue
		}
		// A heap field borrowed directly, or a nested struct copied from
		// somewhere that still owns its fields.
		if ast.IsHeapType(ft) || ast.IsHeapOptionalType(ft) || (ast.IsStructType(ft) && ast.NeedsRelease(ft)) {
			return true
		}
		if ast.IsInterfaceType(ft) && ast.IsInterfaceType(g.typeOfExpr(val)) {
			return true
		}
	}
	return false
}

// emitRetainPushedStructFields takes the array's own reference to the heap
// fields of a struct being copied into it.
//
// dex_array_struct_push is a memcpy and cannot retain what it copies — only
// the element type's cleanup function knows the layout — but the array's
// destructor runs that cleanup over every slot. So the reference has to be
// taken here, at the push, or the array and the struct's original owner each
// release the same strings and the second release is a double free.
//
// Which fields depends on where the struct came from, exactly as it does for a
// struct copied out of an array:
//
//   - a borrowed struct (a variable, an element, a field) is still owned by
//     whoever it came from, so every heap field needs a reference;
//   - a literal built on the spot needs one only for the fields initialised
//     from something borrowed;
//   - a struct an expression just produced — the result of a call — already
//     owns its fields and that ownership moves into the array. Retaining would
//     leave every field one reference above zero forever.
//
// target is the C lvalue holding the struct at the push site.
func (g *Generator) emitRetainPushedStructFields(out *strings.Builder, target string, elemType ast.Type, elem ast.Expr) {
	if !ast.NeedsRelease(elemType) {
		return
	}
	// A payload enum element is one pointer, not a struct with fields: the
	// array takes a reference to the box unless the element already minted one.
	// A function value is the same.
	if ast.IsPayloadEnumType(elemType) || ast.IsFuncType(elemType) {
		if g.borrowsHeapValue(elem) {
			out.WriteString(fmt.Sprintf("dex_retain(%s); ", target))
		}
		return
	}
	var retains strings.Builder
	if _, _, isLit := structAssignments(elem); isLit {
		g.emitRetainStructLitFields(&retains, "", target, elemType, elem)
	} else if g.borrowsHeapValue(elem) {
		g.emitRetainBorrowedStructFields(&retains, "", target, elemType)
	}
	if retains.Len() == 0 {
		return
	}
	out.WriteString(strings.ReplaceAll(strings.TrimRight(retains.String(), "\n"), "\n", " "))
	out.WriteString(" ")
}

// genStructArrayLitElem pushes one element of a struct-array literal, taking
// the array's reference to whatever heap fields it does not already own.
//
// The three struct-array literal sites — a let, a global let, and a literal in
// expression position — all go through here for the same reason the
// value-array sites go through genArrayLitElem: the one that did not caused
// `[unit]` to free the strings still held by `unit`.
func (g *Generator) genStructArrayLitElem(out *strings.Builder, arrVar string, elemType ast.Type, elem ast.Expr) {
	out.WriteString(fmt.Sprintf("{ %s _el = ", g.cType(elemType)))
	// An interface element is built from a struct here; the array owns the box
	// and its cleanup releases it. A value that is already an interface is
	// borrowed from whoever holds it, so the array takes its own reference.
	if ast.IsInterfaceType(elemType) {
		alreadyIface := ast.IsInterfaceType(g.typeOfExpr(elem))
		if alreadyIface {
			g.genExpr(out, elem)
			out.WriteString("; ")
			if g.borrowsHeapValue(elem) {
				out.WriteString("dex_retain(_el._obj); ")
			}
		} else {
			g.genInterfaceValue(out, elem, elemType)
			out.WriteString("; ")
		}
		out.WriteString(fmt.Sprintf("dex_array_struct_push(%s, &_el); }", arrVar))
		return
	}
	g.genExpr(out, elem)
	out.WriteString("; ")
	g.emitRetainPushedStructFields(out, "_el", elemType, elem)
	out.WriteString(fmt.Sprintf("dex_array_struct_push(%s, &_el); }", arrVar))
}
