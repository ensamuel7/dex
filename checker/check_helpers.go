package checker

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/resolve"
)

// nonNullWhen lists the variables a condition proves are not null when it
// evaluates to `outcome`. A plain `x != null` proves x when true and `x == null`
// when false; `&&` proves what both sides prove when it is true, `||` what both
// sides prove when it is false, and `!` swaps the two. It is what narrows an
// optional in an if's branches, after a guard clause, and on the right-hand
// side of `x != null && ...` or `x == null || ...`, which runs only when the
// left-hand side has already settled it.
//
// Every `&&` asks it about its left operand, so a long chain would re-walk
// itself at every link; answers are remembered per node to keep that linear.
func (c *Checker) nonNullWhen(cond ast.Expr, outcome bool) []string {
	key := nullFactKey{cond, outcome}
	if names, ok := c.nullFacts[key]; ok {
		return names
	}
	var names []string
	switch e := cond.(type) {
	case *ast.UnaryExpr:
		if e.Op == ast.UnaryNot {
			names = c.nonNullWhen(e.Operand, !outcome)
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case ast.BinAnd:
			if outcome {
				names = joinNames(c.nonNullWhen(e.Left, true), c.nonNullWhen(e.Right, true))
			}
		case ast.BinOr:
			if !outcome {
				names = joinNames(c.nonNullWhen(e.Left, false), c.nonNullWhen(e.Right, false))
			}
		case ast.BinEq, ast.BinNeq:
			if name, isNotNull := extractNullCheck(e); name != "" && isNotNull == outcome {
				names = []string{name}
			}
		}
	}
	if c.nullFacts == nil {
		c.nullFacts = make(map[nullFactKey][]string)
	}
	c.nullFacts[key] = names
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

// isNarrowedNullCheck: `x == null` or `x != null` where x was declared optional
// and is narrowed here. Narrowing redefines the name in the scope that holds
// it, often the declaring scope itself, so what it narrowed from is recorded
// separately, in narrowScopes.
func (c *Checker) isNarrowedNullCheck(e *ast.BinaryExpr) bool {
	name, _ := extractNullCheck(e)
	if name == "" {
		return false
	}
	now, ok := c.resolve(name)
	if !ok || ast.IsOptionalType(now) {
		return false
	}
	for i := len(c.narrowScopes) - 1; i >= 0; i-- {
		if from, ok := c.narrowScopes[i][name]; ok {
			return ast.OptionalInnerType(from) == now
		}
	}
	return false
}

// narrowAll narrows each named optional to its inner type in the current scope.
func (c *Checker) narrowAll(names []string) {
	for _, name := range names {
		if t, ok := c.resolve(name); ok && ast.IsOptionalType(t) {
			c.define(name, ast.OptionalInnerType(t))
			c.narrowScopes[len(c.narrowScopes)-1][name] = t
		}
	}
}

// extractNullCheck detects null comparison patterns in conditions.
// Returns (varName, isNotNull) where isNotNull=true means "x != null".
func extractNullCheck(cond ast.Expr) (string, bool) {
	binExpr, ok := cond.(*ast.BinaryExpr)
	if !ok {
		return "", false
	}
	if binExpr.Op != ast.BinEq && binExpr.Op != ast.BinNeq {
		return "", false
	}
	// Check x != null or x == null
	if ident, ok := binExpr.Left.(*ast.Ident); ok {
		if _, ok := binExpr.Right.(*ast.NullLit); ok {
			return ident.Name, binExpr.Op == ast.BinNeq
		}
	}
	// Check null != x or null == x
	if _, ok := binExpr.Left.(*ast.NullLit); ok {
		if ident, ok := binExpr.Right.(*ast.Ident); ok {
			return ident.Name, binExpr.Op == ast.BinNeq
		}
	}
	return "", false
}

func isValidFieldType(t ast.Type) bool {
	if ast.IsOptionalType(t) {
		return isValidFieldType(ast.OptionalInnerType(t))
	}
	if ast.IsRefType(t) {
		inner := ast.RefInnerType(t)
		return ast.IsStructType(inner) || ast.IsValueType(inner)
	}
	switch t {
	case ast.TypeInt, ast.TypeBool, ast.TypeString, ast.TypeLong, ast.TypeDouble, ast.TypeChar, ast.TypeMutex, ast.TypeJsonValue:
		return true
	default:
		return ast.IsStructType(t) || ast.IsEnumType(t) || ast.IsMapType(t) || ast.IsArrayType(t) || ast.IsInterfaceType(t) || ast.IsHandleType(t) || ast.IsFuncType(t) || ast.IsChanType(t)
	}
}

func widerNumericType(a, b ast.Type) ast.Type { return ast.WiderNumericType(a, b) }

func isNumericType(t ast.Type) bool {
	return t == ast.TypeChar || t == ast.TypeInt || t == ast.TypeLong || t == ast.TypeDouble
}

func isStringifiable(t ast.Type) bool {
	switch t {
	case ast.TypeInt, ast.TypeLong, ast.TypeDouble, ast.TypeBool, ast.TypeChar:
		return true
	}
	if ast.IsRefType(t) {
		return isStringifiable(ast.RefInnerType(t))
	}
	return ast.IsStructType(t) || ast.IsEnumType(t) || ast.IsArrayType(t)
}

func isPrimitiveType(t ast.Type) bool {
	return t == ast.TypeInt || t == ast.TypeBool || t == ast.TypeString ||
		t == ast.TypeChar || t == ast.TypeLong || t == ast.TypeDouble || ast.IsEnumType(t)
}

// isIntLiteral returns true if the expression is an integer literal.
func isIntLiteral(expr ast.Expr) bool {
	// A negated literal is still a literal. The parser spells -1 as a unary
	// minus over IntLit, so without seeing through it `let x: long = 1`
	// compiled and `let x: long = -1` did not — and the widening is about the
	// value being written down in the source, which negation does not change.
	// Only negation unwraps: anything else is a computed int, which
	// deliberately does not widen (see TestCannotAssignIntVarToLong).
	for {
		u, ok := expr.(*ast.UnaryExpr)
		if !ok || u.Op != ast.UnaryNeg {
			break
		}
		expr = u.Operand
	}
	_, ok := expr.(*ast.IntLit)
	return ok
}

// isCharLiteral returns true if the expression is a char literal.
func isCharLiteral(expr ast.Expr) bool {
	_, ok := expr.(*ast.CharLit)
	return ok
}

// validateAnnotations checks that annotations are valid and compatible with the type.
func validateAnnotations(annotations []string, typ ast.Type, name string) error {
	if len(annotations) == 0 {
		return nil
	}

	// A lint suppression carries no meaning for the compiler, so it is neither
	// part of the memory annotation set nor restricted to heap types. Lint
	// validates the rule it names.
	var directives []string
	for _, a := range annotations {
		if _, ok := ast.ParseAllowAnnotation(a); !ok {
			directives = append(directives, a)
		}
	}
	if len(directives) == 0 {
		return nil
	}
	annotations = directives

	// Validate each annotation is known
	validAnnotations := map[string]bool{
		ast.AnnotOwned:       true,
		ast.AnnotRegion:      true,
		ast.AnnotNoEscape:    true,
		ast.AnnotDebugCycles: true,
	}
	memAnnotCount := 0
	for _, a := range annotations {
		if !validAnnotations[a] {
			return fmt.Errorf("unknown annotation '#[%s]' on '%s'", a, name)
		}
		if a == ast.AnnotOwned || a == ast.AnnotRegion || a == ast.AnnotNoEscape {
			memAnnotCount++
		}
	}

	// Mutual exclusivity: only one of owned/region/noEscape
	if memAnnotCount > 1 {
		return fmt.Errorf("annotations #[owned], #[region], and #[noEscape] are mutually exclusive on '%s'", name)
	}

	// Annotations only on heap types
	if !ast.IsHeapType(typ) {
		return fmt.Errorf("annotations are only allowed on heap types (string, arrays, channels), got %s on '%s'", typeName(typ), name)
	}

	return nil
}

// canAssign checks if an expression of exprType can be assigned to a target of targetType,
// allowing implicit widening of int literals to long/double and float literals to double.
func canAssign(targetType, exprType ast.Type, expr ast.Expr) bool {
	if exprType == targetType {
		return true
	}
	// null -> any optional type
	if exprType == ast.TypeNull && ast.IsOptionalType(targetType) {
		return true
	}
	// T -> T? (wrapping non-optional into optional)
	if ast.IsOptionalType(targetType) {
		inner := ast.OptionalInnerType(targetType)
		if exprType == inner {
			return true
		}
		// Allow widening into optional (e.g. int literal -> long?)
		if canAssign(inner, exprType, expr) {
			return true
		}
	}
	// int literal -> long or double
	if isIntLiteral(expr) && (targetType == ast.TypeLong || targetType == ast.TypeDouble) {
		return true
	}
	// char literal -> int, long, or double
	if isCharLiteral(expr) && (targetType == ast.TypeInt || targetType == ast.TypeLong || targetType == ast.TypeDouble) {
		return true
	}
	// weak<T> accepts T (wrapping a strong ref into a weak ref)
	if ast.IsWeakType(targetType) && exprType == ast.WeakInnerType(targetType) {
		return true
	}
	// T -> &T (implicit address-of: pass struct value to ref param)
	if ast.IsRefType(targetType) && exprType == ast.RefInnerType(targetType) {
		return true
	}
	// struct -> interface (structural typing)
	if ast.IsInterfaceType(targetType) && ast.IsStructType(exprType) {
		return structSatisfiesInterface(exprType, targetType)
	}
	// float literal -> double (already types as double, but keep for clarity)
	return false
}

// structSatisfiesInterface checks if a struct type has all methods required by an interface.
func structSatisfiesInterface(structType, ifaceType ast.Type) bool {
	ifaceDef := ast.GetInterfaceDef(ifaceType)
	if ifaceDef == nil {
		return false
	}
	structDef := ast.GetStructDef(structType)
	if structDef == nil {
		return false
	}
	// Need access to the checker's structMethods map, but this is a standalone function.
	// For now, check against the global method registry.
	// This will be called from canAssign which doesn't have checker context.
	// We need a different approach — store method info in the AST.
	// For the initial implementation, we'll check methods on the struct definition directly.
	for _, im := range ifaceDef.Methods {
		found := false
		for _, sm := range structDef.Methods {
			if sm.Name == im.Name {
				// Check param types match
				if len(sm.Params) != len(im.Params) {
					return false
				}
				for i, pt := range im.Params {
					if sm.Params[i].Type != pt {
						return false
					}
				}
				if sm.ReturnType != im.ReturnType {
					return false
				}
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// resolveNamedArgs reorders named arguments to match parameter order.
// After this, ArgNames is cleared and Args is in positional order.
func (c *Checker) resolveNamedArgs(e *ast.CallExpr, sig funcSig) error {
	if len(sig.ParamNames) == 0 {
		return c.errAt(e.Pos, "named arguments used but function has no parameter names")
	}

	newArgs := make([]ast.Expr, len(sig.Params))
	used := make([]bool, len(sig.Params))

	// First: place positional args (those with empty name)
	posIdx := 0
	for i, name := range e.ArgNames {
		if name == "" {
			if posIdx >= len(sig.Params) {
				return c.errAt(e.Pos, "too many positional arguments")
			}
			newArgs[posIdx] = e.Args[i]
			used[posIdx] = true
			posIdx++
		}
	}

	// Second: place named args
	for i, name := range e.ArgNames {
		if name == "" {
			continue
		}
		found := false
		for j, paramName := range sig.ParamNames {
			if paramName == name {
				if used[j] {
					return c.errAt(e.Pos, "duplicate argument for parameter '%s'", name)
				}
				newArgs[j] = e.Args[i]
				used[j] = true
				found = true
				break
			}
		}
		if !found {
			return c.errAt(e.Pos, "unknown parameter name '%s'", name)
		}
	}

	// Fill in defaults for unused params
	for i, isUsed := range used {
		if !isUsed {
			if sig.DefaultValues[i] != nil {
				if err := c.checkDefaultNotShadowed(e, sig, i); err != nil {
					return err
				}
				newArgs[i] = sig.DefaultValues[i]
			} else {
				return c.errAt(e.Pos, "missing argument for required parameter '%s'", sig.ParamNames[i])
			}
		}
	}

	e.Args = newArgs
	e.ArgNames = nil
	return nil
}

func (c *Checker) bindArgs(e *ast.CallExpr, sig funcSig) error {
	if len(e.ArgNames) > 0 {
		if err := c.resolveNamedArgs(e, sig); err != nil {
			return err
		}
	}
	if len(e.Args) < len(sig.Params) {
		return c.fillDefaultArgs(e, sig)
	}
	return nil
}

// fillDefaultArgs appends default values for missing trailing arguments.
func (c *Checker) fillDefaultArgs(e *ast.CallExpr, sig funcSig) error {
	for i := len(e.Args); i < len(sig.Params); i++ {
		if i < len(sig.DefaultValues) && sig.DefaultValues[i] != nil {
			if err := c.checkDefaultNotShadowed(e, sig, i); err != nil {
				return err
			}
			e.Args = append(e.Args, sig.DefaultValues[i])
		} else {
			return c.errAt(e.Pos, "missing argument for required parameter '%s'", sig.ParamNames[i])
		}
	}
	return nil
}

// checkDefaultNotShadowed refuses a default that a local at the call would
// capture. A default is pasted into the call and means what it meant at the top
// level where it was written; a local of the same name at the call would read
// instead, and the generated C would agree with it, since a main program's
// global is emitted under its own name. So `const WAIT = 30000`, `fn wait(ms:
// int = WAIT)`, and a caller with `let WAIT = -1` quietly waited -1 milliseconds.
// A module's default cannot be caught this way: its names are prefixed.
//
// Only a name read as a value is at risk. A function the default calls is safe
// already: RenameCCollisions renames a function a local shadows, and the call
// with it, so refusing one would refuse a program that works.
func (c *Checker) checkDefaultNotShadowed(e *ast.CallExpr, sig funcSig, i int) error {
	def := sig.DefaultValues[i]
	read := map[string]bool{}
	resolve.VisitExpr(def, func(x ast.Expr) {
		if id, ok := x.(*ast.Ident); ok {
			read[id.Name] = true
		}
	})
	var names []string
	for name := range resolve.FreeNames([]ast.Stmt{&ast.ExprStmt{Expr: def}}) {
		if read[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		for depth := len(c.scopes); depth >= 1; depth-- {
			local := false
			if depth == len(c.scopes) {
				// The let being declared: its C variable is in scope in its own
				// initialiser, uninitialised.
				local = len(c.scopes) > 1 && slices.Contains(c.declaring, name)
			} else {
				_, local = c.scopes[depth][name]
			}
			if local {
				param := fmt.Sprintf("parameter %d", i+1)
				if i < len(sig.ParamNames) {
					param = "'" + sig.ParamNames[i] + "'"
				}
				return c.errAt(e.Pos, "the default for %s of %s() names '%s', which a local here shadows: the default means the top-level '%s', but here it would read the local. Rename the local, or pass %s",
					param, e.Name, name, name, param)
			}
		}
	}
	return nil
}

// collectReferencedVars walks statements and expressions to collect all referenced
// variable names, distinguishing between locally-defined and externally-referenced.
func collectReferencedVars(stmts []ast.Stmt, used, defined map[string]bool) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.LetStmt:
			collectReferencedVarsExpr(s.Value, used)
			defined[s.Name] = true
		case *ast.ExprStmt:
			collectReferencedVarsExpr(s.Expr, used)
		case *ast.ReturnStmt:
			if s.Value != nil {
				collectReferencedVarsExpr(s.Value, used)
			}
		case *ast.AssignStmt:
			collectReferencedVarsExpr(s.Value, used)
			used[s.Name] = true
		case *ast.IfStmt:
			collectReferencedVarsExpr(s.Cond, used)
			collectReferencedVars(s.Then, used, defined)
			collectReferencedVars(s.Else, used, defined)
		case *ast.WhileStmt:
			collectReferencedVarsExpr(s.Cond, used)
			collectReferencedVars(s.Body, used, defined)
		case *ast.ForStmt:
			collectReferencedVars([]ast.Stmt{s.Init}, used, defined)
			collectReferencedVarsExpr(s.Cond, used)
			collectReferencedVars([]ast.Stmt{s.Post}, used, defined)
			collectReferencedVars(s.Body, used, defined)
		case *ast.ForeachStmt:
			collectReferencedVarsExpr(s.Iterable, used)
			defined[s.ValueVar] = true
			if s.IndexVar != "" {
				defined[s.IndexVar] = true
			}
			collectReferencedVars(s.Body, used, defined)
		case *ast.BlockStmt:
			collectReferencedVars(s.Stmts, used, defined)
		case *ast.SendStmt:
			if s.Target != nil {
				collectReferencedVarsExpr(s.Target, used)
			}
			collectReferencedVarsExpr(s.Value, used)
		case *ast.IncrementStmt:
			used[s.Name] = true
		case *ast.DecrementStmt:
			used[s.Name] = true
		case *ast.CompoundAssignStmt:
			used[s.Name] = true
			collectReferencedVarsExpr(s.Value, used)
		case *ast.IndexAssignStmt:
			collectReferencedVarsExpr(s.Array, used)
			collectReferencedVarsExpr(s.Index, used)
			collectReferencedVarsExpr(s.Value, used)
		case *ast.FieldAssignStmt:
			collectReferencedVarsExpr(s.Object, used)
			collectReferencedVarsExpr(s.Value, used)
		case *ast.DestructureLetStmt:
			collectReferencedVarsExpr(s.Value, used)
			for _, name := range s.Names {
				defined[name] = true
			}
		case *ast.DeferStmt:
			collectReferencedVarsExpr(s.Expr, used)
		case *ast.ThrowStmt:
			collectReferencedVarsExpr(s.Value, used)
		case *ast.TryCatchStmt:
			collectReferencedVars(s.Body, used, defined)
			for _, clause := range s.Catches {
				defined[clause.VarName] = true
				collectReferencedVars(clause.Body, used, defined)
			}
			if s.FinallyBody != nil {
				collectReferencedVars(s.FinallyBody, used, defined)
			}
		case *ast.SwitchStmt:
			collectReferencedVarsExpr(s.Tag, used)
			for _, sc := range s.Cases {
				collectReferencedVars(sc.Body, used, defined)
			}
			if s.Default != nil {
				collectReferencedVars(s.Default, used, defined)
			}
		}
	}
}

func collectReferencedVarsExpr(expr ast.Expr, used map[string]bool) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *ast.Ident:
		used[e.Name] = true
	case *ast.BinaryExpr:
		collectReferencedVarsExpr(e.Left, used)
		collectReferencedVarsExpr(e.Right, used)
	case *ast.UnaryExpr:
		collectReferencedVarsExpr(e.Operand, used)
	case *ast.CallExpr:
		for _, arg := range e.Args {
			collectReferencedVarsExpr(arg, used)
		}
	case *ast.IndexExpr:
		collectReferencedVarsExpr(e.Array, used)
		collectReferencedVarsExpr(e.Index, used)
	case *ast.SliceExpr:
		collectReferencedVarsExpr(e.Array, used)
		if e.Start != nil {
			collectReferencedVarsExpr(e.Start, used)
		}
		if e.End != nil {
			collectReferencedVarsExpr(e.End, used)
		}
	case *ast.FieldAccessExpr:
		collectReferencedVarsExpr(e.Object, used)
	case *ast.ArrayLitExpr:
		for _, elem := range e.Elems {
			collectReferencedVarsExpr(elem, used)
		}
	case *ast.StructLitExpr:
		for _, v := range e.FieldValues {
			collectReferencedVarsExpr(v, used)
		}
	case *ast.SpawnExpr:
		if e.Body != nil {
			innerDefined := make(map[string]bool)
			collectReferencedVars(e.Body, used, innerDefined)
		}
		if e.Call != nil {
			collectReferencedVarsExpr(e.Call, used)
		}
	case *ast.ReceiveExpr:
		collectReferencedVarsExpr(e.Source, used)
		if e.Timeout != nil {
			collectReferencedVarsExpr(e.Timeout, used)
		}
	case *ast.StringInterpExpr:
		for _, part := range e.Parts {
			collectReferencedVarsExpr(part, used)
		}
	case *ast.MatchExpr:
		collectReferencedVarsExpr(e.Tag, used)
		for _, arm := range e.Arms {
			for _, pat := range arm.Patterns {
				collectReferencedVarsExpr(pat, used)
			}
			collectReferencedVarsExpr(arm.Body, used)
		}
	case *ast.LambdaExpr:
		innerDefined := make(map[string]bool)
		for _, p := range e.Params {
			innerDefined[p.Name] = true
		}
		collectReferencedVars(e.Body, used, innerDefined)
	}
}

func typeName(t ast.Type) string {
	return ast.DisplayType(t)
}

// alwaysExits reports whether a statement list unconditionally leaves the
// enclosing block, so that code after it is only reachable when the branch was
// not taken. Used to narrow optionals after a guard clause.
func alwaysExits(stmts []ast.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch last := stmts[len(stmts)-1].(type) {
	case *ast.ReturnStmt, *ast.ThrowStmt, *ast.BreakStmt, *ast.ContinueStmt:
		return true
	case *ast.IfStmt:
		// Both arms must exit for the whole statement to.
		return last.Else != nil && alwaysExits(last.Then) && alwaysExits(last.Else)
	}
	return ast.IsNeverCall(stmts[len(stmts)-1])
}

// endsControl reports whether control can never run off the end of a
// statement list: what a function declared never has to show of its body. A
// return counts so that one is reported once, at the return itself.
func endsControl(stmts []ast.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch last := stmts[len(stmts)-1].(type) {
	case *ast.ReturnStmt, *ast.ThrowStmt:
		return true
	case *ast.ExprStmt:
		return ast.IsNeverCall(last)
	case *ast.BlockStmt:
		return endsControl(last.Stmts)
	case *ast.IfStmt:
		return len(last.Else) > 0 && endsControl(last.Then) && endsControl(last.Else)
	case *ast.TryCatchStmt:
		if !endsControl(last.Body) {
			return false
		}
		for i := range last.Catches {
			if !endsControl(last.Catches[i].Body) {
				return false
			}
		}
		return true
	case *ast.SwitchStmt:
		if len(last.Default) == 0 || !endsControl(last.Default) {
			return false
		}
		for i := range last.Cases {
			if !endsControl(last.Cases[i].Body) {
				return false
			}
		}
		return true
	case *ast.WhileStmt:
		return isTrueLit(last.Cond) && !breaksOut(last.Body)
	case *ast.ForStmt:
		return isTrueLit(last.Cond) && !breaksOut(last.Body)
	}
	return false
}

func isTrueLit(e ast.Expr) bool {
	b, ok := e.(*ast.BoolLit)
	return ok && b.Value
}

// breaksOut reports whether a loop body holds a break that leaves the loop:
// one not inside a nested loop, which would be that loop's own.
func breaksOut(stmts []ast.Stmt) bool {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.BreakStmt:
			return true
		case *ast.BlockStmt:
			if breaksOut(s.Stmts) {
				return true
			}
		case *ast.IfStmt:
			if breaksOut(s.Then) || breaksOut(s.Else) {
				return true
			}
		case *ast.TryCatchStmt:
			if breaksOut(s.Body) || breaksOut(s.FinallyBody) {
				return true
			}
			for i := range s.Catches {
				if breaksOut(s.Catches[i].Body) {
					return true
				}
			}
		case *ast.SwitchStmt:
			if breaksOut(s.Default) {
				return true
			}
			for i := range s.Cases {
				if breaksOut(s.Cases[i].Body) {
					return true
				}
			}
		}
	}
	return false
}

