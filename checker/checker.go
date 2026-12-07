package checker

import (
	"fmt"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/stdlib"
)

type funcSig struct {
	Params        []ast.Type
	ParamNames    []string
	DefaultValues []ast.Expr // parallel to Params; nil = no default
	ReturnType    ast.Type
	IsPrivate     bool
}

type Checker struct {
	nullFacts map[nullFactKey][]string // nonNullWhen's answers, per condition node
	// Per scope: what each name narrowed there was declared as (narrowAll).
	narrowScopes []map[string]ast.Type
	scopes       []map[string]ast.Type
	constScopes  []map[string]bool
	// By-value struct parameters of the function being checked. A reflect
	// setter refuses to write through one: it is a copy sharing the caller's
	// heap pointers, so writing a string field releases a reference the caller
	// still holds. Keyed by name, valued by type so the error can name &Struct.
	valueParams      map[string]ast.Type
	annotationScopes []map[string][]string // per-variable annotation tracking
	funcs            map[string]funcSig
	imports          map[string]*stdlib.Module
	userModules      map[string]bool
	forwards         map[string]string // module identity -> flat name of its `forward` function
	loopDepth        int
	// stmtCall is the expression of the statement being checked, the one
	// position a call to a never function may stand in (checkExpr).
	stmtCall ast.Expr
	// currentFn names the function whose body is being checked.
	currentFn string
	errors    []error
	warnings  []error
	maxErrors int

	structMethods      map[string]map[string]funcSig // structName -> methodName -> sig
	structConstructors map[string][]ast.Type         // structName -> constructor param types
	structModule       map[string]string             // structName -> moduleName (for cross-module structs)

	// Generic function templates, the parser that can realise one, and the
	// instantiations already built. All three are nil for a program with no
	// generics, which is what makes the generic path free for everything else.
	genericFuncs map[string]*ast.GenericDecl
	instantiator Instantiator
	instantiated map[string]bool
	// Functions and structs produced by instantiation during body checking.
	// They are drained into the program so the second pass reaches them and
	// codegen emits them.
	pending        []ast.Function
	pendingStructs []ast.StructDef
	// declaring is the names the let being checked declares, which its value
	// cannot read yet: see checkDefaultNotShadowed.
	declaring []string
}

// addError records a checker error.
func (c *Checker) addError(err error) {
	c.errors = append(c.errors, err)
}

// addWarning records a non-fatal diagnostic. Warnings never block compilation;
// they are surfaced by the CLI and as editor diagnostics.
func (c *Checker) addWarning(err error) {
	c.warnings = append(c.warnings, err)
}

// Warnings returns the non-fatal diagnostics gathered during checking.
func (c *Checker) Warnings() []error {
	return c.warnings
}

func New() *Checker {
	return &Checker{
		funcs:              make(map[string]funcSig),
		imports:            make(map[string]*stdlib.Module),
		userModules:        make(map[string]bool),
		forwards:           make(map[string]string),
		structMethods:      make(map[string]map[string]funcSig),
		structConstructors: make(map[string][]ast.Type),
		structModule:       make(map[string]string),
		maxErrors:          20,
	}
}

// errAt formats an error with position information when available.
func (c *Checker) errAt(pos ast.Pos, format string, args ...interface{}) error {
	if pos.Line > 0 {
		if pos.File != "" {
			return fmt.Errorf("%s:%d:%d: "+format, append([]interface{}{pos.File, pos.Line, pos.Col}, args...)...)
		}
		return fmt.Errorf("%d:%d: "+format, append([]interface{}{pos.Line, pos.Col}, args...)...)
	}
	return fmt.Errorf(format, args...)
}