// isJsonEncodable reports whether a value of type t can appear inside a
// json.Value literal. Everything with a JSON representation qualifies; channels,
// functions, mutexes and the like do not.
func isJsonEncodable(t ast.Type) bool {
	switch t {
	case ast.TypeInt, ast.TypeLong, ast.TypeDouble, ast.TypeBool,
		ast.TypeString, ast.TypeChar, ast.TypeJsonValue:
		return true
	case ast.TypeNull:
		// JSON has a null, so a null literal is a legitimate value here even
		// though it needs an optional type everywhere else in the language.
		return true
	}
	if ast.IsStructType(t) || ast.IsArrayType(t) || ast.IsStructArrayType(t) {
		return true
	}
	if ast.IsMapType(t) {
		return ast.MapKeyType(t) == ast.TypeString
	}
	if ast.IsOptionalType(t) {
		inner := ast.OptionalInnerType(t)
		return inner != ast.TypeJsonValue && !ast.IsOptionalType(inner) && isJsonEncodable(inner)
	}
	return false
}

// markJsonValue records that a literal is being built as part of a json.Value,
// recursing so that nested literals are marked too. This is what lets
// `[4, id, {}]` treat its `{}` as an empty JSON object rather than a map, and
// what allows the outer array's elements to have differing types.
//
// Only literal nodes need marking: any other expression already has a type, and
// the runtime converts it at the point of construction.
func (c *Checker) markJsonValue(e ast.Expr) error {
	switch lit := e.(type) {
	case *ast.ArrayLitExpr:
		if lit.AsJsonValue {
			return nil
		}
		lit.AsJsonValue = true
		for _, elem := range lit.Elems {
			if err := c.markJsonValue(elem); err != nil {
				return err
			}
		}
	case *ast.MapLitExpr:
		lit.AsJsonValue = true
	case *ast.ObjectLitExpr:
		for _, v := range lit.Values {
			if err := c.markJsonValue(v); err != nil {
				return err
			}
		}
	}
	return nil
}

// jsonValueMethods is the full method surface of json.Value. Accessors are
// spelled asX rather than x because int, string, bool, long and double are
// keywords and could not follow a dot.
var jsonValueMethods = map[string]ast.Type{
	"len":      ast.TypeInt,
	"asInt":    ast.TypeInt,
	"asLong":   ast.TypeLong,
	"asDouble": ast.TypeDouble,
	"asString": ast.TypeString,
	"asBool":   ast.TypeBool,
	"isNull":   ast.TypeBool,
	"isBool":   ast.TypeBool,
	"isNumber": ast.TypeBool,
	"isString": ast.TypeBool,
	"isArray":  ast.TypeBool,
	"isObject": ast.TypeBool,
	"keys":     ast.TypeArrayString,
}

// checkJsonValueMethod type-checks a method call on a json.Value.
func (c *Checker) checkJsonValueMethod(method string, args []ast.Expr, pos ast.Pos) (ast.Type, error) {
	if method == "has" {
		if len(args) != 1 {
			return 0, c.errAt(pos, "json.Value.has() takes exactly 1 argument, got %d", len(args))
		}
		argType, err := c.checkExpr(args[0])
		if err != nil {
			return 0, err
		}
		if argType != ast.TypeString {
			return 0, c.errAt(pos, "json.Value.has() argument must be string, got %s", typeName(argType))
		}
		return ast.TypeBool, nil
	}
	ret, ok := jsonValueMethods[method]
	if !ok {
		return 0, c.errAt(pos, "json.Value has no method '%s'", method)
	}
	if len(args) != 0 {
		return 0, c.errAt(pos, "json.Value.%s() takes no arguments, got %d", method, len(args))
	}
	return ret, nil
}