func (c *Checker) Check(program *ast.Program) []error {
	// Populate user modules set
	for _, modName := range program.UserModules {
		c.userModules[modName] = true
	}

	// Validate imports (only stdlib imports remain after user module resolution)
	for _, imp := range program.Imports {
		mod := stdlib.Lookup(imp.Path)
		if mod == nil {
			c.addError(fmt.Errorf("unknown import '%s'", imp.Path))
			continue
		}
		key := imp.Path
		if imp.Alias != "" {
			key = imp.Alias
		}
		c.imports[key] = mod
	}

	// An external module needs no import: the block itself is the declaration,
	// so it goes straight into the same map a stdlib import lands in and every
	// qualified-call path downstream is unchanged.
	c.checkExternals(program)
	for i := range program.Externals {
		c.imports[program.Externals[i].Name] = stdlib.FromExternal(program.Externals[i])
	}

	// Validate struct definitions
	seen := map[string]bool{}
	for _, sd := range program.Structs {
		if seen[sd.Name] {
			c.addError(fmt.Errorf("duplicate struct type '%s'", ast.DisplayStructName(sd.Name)))
			continue
		}
		seen[sd.Name] = true
		fieldNames := map[string]bool{}
		for _, f := range sd.Fields {
			if fieldNames[f.Name] {
				c.addError(c.errAt(sd.Pos, "duplicate field '%s' in struct '%s'", f.Name, ast.DisplayStructName(sd.Name)))
				continue
			}
			fieldNames[f.Name] = true
			if !isValidFieldType(f.Type) {
				c.addError(c.errAt(sd.Pos, "invalid type for field '%s' in struct '%s'", f.Name, ast.DisplayStructName(sd.Name)))
			}
		}
	}

	// Validate enum definitions
	for _, ed := range program.Enums {
		if seen[ed.Name] {
			c.addError(fmt.Errorf("duplicate type name '%s'", ed.Name))
			continue
		}
		seen[ed.Name] = true
		variantNames := map[string]bool{}
		for _, v := range ed.Variants {
			if variantNames[v] {
				c.addError(fmt.Errorf("duplicate variant '%s' in enum '%s'", v, ed.Name))
				continue
			}
			variantNames[v] = true
		}
	}

	// Register struct methods and constructor params
	for _, sd := range program.Structs {
		// Tag syntax only: what a key means belongs to whichever library reads
		// it, but a malformed pair makes a key invisible and is worth catching
		// here rather than at the far end.
		for _, f := range sd.Fields {
			if err := validateFieldTag(sd.Name, f.Name, f.Tag); err != nil {
				c.addError(err)
			}
		}
		if len(sd.ConstructorParams) > 0 {
			var paramTypes []ast.Type
			for _, cp := range sd.ConstructorParams {
				paramTypes = append(paramTypes, cp.Type)
			}
			c.structConstructors[sd.Name] = paramTypes
		}
		if len(sd.Methods) > 0 {
			methods := make(map[string]funcSig)
			for _, m := range sd.Methods {
				var mParamTypes []ast.Type
				var mParamNames []string
				var mDefaults []ast.Expr
				for _, p := range m.Params {
					mParamTypes = append(mParamTypes, p.Type)
					mParamNames = append(mParamNames, p.Name)
					mDefaults = append(mDefaults, p.DefaultValue)
				}
				methods[m.Name] = funcSig{Params: mParamTypes, ParamNames: mParamNames, DefaultValues: mDefaults, ReturnType: m.ReturnType, IsPrivate: m.IsPrivate}
			}
			c.structMethods[sd.Name] = methods
		}

	}

	// Register built-in Exception constructor
	c.structConstructors["Exception"] = []ast.Type{ast.TypeString}

	// Populate struct module mapping from program
	for sName, modName := range program.StructModule {
		c.structModule[sName] = modName
	}

	// Register interface types
	for _, ifaceDef := range program.Interfaces {
		ast.RegisterInterfaceType(ifaceDef)
	}

	// First pass: register all function signatures
	for _, fn := range program.Functions {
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

	c.checkForwards(program.Forwards)

	// Check module-level let/const declarations in a global scope
	c.pushScope()

	for i := range program.GlobalLets {
		if err := c.checkStmt(&program.GlobalLets[i], ast.TypeVoid); err != nil {
			c.addError(err)
		}
	}

	// Second pass: check function bodies (global scope remains so functions can
	// resolve globals).
	//
	// Indexed rather than ranged: checking a body can instantiate a generic,
	// which appends to program.Functions, and a range would have captured the
	// slice before that. The appended function is reached by this same loop and
	// checked like any other, including one instantiated by an instantiation.
	for i := 0; i < len(program.Functions); i++ {
		fn := program.Functions[i]
		c.rejectTypeParams(fn)
		if err := c.checkThrowsDeclaration(fn); err != nil {
			c.addError(err)
		}

		c.pushScope()

		c.valueParams = make(map[string]ast.Type, len(fn.Params))
		for _, p := range fn.Params {
			c.define(p.Name, p.Type)
			if ast.IsStructType(p.Type) && !ast.IsArrayType(p.Type) {
				c.valueParams[p.Name] = p.Type
			}
		}

		c.currentFn = fn.Name
		bodyOK := true
		for _, stmt := range fn.Body {
			if err := c.checkStmt(stmt, fn.ReturnType); err != nil {
				c.addError(err)
				bodyOK = false
				break // stop checking this function, but continue to next
			}
		}
		if bodyOK && fn.ReturnType == ast.TypeNever && !endsControl(fn.Body) {
			line := fn.Pos.Line
			if len(fn.Body) > 0 {
				line = ast.StmtPos(fn.Body[len(fn.Body)-1]).Line
			}
			c.addError(c.errAt(fn.Pos, "'%s' is declared never but can return at line %d: every path must end in a throw, a call to a never function, or a loop that does not end", fn.Name, line))
		}

		c.popScope()

		// Drained after the body rather than inside it: appending to
		// program.Functions while checkStmt walks the same program is the kind
		// of aliasing that is fine here only because the loop is indexed.
		c.drainPending(program)

		if len(c.errors) >= c.maxErrors {
			break
		}
	}

	c.popScope() // pop global scope

	return c.errors
}

// drainPending moves instantiated functions and structs into the program.
func (c *Checker) drainPending(program *ast.Program) {
	if len(c.pending) > 0 {
		// Instantiated names are mangled from their template and type
		// arguments, so a name already in the program is the same
		// instantiation made a second time: the methods of a struct the
		// comment below describes arrive with it.
		have := make(map[string]bool, len(program.Functions))
		for _, fn := range program.Functions {
			have[fn.Name] = true
		}
		for _, fn := range c.pending {
			if have[fn.Name] {
				continue
			}
			have[fn.Name] = true
			program.Functions = append(program.Functions, fn)
		}
		c.pending = nil
	}
	if len(c.pendingStructs) > 0 {
		// An instantiation can already be in the program: query.Query<user.User>
		// is built by the file that names it in a signature, and again when
		// the query module's generic table<T>() is instantiated with user.User,
		// because each parser keeps its own set of the structs it built. One
		// definition is the type; a second would emit its cleanup twice.
		have := make(map[string]bool, len(program.Structs))
		for _, sd := range program.Structs {
			have[sd.Name] = true
		}
		for _, sd := range c.pendingStructs {
			if have[sd.Name] {
				continue
			}
			have[sd.Name] = true
			program.Structs = append(program.Structs, sd)
		}
		c.pendingStructs = nil
	}
}

// checkThrowsDeclaration validates the types named after `throws`. The
// declaration is a promise to callers, so a name in it has to mean something —
// lint compares it against what the body actually throws.
func (c *Checker) checkThrowsDeclaration(fn ast.Function) error {
	seen := make(map[string]bool, len(fn.ThrowsTypes))
	for _, name := range fn.ThrowsTypes {
		t, ok := ast.LookupStructType(name)
		if !ok {
			return c.errAt(fn.Pos, "unknown type '%s' in the throws declaration of '%s'", ast.DisplayStructName(name), fn.Name)
		}
		if throwable, reason := ast.ThrowableStruct(t); !throwable {
			return c.errAt(fn.Pos, "'%s' cannot be thrown: %s", ast.DisplayStructName(name), reason)
		}
		if seen[name] {
			return c.errAt(fn.Pos, "'%s' is named twice in the throws declaration of '%s'", ast.DisplayStructName(name), fn.Name)
		}
		seen[name] = true
	}
	return nil
}

// Scope management

func (c *Checker) pushScope() {
	c.scopes = append(c.scopes, make(map[string]ast.Type))
	c.constScopes = append(c.constScopes, make(map[string]bool))
	c.annotationScopes = append(c.annotationScopes, make(map[string][]string))
	c.narrowScopes = append(c.narrowScopes, make(map[string]ast.Type))
}

func (c *Checker) popScope() {
	c.scopes = c.scopes[:len(c.scopes)-1]
	c.constScopes = c.constScopes[:len(c.constScopes)-1]
	c.annotationScopes = c.annotationScopes[:len(c.annotationScopes)-1]
	c.narrowScopes = c.narrowScopes[:len(c.narrowScopes)-1]
}

func (c *Checker) define(name string, typ ast.Type) {
	c.scopes[len(c.scopes)-1][name] = typ
}

func (c *Checker) defineConst(name string) {
	c.constScopes[len(c.constScopes)-1][name] = true
}

func (c *Checker) isConst(name string) bool {
	for i := len(c.constScopes) - 1; i >= 0; i-- {
		if c.constScopes[i][name] {
			return true
		}
	}
	return false
}

func (c *Checker) resolve(name string) (ast.Type, bool) {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if typ, ok := c.scopes[i][name]; ok {
			return typ, true
		}
	}
	return 0, false
}

func (c *Checker) defineAnnotations(name string, annotations []string) {
	if len(annotations) > 0 {
		c.annotationScopes[len(c.annotationScopes)-1][name] = annotations
	}
}

func (c *Checker) resolveAnnotations(name string) []string {
	for i := len(c.annotationScopes) - 1; i >= 0; i-- {
		if annots, ok := c.annotationScopes[i][name]; ok {
			return annots
		}
	}
	return nil
}