// applyTargetType gives a literal that carries no type of its own the type it is
// being assigned to. `{}` is an empty map or an empty JSON object depending on
// the target, and `[]` needs its element type from somewhere; without this they
// can only appear on the right of an annotated `let`.
func (c *Checker) applyTargetType(expr ast.Expr, target ast.Type) error {
	// Calls whose return type comes from context — db.col reading a column,
	// json.decode choosing a shape — take it from the field just as they would
	// from a `let` annotation.
	if call, ok := expr.(*ast.CallExpr); ok {
		if call.Module == "db" && call.Name == "col" {
			call.ResolvedType = target
			return nil
		}
		if call.Module == "json" && call.Name == "decode" {
			call.ResolvedType = target
			return nil
		}
	}
	if ast.IsOptionalType(target) {
		target = ast.OptionalInnerType(target)
	}
	switch lit := expr.(type) {
	case *ast.MapLitExpr:
		if target == ast.TypeJsonValue {
			return c.markJsonValue(lit)
		}
		if ast.IsMapType(target) {
			lit.MapType = target
		}
	case *ast.ArrayLitExpr:
		if target == ast.TypeJsonValue {
			return c.markJsonValue(lit)
		}
		if ast.IsArrayType(target) || ast.IsStructArrayType(target) {
			lit.ElemType = ast.ElementType(target)
			lit.Targeted = true
		}
	case *ast.ObjectLitExpr:
		return c.markJsonValue(lit)
	}
	return nil
}

// typeEmptyLiteral gives an empty `[]` or `{}` the type of the position it is in:
// a parameter, a constructor argument, an enum payload, an assignment's target.
// Nothing else is touched, so an expression that has a type of its own is checked
// exactly as it would be. A target that cannot hold the literal leaves it untyped,
// and checking it reports that it cannot be inferred.
func (c *Checker) typeEmptyLiteral(expr ast.Expr, target ast.Type) error {
	// Any literal, not only an empty one, becomes JSON where a json.Value is
	// wanted: `ok([{ id: 1 }])` is an array of objects, not an array of json.Value.
	if target == ast.TypeJsonValue {
		return c.markJsonValue(expr)
	}
	switch lit := expr.(type) {
	case *ast.MapLitExpr:
		return c.applyTargetType(lit, target)
	case *ast.ArrayLitExpr:
		if len(lit.Elems) == 0 {
			return c.applyTargetType(lit, target)
		}
	}
	return nil
}

// cReservedWords are C keywords and runtime-reserved prefixes that a Dex
// identifier cannot currently use. Dex compiles to C and emits user identifiers
// verbatim, so a collision produces a C syntax error pointing at generated code
// the author never wrote. Catching it here reports the real problem instead.
var cReservedWords = map[string]bool{
	"auto": true, "break": true, "case": true, "char": true, "const": true,
	"continue": true, "default": true, "do": true, "double": true, "else": true,
	"enum": true, "extern": true, "float": true, "for": true, "goto": true,
	"if": true, "inline": true, "int": true, "long": true, "register": true,
	"restrict": true, "return": true, "short": true, "signed": true,
	"sizeof": true, "static": true, "struct": true, "switch": true,
	"typedef": true, "union": true, "unsigned": true, "void": true,
	"volatile": true, "while": true, "bool": true, "complex": true,
	"imaginary": true, "asm": true, "typeof": true,
	// Names the generated program defines for itself.
	"main": true, "printf": true, "malloc": true, "free": true, "realloc": true,
	"calloc": true, "strlen": true, "strcmp": true, "memcpy": true, "NULL": true,
}

// checkIdentifierName rejects a declared name that would collide with C.
func (c *Checker) checkIdentifierName(name string, kind string, pos ast.Pos) error {
	if strings.HasPrefix(name, "dex_") || strings.HasPrefix(name, "Dex_") {
		return c.errAt(pos, "%s name '%s' is reserved: names beginning with 'dex_' or 'Dex_' belong to the runtime", kind, name)
	}
	if cReservedWords[name] {
		return c.errAt(pos, "%s name '%s' is reserved and cannot be used as an identifier", kind, name)
	}
	return nil
}

// adaptsInArith reports whether a literal operand of type from may take the
// other operand's type in an arithmetic expression. Only a literal adapts; a
// variable or a computed value never does.
func adaptsInArith(expr ast.Expr, from, to ast.Type) bool {
	if from == to {
		return true
	}
	if !isIntLiteral(expr) && !isCharLiteral(expr) {
		return false
	}
	return canAssign(to, from, expr)
}

func binOpSymbol(op ast.BinOp) string {
	switch op {
	case ast.BinAdd:
		return "+"
	case ast.BinSub:
		return "-"
	case ast.BinMul:
		return "*"
	case ast.BinDiv:
		return "/"
	case ast.BinMod:
		return "%"
	}
	return "?"
}

func numConversionFor(t ast.Type) string {
	switch t {
	case ast.TypeDouble:
		return "num.toDouble"
	case ast.TypeLong:
		return "num.toLong"
	case ast.TypeChar:
		return "num.toChar"
	}
	return "num.toInt"
}

// arithResultType types a numeric binary expression. Operands of the same type
// need nothing; differing types are an error unless one side is a literal that
// adapts to the other, because a variable never converts on its own.
func (c *Checker) arithResultType(e *ast.BinaryExpr, leftType, rightType ast.Type) (ast.Type, error) {
	if leftType == rightType {
		return leftType, nil
	}
	if adaptsInArith(e.Left, leftType, rightType) {
		e.LeftType, e.RightType, e.HasMixedTypes = leftType, rightType, true
		return rightType, nil
	}
	if adaptsInArith(e.Right, rightType, leftType) {
		e.LeftType, e.RightType, e.HasMixedTypes = leftType, rightType, true
		return leftType, nil
	}
	wider := widerNumericType(leftType, rightType)
	narrow := "the left"
	if leftType == wider {
		narrow = "the right"
	}
	return 0, c.errAt(e.Pos,
		"cannot apply '%s' to %s and %s: a number never widens on its own — convert %s operand with %s(...)",
		binOpSymbol(e.Op), typeName(leftType), typeName(rightType), narrow, numConversionFor(wider))
}
