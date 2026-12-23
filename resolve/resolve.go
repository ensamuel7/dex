package resolve

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/lexer"
	"github.com/ensamuel7/dex/parser"
	"github.com/ensamuel7/dex/stdlib"
	"github.com/ensamuel7/dex/token"
)

// ExtractImportPaths scans raw tokens for import declarations and returns their paths.
func ExtractImportPaths(tokens []token.Token) []string {
	var paths []string
	for _, ref := range ExtractImports(tokens) {
		paths = append(paths, ref.Path)
	}
	return paths
}

// ImportRef is an import's path together with the module name it asked to be
// known by, when it gave one.
type ImportRef struct {
	Path  string
	Alias string
	File  string
	Line  int
	Col   int
}

// ExtractImports scans raw tokens for import declarations, keeping any alias.
// A module's own imports are read from tokens rather than from a parsed program,
// which is why dropping the alias here used to make `import "x" as "y"` work in
// the main file and nowhere else.
func ExtractImports(tokens []token.Token) []ImportRef {
	var refs []ImportRef
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i].Kind != token.TokenImport || tokens[i+1].Kind != token.TokenString {
			continue
		}
		ref := ImportRef{Path: tokens[i+1].Value, File: tokens[i].File, Line: tokens[i].Line, Col: tokens[i].Col}
		if i+3 < len(tokens) && tokens[i+2].Kind == token.TokenAs && tokens[i+3].Kind == token.TokenString {
			ref.Alias = tokens[i+3].Value
		}
		refs = append(refs, ref)
	}
	return refs
}

// own records which file a merged global came from. Two modules may share a
// name — `model/charging` and `service/charging` both merge under `charging_`
// — and that is only a problem when both define the same thing. Catching it
// here names the two files and the symbol; letting it through named neither,
// because it surfaced as a redefinition in the generated C.
func own(owners map[string]string, flatName, absPath, moduleName string) error {
	if prev, taken := owners[flatName]; taken && prev != absPath {
		bare := strings.TrimPrefix(flatName, moduleName+"_")
		return fmt.Errorf("module '%s' is provided by two files and both define '%s':\n  %s\n  %s\n"+
			"a module's name is its file's base name, so give one of them another: "+
			"import \"...\" as \"<name>\"", moduleName, bare, prev, absPath)
	}
	owners[flatName] = absPath
	return nil
}

// A ModuleType is a type a user module declares: the module that declares it,
// and the name as written there. A parser is told about these so a reference
// resolves — qualified, or unqualified when nothing else in scope declares the
// same name.
type ModuleType struct {
	Module string
	Name   string
	// Kind is "struct", "enum" or "interface". Empty means struct, so the
	// zero value stays what it was.
	Kind string
}

// Registers struct and enum declarations from user modules globally so the main
// file's parser recognizes their literal and type-annotation syntax.
//
// Each registers under the module that declares it — `alpha_Response` — the way
// a function declared there becomes `alpha_make`. That is what lets two modules
// each declare a `Response`: they are two types, and the generated C names
// differ without any further work.
//
// The walk is transitive, and so is the set it returns: a file has always been
// able to name a type from a module it reaches only indirectly, and restricting
// that now would break code that reads perfectly well.
func PreRegisterUserStructs(imports []ImportRef, sourceDir string) []ModuleType {
	found, _ := PreRegisterUserStructsErr(imports, sourceDir)
	return found
}

// PreRegisterUserStructsErr is PreRegisterUserStructs that also returns the
// first error lexing a module it reaches. Such a module contributes no types,
// so the importer would otherwise fail first, on an unknown type, and the
// module's own error was never shown. The build reports it before parsing the
// main file; the language server, checking one file, keeps going without it.
func PreRegisterUserStructsErr(imports []ImportRef, sourceDir string) ([]ModuleType, error) {
	var found []ModuleType
	var firstErr error
	visited := map[string]bool{}
	mod, _ := FindMod(sourceDir)
	ids := moduleIdentities(mod, imports, sourceDir)
	for _, ref := range expandedImports(mod, sourceDir, imports) {
		if stdlib.Lookup(ref.Path) != nil {
			continue
		}
		if file, err := importFile(mod, sourceDir, ref.Path); err == nil {
			preRegisterStructsFromFile(mod, file, ids, visited, &found, &firstErr, ast.Pos{File: ref.File, Line: ref.Line, Col: ref.Col})
		}
	}
	return found, firstErr
}

// LocalName is the name an import is known by: its alias, or its file's
// base name. The language server keys go-to-definition by it, so a qualifier
// it follows is the same name the build binds.
func LocalName(ref ImportRef) string {
	if ref.Alias != "" {
		return ref.Alias
	}
	return filepath.Base(ref.Path)
}

// moduleIdentities names every user module a program reaches, by absolute
// path. The name is the module's own — its file's base name — never the name
// an import gives it, so the C symbols a module is generated under do not
// depend on which file imported it first or what that file called it.
//
// A file that calls a module something else has its references renamed to the
// identity, so the identity must not be a name that file already uses: a local
// `q` in a file that imports dexqu by name is not the module that another file
// imports as "q". A module's base name is skipped, for _2 and so on, when such
// a file uses it, when another module already has it, or when it is not a
// plain identifier.
func moduleIdentities(mod *Mod, imports []ImportRef, sourceDir string) map[string]string {
	type module struct {
		abs     string
		base    string
		renamed []string // files that import it under another name
	}
	var order []*module
	byPath := map[string]*module{}
	names := map[string]map[string]bool{}
	fileNames := func(file string, tokens []token.Token, refs []ImportRef) {
		if file == "" || names[file] != nil {
			return
		}
		used := map[string]bool{}
		for _, tok := range tokens {
			if tok.Kind == token.TokenIdent {
				used[tok.Value] = true
			}
		}
		for _, ref := range refs {
			if stdlib.Lookup(ref.Path) != nil {
				used[ref.Path] = true
			}
		}
		names[file] = used
	}
	if len(imports) > 0 && imports[0].File != "" {
		if source, err := os.ReadFile(imports[0].File); err == nil {
			if tokens, err := lexer.New(string(source)).Tokenize(); err == nil {
				fileNames(imports[0].File, tokens, ExtractImports(tokens))
			}
		}
	}
	var visit func(refs []ImportRef, dir, from string)
	visit = func(refs []ImportRef, dir, from string) {
		for _, ref := range expandedImports(mod, dir, refs) {
			if stdlib.Lookup(ref.Path) != nil {
				continue
			}
			file, err := importFile(mod, dir, ref.Path)
			if err != nil {
				continue
			}
			abs, err := filepath.Abs(file)
			if err != nil {
				continue
			}
			m, seen := byPath[abs]
			if !seen {
				m = &module{abs: abs, base: identifierFor(strings.TrimSuffix(filepath.Base(abs), ".dx"))}
				byPath[abs] = m
				order = append(order, m)
			}
			if from != "" && LocalName(ref) != m.base {
				m.renamed = append(m.renamed, from)
			}
			if seen {
				continue
			}
			source, err := os.ReadFile(abs)
			if err != nil {
				continue
			}
			tokens, err := lexer.New(string(source)).Tokenize()
			if err != nil {
				continue
			}
			sub := ExtractImports(tokens)
			fileNames(abs, tokens, sub)
			visit(sub, filepath.Dir(abs), abs)
		}
	}
	from := ""
	if len(imports) > 0 {
		from = imports[0].File
	}
	visit(imports, sourceDir, from)

	ids := map[string]string{}
	taken := map[string]bool{}
	for _, m := range order {
		id := m.base
		for n := 2; !identityFree(id, m.renamed, taken, names); n++ {
			id = fmt.Sprintf("%s_%d", m.base, n)
		}
		ids[m.abs] = id
		taken[id] = true
	}
	return ids
}

func identityFree(id string, renamed []string, taken map[string]bool, names map[string]map[string]bool) bool {
	if taken[id] || stdlib.Lookup(id) != nil {
		return false
	}
	for _, file := range renamed {
		if names[file][id] {
			return false
		}
	}
	tokens, err := lexer.New(id).Tokenize()
	return err == nil && len(tokens) > 0 && tokens[0].Kind == token.TokenIdent && tokens[0].Value == id
}

// identifierFor is a file's base name as an identifier: a folder import may
// name files such as 2024_01_create_users.dx or rate-limit.dx.
func identifierFor(base string) string {
	name := []byte(base)
	for i, c := range name {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			name[i] = '_'
		}
	}
	if len(name) == 0 || name[0] >= '0' && name[0] <= '9' {
		return "m_" + string(name)
	}
	return string(name)
}

func fileAliases(mod *Mod, refs []ImportRef, dir, file string, ids map[string]string) (map[string]string, error) {
	aliases := map[string]string{}
	byName := map[string]string{}
	for _, ref := range expandedImports(mod, dir, refs) {
		if stdlib.Lookup(ref.Path) != nil {
			continue
		}
		target, err := importFile(mod, dir, ref.Path)
		if err != nil {
			continue
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			continue
		}
		local := LocalName(ref)
		if prev, dup := byName[local]; dup && prev != abs {
			return nil, fmt.Errorf("%s:%d:%d: two imports are both named '%s' — give one another name: import \"%s\" as \"<name>\"",
				file, ref.Line, ref.Col, local, ref.Path)
		}
		byName[local] = abs
		if id, ok := ids[abs]; ok && id != local {
			aliases[local] = id
		}
	}
	return aliases, nil
}

// fileImports is the identities of the user modules a file imports: the
// modules whose types its bare type names may resolve to.
func fileImports(mod *Mod, refs []ImportRef, dir string, ids map[string]string) map[string]bool {
	modules := map[string]bool{}
	for _, ref := range expandedImports(mod, dir, refs) {
		if stdlib.Lookup(ref.Path) != nil {
			continue
		}
		target, err := importFile(mod, dir, ref.Path)
		if err != nil {
			continue
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			continue
		}
		if id, ok := ids[abs]; ok {
			modules[id] = true
		} else {
			modules[LocalName(ref)] = true
		}
	}
	return modules
}

// ModuleImports is fileImports for a program's main file.
func ModuleImports(imports []ImportRef, sourceDir string) (map[string]bool, error) {
	mod, err := FindMod(sourceDir)
	if err != nil {
		return nil, err
	}
	return fileImports(mod, imports, sourceDir, moduleIdentities(mod, imports, sourceDir)), nil
}

func ModuleAliases(imports []ImportRef, sourceDir, file string) (map[string]string, error) {
	mod, err := FindMod(sourceDir)
	if err != nil {
		return nil, err
	}
	return fileAliases(mod, imports, sourceDir, file, moduleIdentities(mod, imports, sourceDir))
}

// importedAt is the position of the import that reached filePath, where a
// file that cannot be read is reported.
func preRegisterStructsFromFile(mod *Mod, filePath string, ids map[string]string, visited map[string]bool, found *[]ModuleType, firstErr *error, importedAt ast.Pos) {
	absPath, err := filepath.Abs(filePath)
	if err != nil || visited[absPath] {
		return
	}
	visited[absPath] = true
	module, ok := ids[absPath]
	if !ok {
		return
	}

	source, err := os.ReadFile(filePath)
	if err != nil {
		if *firstErr == nil {
			reason := err.Error()
			if errors.Is(err, fs.ErrNotExist) {
				reason = "no such file"
			}
			*firstErr = posError(importedAt, fmt.Errorf("cannot open user module '%s': %s", filePath, reason))
		}
		return
	}

	lex := lexer.NewWithFile(string(source), filePath)
	tokens, err := lex.Tokenize()
	if err != nil {
		if *firstErr == nil {
			*firstErr = err
		}
		return
	}

	for i := range tokens {
		if parser.IsAliasDecl(tokens, i) {
			parser.RegisterModuleAlias(module, tokens[i+1].Value, tokens[i+3:])
		}
	}
	registerStructTemplates(mod, tokens, module, filePath, ids)

	// Placeholders; the full definitions are filled in when the modules are
	// parsed, and registration is idempotent. A generic struct is a template,
	// not a type, and registered above instead.
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i].Kind == token.TokenStruct && tokens[i+1].Kind == token.TokenIdent && (i+2 >= len(tokens) || tokens[i+2].Kind != token.TokenLt) {
			name := tokens[i+1].Value
			*found = append(*found, ModuleType{Module: module, Name: name, Kind: "struct"})
			ast.RegisterStructType(ast.StructDef{Name: ast.QualifiedStructName(module, name), Module: module})
		}
		if tokens[i].Kind == token.TokenEnum && tokens[i+1].Kind == token.TokenIdent {
			name := tokens[i+1].Value
			*found = append(*found, ModuleType{Module: module, Name: name, Kind: "enum"})
			ast.RegisterEnumType(ast.EnumDef{Name: ast.QualifiedStructName(module, name), Module: module})
		}
		if tokens[i].Kind == token.TokenInterface && tokens[i+1].Kind == token.TokenIdent {
			name := tokens[i+1].Value
			*found = append(*found, ModuleType{Module: module, Name: name, Kind: "interface"})
			ast.RegisterInterfaceType(ast.InterfaceDef{Name: ast.QualifiedStructName(module, name), Module: module})
		}
	}

	modDir := filepath.Dir(absPath)
	for _, ref := range expandedImports(mod, modDir, ExtractImports(tokens)) {
		if stdlib.Lookup(ref.Path) != nil {
			continue
		}
		if file, err := importFile(mod, modDir, ref.Path); err == nil {
			preRegisterStructsFromFile(mod, file, ids, visited, found, firstErr, ast.Pos{File: filePath, Line: ref.Line, Col: ref.Col})
		}
	}
}

// SeedParserTypes tells a parser about every type registered so far, each under
// the module that declared it. A type with no module — the main program's own,
// and the struct types a stdlib module provides — is seeded by its bare name.
func SeedParserTypes(p *parser.Parser) {
	for _, name := range ast.AllStructNames() {
		seedOne(p, name, "struct")
	}
	for _, name := range ast.AllEnumNames() {
		seedOne(p, name, "enum")
	}
	for _, name := range ast.AllInterfaceNames() {
		seedOne(p, name, "interface")
	}
}

func seedOne(p *parser.Parser, flat, kind string) {
	module := ""
	switch kind {
	case "enum":
		if t, ok := ast.LookupEnumType(flat); ok {
			if def := ast.GetEnumDef(t); def != nil {
				module = def.Module
			}
		}
	case "interface":
		if t, ok := ast.LookupInterfaceType(flat); ok {
			if def := ast.GetInterfaceDef(t); def != nil {
				module = def.Module
			}
		}
	default:
		if t, ok := ast.LookupStructType(flat); ok {
			if def := ast.GetStructDef(t); def != nil {
				module = def.Module
			}
		}
	}
	if module == "" {
		switch kind {
		case "enum":
			p.AddEnumName(flat)
		case "interface":
			p.AddInterfaceName(flat)
		default:
			p.AddStructName(flat)
		}
		return
	}
	p.AddModuleType(module, strings.TrimPrefix(flat, module+"_"), kind)
}

// ResolveUserModules finds non-stdlib imports, parses their .dx files,
// prefixes their functions, and merges them into the main program.
func ResolveUserModules(program *ast.Program, sourceDir string) error {
	moduleFunctions = map[string]map[string]bool{}
	visited := map[string]bool{}
	processing := map[string]bool{}
	owners := map[string]string{}

	refs := make([]ImportRef, 0, len(program.Imports))
	mainFile := ""
	for _, imp := range program.Imports {
		refs = append(refs, ImportRef{Path: imp.Path, Alias: imp.Alias, File: imp.Pos.File, Line: imp.Pos.Line, Col: imp.Pos.Col})
		if mainFile == "" {
			mainFile = imp.Pos.File
		}
	}
	mod, err := FindMod(sourceDir)
	if err != nil {
		return err
	}
	ids := moduleIdentities(mod, refs, sourceDir)
	aliases, err := fileAliases(mod, refs, sourceDir, mainFile, ids)
	if err != nil {
		return err
	}
	program.ModuleAliases = aliases
	for i := range program.Functions {
		renameModuleRefs(&program.Functions[i], aliases)
	}
	for i := range program.GlobalLets {
		renameModuleRefsInExpr(program.GlobalLets[i].Value, aliases)
	}

	mainExternals := map[string]bool{}
	for _, em := range program.Externals {
		mainExternals[em.Name] = true
	}

	mainGlobals := len(program.GlobalLets)
	r := &resolver{program: program, mod: mod, ids: ids, visited: visited, processing: processing, owners: owners, mainExternals: mainExternals, exports: map[string][]export{}}
	if err := r.resolveImports(sourceDir); err != nil {
		return err
	}
	if err := r.folderValues(program, "", refs, sourceDir, mainFile); err != nil {
		return err
	}
	ordered := make([]ast.LetStmt, 0, len(program.GlobalLets))
	ordered = append(ordered, program.GlobalLets[mainGlobals:]...)
	program.GlobalLets = append(ordered, program.GlobalLets[:mainGlobals]...)
	resolveQualifiedGlobals(program)
	makeForeignInstanceMethods(program)
	return nil
}

// isForeignInstance reports an instance of another module's generic struct,
// built while this program was parsed: its methods are that module's code.
func isForeignInstance(sd *ast.StructDef, program *ast.Program) bool {
	return sd.InstanceOf != "" && sd.Module != program.Module
}

// makeForeignInstanceMethods makes the methods of every module struct
// instantiated outside its module, once every module has been read: they are
// flattened, renamed and prefixed in the module's own scope, exactly as that
// module's own methods were, and listed under the module so a call finds them.
// One instance built in several files keeps one definition.
func makeForeignInstanceMethods(program *ast.Program) {
	seen := map[string]bool{}
	kept := program.Structs[:0]
	var foreign []ast.StructDef
	for _, sd := range program.Structs {
		if seen[sd.Name] {
			continue
		}
		seen[sd.Name] = true
		kept = append(kept, sd)
		if sd.InstanceOf != "" && sd.Module != "" && program.StructModule[sd.Name] == "" {
			foreign = append(foreign, sd)
		}
	}
	program.Structs = kept

	for _, sd := range foreign {
		scope := program.ModuleScopes[sd.Module]
		if scope == nil {
			continue
		}
		if program.StructModule == nil {
			program.StructModule = map[string]string{}
		}
		program.StructModule[sd.Name] = sd.Module
		program.Functions = append(program.Functions, methodsInScope([]ast.StructDef{sd}, scope)...)
	}
}

// methodsInScope flattens structs' methods and reads them as scope's module
// reads its own: imports renamed, its names prefixed, each function named as
// the module's.
func methodsInScope(structs []ast.StructDef, scope *ast.ModuleScope) []ast.Function {
	fns := flattenMethods(structs)
	for i := range fns {
		fn := &fns[i]
		renameModuleRefs(fn, scope.Renames)
		fn.Name = scope.Module + "_" + fn.Name
		visible := withoutShadowed(scope.OwnNames, fn)
		for _, stmt := range fn.Body {
			prefixCallsInStmt(stmt, scope.Module, visible)
		}
	}
	return fns
}

type resolver struct {
	program       *ast.Program
	mod           *Mod
	ids           map[string]string
	visited       map[string]bool
	processing    map[string]bool
	owners        map[string]string
	mainExternals map[string]bool
	// exports are the top-level functions of each module read so far, by its
	// file, for the folder imports that list them.
	exports map[string][]export
}

func renameModuleRefs(fn *ast.Function, names map[string]string) {
	if len(names) == 0 {
		return
	}
	// A default is written at the declaring file's top level, so no parameter or
	// local of the function can shadow what it names.
	for i := range fn.Params {
		renameModuleRefsInExpr(fn.Params[i].DefaultValue, names)
	}
	keys := make(map[string]bool, len(names))
	for k := range names {
		keys[k] = true
	}
	visible := withoutShadowed(keys, fn)
	if len(visible) == 0 {
		return
	}
	walkStmts(fn.Body, func(expr ast.Expr) ast.Expr {
		renameModuleRef(expr, names, visible)
		return nil
	})
}

func renameModuleRefsInExpr(expr ast.Expr, names map[string]string) {
	if expr == nil || len(names) == 0 {
		return
	}
	visible := make(map[string]bool, len(names))
	for k := range names {
		visible[k] = true
	}
	walkExpr(expr, func(e ast.Expr) ast.Expr {
		renameModuleRef(e, names, visible)
		return nil
	})
}

func renameModuleRef(expr ast.Expr, names map[string]string, visible map[string]bool) {
	switch e := expr.(type) {
	case *ast.CallExpr:
		head, rest := splitModuleHead(e.Module)
		if head != "" && visible[head] {
			e.Module = names[head] + rest
			if rest == "" && head != names[head] {
				e.Written = head
			}
		}
	case *ast.FieldAccessExpr:
		if id, ok := e.Object.(*ast.Ident); ok && visible[id.Name] {
			id.Name = names[id.Name]
		}
	}
}

func splitModuleHead(module string) (string, string) {
	if dot := strings.Index(module, "."); dot >= 0 {
		return module[:dot], module[dot:]
	}
	return module, ""
}

// resolveQualifiedGlobals rewrites `someModule.NAME` into the flat name that
// module member was merged under — a module-level constant, or a function
// referenced as a value rather than called. Both are prefixed on merge, so
// without this a constant could only be read from inside its own module, and a
// handler could only be passed to http.route through a local wrapper.
func resolveQualifiedGlobals(program *ast.Program) {
	globals := make(map[string]bool, len(program.GlobalLets)+len(program.Functions))
	for _, gl := range program.GlobalLets {
		globals[gl.Name] = true
	}
	private := map[string]bool{}
	for _, fn := range program.Functions {
		globals[fn.Name] = true
		private[fn.Name] = fn.IsPrivate
	}
	modules := make(map[string]bool, len(program.UserModules))
	for _, m := range program.UserModules {
		modules[m] = true
	}
	if len(modules) == 0 {
		return
	}

	// rewrite returns the replacement for one expression, or nil to keep it.
	// visible is the set of module names not shadowed where the expression is.
	rewrite := func(visible map[string]bool, expr ast.Expr) ast.Expr {
		fa, ok := expr.(*ast.FieldAccessExpr)
		if !ok {
			return nil
		}
		ident, ok := fa.Object.(*ast.Ident)
		if !ok || !visible[ident.Name] {
			return nil
		}
		flat := ident.Name + "_" + fa.Field
		if !globals[flat] {
			// Not a module global — an ordinary field access on a variable that
			// happens to share a module's name.
			return nil
		}
		return &ast.Ident{Pos: fa.Pos, Name: flat}
	}

	// **A local takes the name.** Checking only whether the module has a
	// matching global got this backwards the moment it did: in a file importing
	// a module called `outcome`,
	//
	//	let outcome: gateway.Outcome = gateway.charge(...)
	//	if (!outcome.ok) { ... }
	//
	// rewrote `outcome.ok` to the module's `ok` function — so a field read
	// became a function value, and the condition stopped being a bool. The
	// module is unreachable by that name inside such a function, which is what
	// shadowing means everywhere else.
	// A default is written at the file's top level, where no local can shadow a
	// module, but the checker pastes it into each call, where one can: in a caller
	// with a local named `other`, `other.limit()` would be a method on the local.
	// So a default names what it means in the flat namespace, leaving nothing for
	// the caller's scope to capture. A private function stays qualified, so the
	// checker still refuses it.
	//
	// A rewrite can replace the whole expression, so it writes back, and a method's
	// signature reads its own copy of the parameter (see below).
	rewriteDefaults := func(params []ast.Param) {
		for i := range params {
			if params[i].DefaultValue == nil {
				continue
			}
			params[i].DefaultValue = walkExpr(params[i].DefaultValue, func(expr ast.Expr) ast.Expr {
				if call, ok := expr.(*ast.CallExpr); ok && modules[call.Module] {
					flat := call.Module + "_" + call.Name
					if globals[flat] && !private[flat] {
						call.Module, call.Name = "", flat
					}
					return nil
				}
				return rewrite(modules, expr)
			})
		}
	}
	for i := range program.Structs {
		for j := range program.Structs[i].Methods {
			rewriteDefaults(program.Structs[i].Methods[j].Params)
		}
	}

	for i := range program.Functions {
		fn := &program.Functions[i]
		rewriteDefaults(fn.Params)
		visible := withoutShadowed(modules, fn)
		if len(visible) == 0 {
			continue
		}
		walkStmts(fn.Body, func(expr ast.Expr) ast.Expr {
			return rewrite(visible, expr)
		})
	}
	for i := range program.GlobalLets {
		program.GlobalLets[i].Value = walkExpr(program.GlobalLets[i].Value, func(expr ast.Expr) ast.Expr {
			return rewrite(modules, expr)
		})
	}
}

func (r *resolver) resolveImports(sourceDir string) error {
	program := r.program
	visited, processing := r.visited, r.processing
	var userImports []ast.Import
	var stdlibImports []ast.Import

	for _, imp := range program.Imports {
		if stdlib.Lookup(imp.Path) != nil {
			stdlibImports = append(stdlibImports, imp)
		} else {
			userImports = append(userImports, imp)
		}
	}

	program.Imports = stdlibImports

	userImports, err := expandFolderImports(r.mod, sourceDir, userImports)
	if err != nil {
		return err
	}
	for _, imp := range userImports {
		filePath, err := importFile(r.mod, sourceDir, imp.Path)
		if err != nil {
			return posError(imp.Pos, err)
		}
		if imp.Path == "kafka" {
			if _, err := os.Stat(filePath); err != nil {
				return posError(imp.Pos, fmt.Errorf("kafka is no longer in the standard library: dex get github.com/ensamuel7/dex-modules/kafka and import that path"))
			}
		}
		absPath, err := filepath.Abs(filePath)
		if err != nil {
			return fmt.Errorf("cannot resolve path for import '%s': %v", imp.Path, err)
		}
		moduleName := r.identity(absPath, ImportRef{Path: imp.Path, Alias: imp.Alias})

		if visited[absPath] {
			if !containsString(program.UserModules, moduleName) {
				program.UserModules = append(program.UserModules, moduleName)
			}
			continue
		}

		if processing[absPath] {
			return fmt.Errorf("circular import detected: '%s'", imp.Path)
		}

		if err := r.resolveModuleFile(filePath, absPath, moduleName); err != nil {
			return err
		}
	}

	return nil
}

// declareStructs registers the names of the structs a module declares at its
// top level before its imports are read, so a module that imports this one
// back can name them. The parse of this module fills in their fields; a
// generic struct is left out, as it is instantiated rather than declared.
func declareStructs(tokens []token.Token, moduleName string) {
	depth := 0
	for i, tok := range tokens {
		switch tok.Kind {
		case token.TokenLBrace:
			depth++
		case token.TokenRBrace:
			depth--
		case token.TokenStruct:
			if depth != 0 || i+1 >= len(tokens) || tokens[i+1].Kind != token.TokenIdent {
				continue
			}
			if i+2 < len(tokens) && tokens[i+2].Kind == token.TokenLt {
				continue
			}
			flat := ast.QualifiedStructName(moduleName, tokens[i+1].Value)
			if _, ok := ast.LookupStructType(flat); !ok {
				ast.RegisterStructType(ast.StructDef{Name: flat, Module: moduleName})
			}
		}
	}
}

func (r *resolver) identity(absPath string, ref ImportRef) string {
	if id, ok := r.ids[absPath]; ok {
		return id
	}
	return LocalName(ref)
}

// Sub-imports are resolved before this module is parsed, so their struct types
// are registered by the time its type annotations are read.
func (r *resolver) resolveModuleFile(filePath, absPath, moduleName string) error {
	program := r.program
	visited, processing, owners := r.visited, r.processing, r.owners
	processing[absPath] = true

	source, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("cannot open user module '%s': %v", filePath, err)
	}

	lex := lexer.NewWithFile(string(source), filePath)
	tokens, err := lex.Tokenize()
	if err != nil {
		return err
	}

	declareStructs(tokens, moduleName)

	written := ExtractImports(tokens)
	modDir := filepath.Dir(absPath)
	subImports, err := expandFolders(r.mod, modDir, filePath, written)
	if err != nil {
		return err
	}
	importPaths := make([]string, 0, len(subImports))
	for _, ref := range subImports {
		importPaths = append(importPaths, ref.Path)
	}

	aliases, err := fileAliases(r.mod, subImports, modDir, filePath, r.ids)
	if err != nil {
		return err
	}
	localImports := map[string]bool{}
	for _, ref := range subImports {
		localImports[LocalName(ref)] = true
	}
	for _, ref := range subImports {
		subPath := ref.Path
		if stdlib.Lookup(subPath) != nil {
			continue
		}
		subFilePath, err := importFile(r.mod, modDir, subPath)
		if err != nil {
			return posError(ast.Pos{File: filePath, Line: ref.Line, Col: ref.Col}, err)
		}
		subAbsPath, err := filepath.Abs(subFilePath)
		if err != nil {
			return fmt.Errorf("cannot resolve path for import '%s': %v", subPath, err)
		}
		subModuleName := r.identity(subAbsPath, ref)

		if visited[subAbsPath] {
			if !containsString(program.UserModules, subModuleName) {
				program.UserModules = append(program.UserModules, subModuleName)
			}
			continue
		}
		// An import back into a module still being read: models that name
		// each other, a user's posts and a post's author. Its struct names were
		// declared when it started, so this file parses against them, and the
		// module itself is merged when its own read finishes.
		if processing[subAbsPath] {
			if !containsString(program.UserModules, subModuleName) {
				program.UserModules = append(program.UserModules, subModuleName)
			}
			continue
		}

		if err := r.resolveModuleFile(subFilePath, subAbsPath, subModuleName); err != nil {
			return err
		}
	}

	typeNames := stdlib.ModuleTypesForImports(importPaths)
	imports := fileImports(r.mod, subImports, modDir, r.ids)
	p := parser.New(tokens)
	// This file declares `moduleName`, so its own types register under it and a
	// bare reference inside it resolves to its own first.
	p.SetModule(moduleName)
	p.SetModuleAliases(aliases)
	p.SetImports(imports)
	for _, name := range typeNames {
		p.AddStructName(name)
	}
	SeedParserTypes(p)
	modProgram, errs := p.Parse()
	if len(errs) > 0 {
		return errs[0]
	}

	// A generic declared in a user module would be dropped here: its template
	// lives in this file's parser, and instantiating one needs that parser —
	// the main program's has no way to reach it. A generic struct is worse
	// still, because its instantiation happens while a file is parsed and this
	// module is read after the main program already was. Said plainly rather
	// than merged into nothing, which reported the call as an undefined
	// function and named no reason.
	modProgram.Module = moduleName
	r.exports[absPath] = moduleExports(modProgram)
	FlattenStructMethods(modProgram)

	names := map[string]string{}
	for local, id := range aliases {
		names[local] = id
	}
	for _, em := range modProgram.Externals {
		if em.Local != "" && em.Local != em.Name {
			names[em.Local] = em.Name
		}
	}
	for i := range modProgram.Functions {
		renameModuleRefs(&modProgram.Functions[i], names)
	}
	for i := range modProgram.GlobalLets {
		renameModuleRefsInExpr(modProgram.GlobalLets[i].Value, names)
	}
	if err := r.refuseForeignExternals(modProgram, names, localImports); err != nil {
		return err
	}
	if err := r.folderValues(modProgram, moduleName, written, modDir, filePath); err != nil {
		return err
	}

	delete(processing, absPath)
	visited[absPath] = true

	// Globals are prefixed alongside functions: everything merges into one flat
	// namespace, so two modules declaring `let svc` would otherwise collide.
	ownNames := map[string]bool{}
	for _, fn := range modProgram.Functions {
		ownNames[fn.Name] = true
	}
	for _, gl := range modProgram.GlobalLets {
		ownNames[gl.Name] = true
	}
	// A generic function is one of the module's names too, so a call to it from
	// inside the module is prefixed like any other and finds the template.
	for _, gd := range modProgram.GenericFuncs {
		ownNames[gd.Name] = true
	}
	funcs := map[string]bool{}
	for _, fn := range modProgram.Functions {
		funcs[fn.Name] = true
	}
	for _, gd := range modProgram.GenericFuncs {
		funcs[gd.Name] = true
	}
	moduleFunctions[moduleName] = funcs
	scope := &ast.ModuleScope{Module: moduleName, Aliases: aliases, Imports: imports, Renames: names, OwnNames: ownNames, StdTypes: typeNames}
	if program.ModuleScopes == nil {
		program.ModuleScopes = map[string]*ast.ModuleScope{}
	}
	program.ModuleScopes[moduleName] = scope
	mergeModuleGenerics(program, modProgram, scope)

	for i := range modProgram.Functions {
		fn := &modProgram.Functions[i]
		if fn.Name == "main" || !ownNames[fn.Name] {
			continue
		}
		fn.Name = moduleName + "_" + fn.Name
		// A parameter or local may share a name with one of this module's
		// top-level names. Inside that function the local wins, so those names
		// are withheld from the rename rather than being captured by it.
		visible := withoutShadowed(ownNames, fn)
		for _, stmt := range fn.Body {
			prefixCallsInStmt(stmt, moduleName, visible)
		}
		// The checker pastes a default into each call, wherever that call is, so
		// it has to name what it means in the flat namespace. It is written at
		// the file's top level, so it sees ownNames as a global initialiser does.
		for j := range fn.Params {
			prefixCallsInExpr(fn.Params[j].DefaultValue, moduleName, ownNames)
		}
	}
	// Function bodies that were not renamed (main) still reference this module's
	// names, and every global initialiser may too.
	for i := range modProgram.GlobalLets {
		gl := &modProgram.GlobalLets[i]
		prefixCallsInExpr(gl.Value, moduleName, ownNames)
		gl.Name = moduleName + "_" + gl.Name
	}

	for _, fn := range modProgram.Functions {
		if fn.Name == "main" {
			continue
		}
		if err := own(owners, fn.Name, absPath, moduleName); err != nil {
			return err
		}
		program.Functions = append(program.Functions, fn)
	}

	program.GlobalLets = append(program.GlobalLets, modProgram.GlobalLets...)
	program.Forwards = append(program.Forwards, modProgram.Forwards...)

	for _, sd := range modProgram.Structs {
		// Another module's instance is that module's, and is given its methods
		// once every module has been read (makeForeignInstanceMethods).
		if isForeignInstance(&sd, modProgram) {
			continue
		}
		if program.StructModule == nil {
			program.StructModule = make(map[string]string)
		}
		program.StructModule[sd.Name] = moduleName
	}
	program.Structs = append(program.Structs, modProgram.Structs...)

	// Interfaces merge the same way structs and enums do. Without this a
	// library could not export one: the declaration parsed fine and was then
	// dropped, so the importing file reported "unknown type" for a name it
	// could see in the source.
	for _, id := range modProgram.Interfaces {
		if !containsInterface(program.Interfaces, id.Name) {
			program.Interfaces = append(program.Interfaces, id)
		}
	}

	// Enums merge the same way structs do. Without this an imported enum has no
	// typedef emitted and no variants validated, which is what made a
	// cross-module enum fail at the first use.
	for _, ed := range modProgram.Enums {
		if !containsEnum(program.Enums, ed.Name) {
			program.Enums = append(program.Enums, ed)
		}
	}

	// An external block declared in a module has to reach the program, or the
	// module's own calls into it report the module as not imported.
	for _, em := range modProgram.Externals {
		em.Dir = filepath.Dir(absPath)
		if !containsExternal(program.Externals, em.Name) {
			program.Externals = append(program.Externals, em)
		}
	}

	for _, modImp := range modProgram.Imports {
		if stdlib.Lookup(modImp.Path) != nil && !containsImport(program.Imports, modImp.Path) {
			program.Imports = append(program.Imports, modImp)
		}
	}

	for _, ref := range subImports {
		if stdlib.Lookup(ref.Path) != nil {
			continue
		}
		subFile, err := importFile(r.mod, modDir, ref.Path)
		if err != nil {
			continue
		}
		subAbs, err := filepath.Abs(subFile)
		if err != nil {
			continue
		}
		if subModName := r.identity(subAbs, ref); !containsString(program.UserModules, subModName) {
			program.UserModules = append(program.UserModules, subModName)
		}
	}

	if !containsString(program.UserModules, moduleName) {
		program.UserModules = append(program.UserModules, moduleName)
	}

	return nil
}

func posError(pos ast.Pos, err error) error {
	if pos.File == "" || pos.Line == 0 {
		return err
	}
	return fmt.Errorf("%s:%d:%d: %v", pos.File, pos.Line, pos.Col, err)
}

func (r *resolver) refuseForeignExternals(modProgram *ast.Program, own map[string]string, imports map[string]bool) error {
	if len(r.mainExternals) == 0 {
		return nil
	}
	var found error
	for i := range modProgram.Functions {
		fn := &modProgram.Functions[i]
		visible := withoutShadowed(r.mainExternals, fn)
		walkStmts(fn.Body, func(expr ast.Expr) ast.Expr {
			call, ok := expr.(*ast.CallExpr)
			if !ok || found != nil {
				return nil
			}
			head, _ := splitModuleHead(call.Module)
			if visible[head] && own[head] == "" && !imports[head] {
				found = fmt.Errorf("%s:%d:%d: external module '%s' is declared in the main program, and an external module is visible only in the file that declares it — declare it in this file too",
					call.Pos.File, call.Pos.Line, call.Pos.Col, head)
			}
			return nil
		})
	}
	return found
}

func containsString(slice []string, s string) bool {
	for _, v := range slice {
		if v == s {
			return true
		}
	}
	return false
}

func containsEnum(enums []ast.EnumDef, name string) bool {
	for _, ed := range enums {
		if ed.Name == name {
			return true
		}
	}
	return false
}

func containsImport(imports []ast.Import, path string) bool {
	for _, imp := range imports {
		if imp.Path == path {
			return true
		}
	}
	return false
}

// Rewrites every reference to one of this module's own top-level names into the
// flat, prefixed name it is merged under.
// moduleFunctions is each module's function names. A dotted call is a method
// on one of the module's values only when its head names a variable: a
// function has no methods, so queue.register in a module with its own
// fn queue is still the imported queue module's register.
var moduleFunctions = map[string]map[string]bool{}

func prefixCallsInStmt(stmt ast.Stmt, moduleName string, modNames map[string]bool) {
	renameInStmt(stmt, modNames, moduleFunctions[moduleName], func(name string) string { return moduleName + "_" + name })
}

func renameInStmt(stmt ast.Stmt, modNames map[string]bool, funcs map[string]bool, prefix func(string) string) {

	stmtFn := func(st ast.Stmt) {
		// Assignment targets and increment/decrement targets are bare names
		// rather than expressions, so they are renamed here.
		switch t := st.(type) {
		case *ast.AssignStmt:
			if modNames[t.Name] {
				t.Name = prefix(t.Name)
			}
		case *ast.CompoundAssignStmt:
			if modNames[t.Name] {
				t.Name = prefix(t.Name)
			}
		case *ast.IncrementStmt:
			if modNames[t.Name] {
				t.Name = prefix(t.Name)
			}
		case *ast.DecrementStmt:
			if modNames[t.Name] {
				t.Name = prefix(t.Name)
			}
		}
	}

	exprFn := func(expr ast.Expr) ast.Expr {
		switch e := expr.(type) {
		case *ast.Ident:
			if modNames[e.Name] {
				e.Name = prefix(e.Name)
			}
		case *ast.CallExpr:
			// A method on an expression, query().find(id), carries its receiver
			// in Recv and no Module; its name is the method's, never the
			// module's function of the same name.
			if e.Module == "" && e.Recv == nil && modNames[e.Name] {
				e.Name = prefix(e.Name)
			}
			// A method call on a module-level value carries its receiver as a
			// name rather than an expression. A dotted chain such as
			// self.field.method() has only its head renamed.
			if e.Module != "" {
				head := e.Module
				rest := ""
				if dot := strings.Index(head, "."); dot >= 0 {
					rest = head[dot:]
					head = head[:dot]
				}
				if modNames[head] && !funcs[head] {
					e.Module = prefix(head) + rest
				}
			}
		}
		// Never replace the node, only rename in place, so children are walked.
		return nil
	}

	walkStmtsWith([]ast.Stmt{stmt}, stmtFn, exprFn)
}

// prefixCallsInExpr is the expression-only form, for global initialisers.
func prefixCallsInExpr(expr ast.Expr, moduleName string, modNames map[string]bool) {
	if expr == nil {
		return
	}
	prefixCallsInStmt(&ast.ExprStmt{Expr: expr}, moduleName, modNames)
}

// Extracts methods into top-level functions taking a "self" receiver, rewriting
// bare field references in their bodies to read through it.
func FlattenStructMethods(program *ast.Program) {
	for _, sd := range program.Structs {
		if len(sd.Methods) == 0 || isForeignInstance(&sd, program) {
			continue
		}

		// Sibling method names count too: named without being called, one is a
		// method value on the same receiver.
		fieldNames := map[string]bool{}
		methodNames := map[string]bool{}
		for _, m := range sd.Methods {
			methodNames[m.Name] = true
		}
		for _, m := range sd.GenericMethods {
			methodNames[m.Name] = true
		}
		for _, f := range sd.Fields {
			fieldNames[f.Name] = true
			// A field holding a function is called bare the way a sibling
			// method is: `apply(x)` means `self.apply(x)`.
			if ast.IsFuncType(f.Type) {
				methodNames[f.Name] = true
			}
		}

		structType, ok := ast.LookupStructType(sd.Name)
		if !ok {
			continue
		}

		for _, method := range sd.Methods {
			flatFn := ast.Function{
				Pos:         method.Pos,
				Name:        sd.Name + "_" + method.Name,
				ReturnType:  method.ReturnType,
				IsPrivate:   method.IsPrivate,
				Throws:      method.Throws,
				ThrowsTypes: method.ThrowsTypes,
				Annotations: method.Annotations,
			}

			// A pointer receiver, not a copy. A method that assigned to a field
			// of a by-value receiver compiled and then did nothing, which is a
			// worse outcome than either mutating or being rejected — and it is
			// what `return self` has to mean for a chain to thread one instance
			// through. It also stops every method call copying its struct.
			selfParam := ast.Param{Pos: method.Pos, Name: "self", Type: ast.RefTypeOf(structType)}
			flatFn.Params = append(flatFn.Params, selfParam)
			flatFn.Params = append(flatFn.Params, method.Params...)

			flatFn.Body = make([]ast.Stmt, len(method.Body))
			copy(flatFn.Body, method.Body)

			params := make([]string, 0, len(method.Params))
			for _, p := range method.Params {
				params = append(params, p.Name)
			}
			rewriteFieldRefs(flatFn.Body, fieldNames, methodNames, params)

			program.Functions = append(program.Functions, flatFn)
		}
	}
}

// localScopes is the stack of names bound at a point in a method body,
// innermost last. A name bound in a block is local only within it, so a `let`
// in one branch does not shadow a field in a sibling branch.
type localScopes []map[string]bool

func (ls *localScopes) enter(names []string) func() {
	frame := make(map[string]bool, len(names))
	for _, n := range names {
		frame[n] = true
	}
	*ls = append(*ls, frame)
	return func() { *ls = (*ls)[:len(*ls)-1] }
}

func (ls localScopes) bind(name string) {
	ls[len(ls)-1][name] = true
}

// bindLet binds what a `let` declares, in either form: one name or several.
func bindLet(ls localScopes, let *ast.LetStmt) {
	if let.Name != "" {
		ls.bind(let.Name)
	}
	for _, n := range let.Names {
		ls.bind(n)
	}
}

func (ls localScopes) has(name string) bool {
	for i := len(ls) - 1; i >= 0; i-- {
		if ls[i][name] {
			return true
		}
	}
	return false
}

// rewriteFieldRefs rewrites a method body so bare field names read through the
// receiver: `label` means `self.label`. Any local of the same name shadows the
// field within its scope: a parameter, a `let`, a foreach variable, a catch
// binding, a switch case's pattern names, and a lambda's parameters inside the
// lambda. Only parameters and `let` used to count, so a foreach variable named
// like a field silently read the field instead.
func rewriteFieldRefs(body []ast.Stmt, fieldNames, methodNames map[string]bool, params []string) {
	var scopes localScopes
	scopes.enter(params)

	stmtFn := func(st ast.Stmt) {
		if let, ok := st.(*ast.LetStmt); ok {
			// A local declared here shadows any field of the same name from this
			// point to the end of its block.
			bindLet(scopes, let)
		}
	}

	exprFn := func(expr ast.Expr) ast.Expr {
		switch e := expr.(type) {
		case *ast.Ident:
			if (fieldNames[e.Name] || methodNames[e.Name]) && !scopes.has(e.Name) {
				return &ast.FieldAccessExpr{Pos: e.Pos, Object: &ast.Ident{Pos: e.Pos, Name: "self"}, Field: e.Name}
			}
		case *ast.CallExpr:
			// A call qualified by a field name is a method call on that field —
			// `hub.send(...)` where hub is a field, not a module. Only the first
			// segment can be a field: `cmd.action.isEmpty()` reads through the same
			// receiver as `cmd` does.
			if e.Module != "" {
				head := e.Module
				if dot := strings.Index(head, "."); dot >= 0 {
					head = head[:dot]
				}
				if fieldNames[head] && !scopes.has(head) {
					e.Module = "self." + e.Module
				}
			}
			// An unqualified call naming a sibling method is a call on the same
			// receiver, so `commandGuard(id)` inside a method means
			// `self.commandGuard(id)`.
			if e.Module == "" && methodNames[e.Name] && !scopes.has(e.Name) {
				e.Module = "self"
			}
		}
		return nil
	}

	walkStmtsScoped(body, scopes.enter, stmtFn, exprFn)
}

func walkProgramExprs(program *ast.Program, fn func(ast.Expr) ast.Expr) {
	for i := range program.GlobalLets {
		program.GlobalLets[i].Value = walkExpr(program.GlobalLets[i].Value, fn)
	}
	for i := range program.Functions {
		walkStmts(program.Functions[i].Body, fn)
	}
}

func walkStmts(stmts []ast.Stmt, fn func(ast.Expr) ast.Expr) {
	walkStmtsWith(stmts, nil, fn)
}

// A walker carries both callbacks through the whole traversal. They used to be
// passed as separate arguments, which lost stmtFn the moment an expression
// contained statements: a spawn block's body was visited with the statement
// callback dropped. Holding them together makes that impossible to reintroduce.
type walker struct {
	stmtFn func(ast.Stmt)
	exprFn func(ast.Expr) ast.Expr
	// inFrame stops the traversal at a nested function body — a lambda, or a
	// spawn. Those statements run in another frame, and on another thread for a
	// spawn, so an analysis about what happens in *this* call must not read
	// them as if they were inline.
	inFrame bool
	// scope, when non-nil, is called on entering each block with the names that
	// block's header binds — a foreach variable, a catch binding, a switch
	// case's pattern names, a lambda's parameters — and returns what to call on
	// leaving it. A `let` inside the block arrives through stmtFn as before.
	//
	// It lives here because only the walker knows every place a name can be
	// bound. Each pass that modelled scope on its own missed some of them: the
	// method field rewriter knew only parameters and `let`, so a foreach
	// variable named like a field read the field.
	scope func(names []string) (leave func())
}

// scoped walks body as a block that binds names.
func (w *walker) scoped(names []string, body func()) {
	if w.scope == nil {
		body()
		return
	}
	leave := w.scope(names)
	body()
	leave()
}

// patternBinds is what a switch case binds: the names in its payload patterns,
// without the `_` that binds nothing.
func patternBinds(values []ast.Expr) []string {
	var names []string
	for _, v := range values {
		if pat, ok := v.(*ast.EnumPatternExpr); ok {
			for _, b := range pat.Binds {
				if b != "_" {
					names = append(names, b)
				}
			}
		}
	}
	return names
}

// stmtFn, when non-nil, runs on each statement before its children — assignment
// targets are plain strings rather than expressions, so a rewrite needs it.
func walkStmtsWith(stmts []ast.Stmt, stmtFn func(ast.Stmt), exprFn func(ast.Expr) ast.Expr) {
	(&walker{stmtFn: stmtFn, exprFn: exprFn}).stmts(stmts)
}

// walkStmtsScoped is walkStmtsWith with a scope callback, for a pass that has to
// know which names are local at each point. See walker.scope.
func walkStmtsScoped(stmts []ast.Stmt, scope func([]string) func(), stmtFn func(ast.Stmt), exprFn func(ast.Expr) ast.Expr) {
	(&walker{stmtFn: stmtFn, exprFn: exprFn, scope: scope}).stmts(stmts)
}

func walkExpr(expr ast.Expr, fn func(ast.Expr) ast.Expr) ast.Expr {
	return (&walker{exprFn: fn}).expr(expr)
}

func (w *walker) stmts(stmts []ast.Stmt) {
	for _, stmt := range stmts {
		w.stmt(stmt)
	}
}

func (w *walker) stmt(stmt ast.Stmt) {
	if stmt == nil {
		return
	}
	if w.stmtFn != nil {
		w.stmtFn(stmt)
	}
	switch s := stmt.(type) {
	case *ast.ExprStmt:
		s.Expr = w.expr(s.Expr)
	case *ast.LetStmt:
		s.Value = w.expr(s.Value)
	case *ast.AssignStmt:
		s.Value = w.expr(s.Value)
	case *ast.IndexAssignStmt:
		s.Array = w.expr(s.Array)
		s.Index = w.expr(s.Index)
		s.Value = w.expr(s.Value)
	case *ast.FieldAssignStmt:
		s.Object = w.expr(s.Object)
		s.Value = w.expr(s.Value)
	case *ast.CompoundAssignStmt:
		s.Value = w.expr(s.Value)
	case *ast.DestructureLetStmt:
		s.Value = w.expr(s.Value)
	case *ast.ReturnStmt:
		s.Value = w.expr(s.Value)
	case *ast.IfStmt:
		s.Cond = w.expr(s.Cond)
		w.scoped(nil, func() { w.stmts(s.Then) })
		w.scoped(nil, func() { w.stmts(s.Else) })
	case *ast.WhileStmt:
		s.Cond = w.expr(s.Cond)
		w.scoped(nil, func() { w.stmts(s.Body) })
	case *ast.ForStmt:
		// The init's `let` belongs to the loop, not to what follows it.
		w.scoped(nil, func() {
			w.stmt(s.Init)
			s.Cond = w.expr(s.Cond)
			w.stmt(s.Post)
			w.stmts(s.Body)
		})
	case *ast.ForeachStmt:
		s.Iterable = w.expr(s.Iterable)
		var names []string
		for _, n := range []string{s.IndexVar, s.ValueVar} {
			if n != "" {
				names = append(names, n)
			}
		}
		w.scoped(names, func() { w.stmts(s.Body) })
	case *ast.SwitchStmt:
		s.Tag = w.expr(s.Tag)
		for i := range s.Cases {
			for j := range s.Cases[i].Values {
				s.Cases[i].Values[j] = w.expr(s.Cases[i].Values[j])
			}
			w.scoped(patternBinds(s.Cases[i].Values), func() { w.stmts(s.Cases[i].Body) })
		}
		w.scoped(nil, func() { w.stmts(s.Default) })
	case *ast.SendStmt:
		s.Target = w.expr(s.Target)
		s.Value = w.expr(s.Value)
	case *ast.ThrowStmt:
		s.Value = w.expr(s.Value)
	case *ast.TryCatchStmt:
		w.scoped(nil, func() { w.stmts(s.Body) })
		for i := range s.Catches {
			var names []string
			if s.Catches[i].VarName != "" {
				names = []string{s.Catches[i].VarName}
			}
			w.scoped(names, func() { w.stmts(s.Catches[i].Body) })
		}
		w.scoped(nil, func() { w.stmts(s.FinallyBody) })
	case *ast.DeferStmt:
		s.Expr = w.expr(s.Expr)
	case *ast.BlockStmt:
		w.scoped(nil, func() { w.stmts(s.Stmts) })
	}
}

func (w *walker) expr(expr ast.Expr) ast.Expr {
	if expr == nil {
		return nil
	}
	if w.exprFn != nil {
		if replacement := w.exprFn(expr); replacement != nil {
			return replacement
		}
	}
	switch e := expr.(type) {
	case *ast.CallExpr:
		e.Recv = w.expr(e.Recv)
		for i := range e.Args {
			e.Args[i] = w.expr(e.Args[i])
		}
	case *ast.BinaryExpr:
		e.Left = w.expr(e.Left)
		e.Right = w.expr(e.Right)
	case *ast.UnaryExpr:
		e.Operand = w.expr(e.Operand)
	case *ast.IndexExpr:
		e.Array = w.expr(e.Array)
		e.Index = w.expr(e.Index)
	case *ast.SliceExpr:
		e.Array = w.expr(e.Array)
		e.Start = w.expr(e.Start)
		e.End = w.expr(e.End)
	case *ast.ArrayLitExpr:
		for i := range e.Elems {
			e.Elems[i] = w.expr(e.Elems[i])
		}
	case *ast.ObjectLitExpr:
		for i := range e.Values {
			e.Values[i] = w.expr(e.Values[i])
		}
	case *ast.StructLitExpr:
		for i := range e.FieldValues {
			e.FieldValues[i] = w.expr(e.FieldValues[i])
		}
	case *ast.FieldAccessExpr:
		e.Object = w.expr(e.Object)
	case *ast.EnumCtorExpr:
		for i := range e.Args {
			e.Args[i] = w.expr(e.Args[i])
		}
	case *ast.StringInterpExpr:
		for i := range e.Parts {
			e.Parts[i] = w.expr(e.Parts[i])
		}
	case *ast.MatchExpr:
		e.Tag = w.expr(e.Tag)
		for i := range e.Arms {
			for j := range e.Arms[i].Patterns {
				e.Arms[i].Patterns[j] = w.expr(e.Arms[i].Patterns[j])
			}
			e.Arms[i].Body = w.expr(e.Arms[i].Body)
		}
	case *ast.LambdaExpr:
		if !w.inFrame {
			names := make([]string, 0, len(e.Params))
			for _, p := range e.Params {
				names = append(names, p.Name)
			}
			w.scoped(names, func() { w.stmts(e.Body) })
		}
	case *ast.SpawnExpr:
		if !w.inFrame {
			e.Call = w.expr(e.Call)
			w.scoped(nil, func() { w.stmts(e.Body) })
		}
	case *ast.ReceiveExpr:
		e.Source = w.expr(e.Source)
		if e.Timeout != nil {
			e.Timeout = w.expr(e.Timeout)
		}
	}
	return expr
}

// Renaming a shadowed name would rebind a local to a module-level value.
func withoutShadowed(names map[string]bool, fn *ast.Function) map[string]bool {
	shadowed := map[string]bool{}
	for _, p := range fn.Params {
		shadowed[p.Name] = true
	}
	collectDeclaredNames(fn.Body, shadowed)
	if len(shadowed) == 0 {
		return names
	}
	visible := make(map[string]bool, len(names))
	for name := range names {
		if !shadowed[name] {
			visible[name] = true
		}
	}
	return visible
}

// Block scoping is not modelled: a name declared in an inner block withholds the
// rename for the whole function, erring toward an "undefined" error over a
// silent rebinding. Every way of binding a name counts — the walker's scope
// callback reports the foreach variables, catch bindings, case patterns and
// lambda parameters, and stmtFn the `let`s. Only `let` and foreach used to.
func collectDeclaredNames(stmts []ast.Stmt, out map[string]bool) {
	scope := func(names []string) func() {
		for _, n := range names {
			out[n] = true
		}
		return func() {}
	}
	walkStmtsScoped(stmts, scope, func(st ast.Stmt) {
		if s, ok := st.(*ast.LetStmt); ok {
			if s.Name != "" {
				out[s.Name] = true
			}
			for _, n := range s.Names {
				out[n] = true
			}
		}
	}, func(expr ast.Expr) ast.Expr { return nil })
}

func containsExternal(list []ast.ExternalModule, name string) bool {
	for i := range list {
		if list[i].Name == name {
			return true
		}
	}
	return false
}

func containsInterface(list []ast.InterfaceDef, name string) bool {
	for i := range list {
		if list[i].Name == name {
			return true
		}
	}
	return false
}

type Instantiator struct {
	*parser.Parser
	Program *ast.Program
}

func (in Instantiator) InstantiateFunc(name string, args []ast.Type) (*ast.Function, []ast.StructDef, []ast.Function, error) {
	var fn *ast.Function
	var structs []ast.StructDef
	var err error
	if mg, ok := in.Program.ModuleGenerics[name]; ok {
		fn, structs, err = in.instantiateModuleFunc(name, mg, args)
	} else {
		fn, structs, err = in.Parser.InstantiateFunc(name, args)
		if err == nil && fn != nil {
			renameModuleRefs(fn, in.Program.ModuleAliases)
		}
	}
	if err != nil {
		return nil, nil, nil, err
	}
	return fn, structs, in.instanceMethods(structs), nil
}

// InstantiateMethod builds one instantiation of a struct's generic method and
// flattens it as the struct's other methods were: in its module's scope for a
// module's struct. The functions returned are the method and the methods of
// any struct its signature or body instantiated.
func (in Instantiator) InstantiateMethod(owner *ast.StructDef, decl *ast.GenericDecl, args []ast.Type) (*ast.Function, []ast.Function, []ast.StructDef, error) {
	flat := parser.MangleGenericName(decl.Name, args)
	scope := in.Program.ModuleScopes[decl.Module]
	if decl.Module == "" {
		scope = nil
	}
	// An instance another file's parser built is already the program's; this
	// parser has to know it too, or it would build it a second time.
	built := map[string]bool{}
	for _, sd := range in.Program.Structs {
		built[sd.Name] = true
		in.Parser.AddStructName(sd.Name)
	}
	fn, made, err := in.Parser.InstantiateMethod(decl, args, flat, scope)
	if err != nil {
		return nil, nil, nil, err
	}
	var structs []ast.StructDef
	for _, sd := range made {
		if !built[sd.Name] {
			structs = append(structs, sd)
		}
	}

	// Only the new method is flattened, but a bare call in its body to any of
	// the struct's methods still means the receiver's, so every name is known.
	sd := *owner
	sd.Methods = []ast.Function{*fn}
	sd.GenericMethods = append([]ast.GenericDecl(nil), owner.GenericMethods...)
	for _, m := range owner.Methods {
		sd.GenericMethods = append(sd.GenericMethods, ast.GenericDecl{Name: m.Name})
	}
	var fns []ast.Function
	if scope != nil {
		fns = methodsInScope([]ast.StructDef{sd}, scope)
	} else {
		fns = flattenMethods([]ast.StructDef{sd})
		for i := range fns {
			renameModuleRefs(&fns[i], in.Program.ModuleAliases)
		}
	}
	return fn, append(fns, in.instanceMethods(structs)...), structs, nil
}

// instanceMethods makes the methods of structs an instantiation built: a module
// struct's in its module's scope, and listed under that module.
func (in Instantiator) instanceMethods(structs []ast.StructDef) []ast.Function {
	var fns []ast.Function
	for _, sd := range structs {
		scope := in.Program.ModuleScopes[sd.Module]
		if sd.Module == "" || scope == nil {
			fns = append(fns, flattenMethods([]ast.StructDef{sd})...)
			continue
		}
		if in.Program.StructModule == nil {
			in.Program.StructModule = map[string]string{}
		}
		in.Program.StructModule[sd.Name] = sd.Module
		fns = append(fns, methodsInScope([]ast.StructDef{sd}, scope)...)
	}
	return fns
}

// flattenMethods makes the method functions of structs an instantiation built,
// the way FlattenStructMethods makes the program's.
func flattenMethods(structs []ast.StructDef) []ast.Function {
	var fns []ast.Function
	for _, sd := range structs {
		// Flattened as its own module, which FlattenStructMethods would
		// otherwise pass over as another module's instance.
		tmp := &ast.Program{Structs: []ast.StructDef{sd}, Module: sd.Module}
		FlattenStructMethods(tmp)
		fns = append(fns, tmp.Functions...)
	}
	return fns
}

func RenameCCollisions(program *ast.Program) {
	taken := map[string]bool{}
	for _, fn := range program.Functions {
		taken[fn.Name] = true
	}
	for _, gl := range program.GlobalLets {
		taken[gl.Name] = true
	}
	renameShadowedFunctions(program, taken)
	renames := map[string]string{}
	pick := func(name string) {
		if name == "main" || !cLibraryNames[name] {
			return
		}
		to := "dx_" + name
		for taken[to] || cLibraryNames[to] {
			to += "_"
		}
		taken[to] = true
		renames[name] = to
	}
	for _, fn := range program.Functions {
		pick(fn.Name)
	}
	for _, gl := range program.GlobalLets {
		pick(gl.Name)
	}
	if len(renames) == 0 {
		return
	}
	names := make(map[string]bool, len(renames))
	for k := range renames {
		names[k] = true
	}
	rename := func(name string) string { return renames[name] }
	for i := range program.Functions {
		fn := &program.Functions[i]
		visible := withoutShadowed(names, fn)
		for _, stmt := range fn.Body {
			renameInStmt(stmt, visible, nil, rename)
		}
		if to, ok := renames[fn.Name]; ok {
			fn.Name = to
		}
	}
	for i := range program.GlobalLets {
		gl := &program.GlobalLets[i]
		if gl.Value != nil {
			renameInStmt(&ast.ExprStmt{Expr: gl.Value}, names, nil, rename)
		}
		if to, ok := renames[gl.Name]; ok {
			gl.Name = to
		}
	}
}

const (
	shadowNone = iota
	shadowValue
	shadowCallable
)

func renameShadowedFunctions(program *ast.Program, taken map[string]bool) {
	funcs := map[string]bool{}
	for _, fn := range program.Functions {
		if fn.Name != "main" {
			funcs[fn.Name] = true
		}
	}
	kinds := make([]map[string]int, len(program.Functions))
	renames := map[string]string{}
	for i := range program.Functions {
		kinds[i] = shadowKinds(&program.Functions[i], funcs)
		for name, kind := range kinds[i] {
			if kind == shadowValue && renames[name] == "" {
				to := "dx_" + name
				for taken[to] || cLibraryNames[to] {
					to += "_"
				}
				taken[to] = true
				renames[name] = to
			}
		}
	}
	if len(renames) == 0 {
		return
	}
	for i := range program.Functions {
		fn := &program.Functions[i]
		walkStmtsWith(fn.Body, func(ast.Stmt) {}, func(expr ast.Expr) ast.Expr {
			switch e := expr.(type) {
			case *ast.CallExpr:
				if to, ok := renames[e.Name]; ok && e.Module == "" && kinds[i][e.Name] != shadowCallable {
					e.Name = to
				}
			case *ast.Ident:
				if to, ok := renames[e.Name]; ok && kinds[i][e.Name] == shadowNone {
					e.Name = to
				}
			}
			return nil
		})
		if to, ok := renames[fn.Name]; ok {
			fn.Name = to
		}
	}
	for i := range program.GlobalLets {
		if program.GlobalLets[i].Value == nil {
			continue
		}
		walkStmtsWith([]ast.Stmt{&ast.ExprStmt{Expr: program.GlobalLets[i].Value}}, func(ast.Stmt) {}, func(expr ast.Expr) ast.Expr {
			switch e := expr.(type) {
			case *ast.CallExpr:
				if to, ok := renames[e.Name]; ok && e.Module == "" {
					e.Name = to
				}
			case *ast.Ident:
				if to, ok := renames[e.Name]; ok {
					e.Name = to
				}
			}
			return nil
		})
	}
}

func shadowKinds(fn *ast.Function, funcs map[string]bool) map[string]int {
	kinds := map[string]int{}
	note := func(name string, t ast.Type, known bool) {
		if !funcs[name] {
			return
		}
		if !known || t == ast.TypeInferred || ast.IsFuncType(t) {
			kinds[name] = shadowCallable
		} else if kinds[name] != shadowCallable {
			kinds[name] = shadowValue
		}
	}
	for _, p := range fn.Params {
		note(p.Name, p.Type, true)
	}
	scope := func(names []string) func() {
		for _, n := range names {
			note(n, ast.TypeInferred, false)
		}
		return func() {}
	}
	walkStmtsScoped(fn.Body, scope, func(st ast.Stmt) {
		if s, ok := st.(*ast.LetStmt); ok {
			if s.Name != "" {
				note(s.Name, s.Type, true)
			}
			for _, n := range s.Names {
				note(n, s.Type, true)
			}
		}
	}, func(expr ast.Expr) ast.Expr { return nil })
	return kinds
}

// ProjectFiles is the main file and every user module it reaches that belongs
// to the project: under the directory holding dex.mod, or the main file's own
// directory without one. A dependency in the module cache, or a library
// replaced to a path outside the project, is somebody else's source.
func ProjectFiles(filename string, imports []ImportRef) []string {
	sourceDir, _ := filepath.Abs(filepath.Dir(filename))
	mod, _ := FindMod(sourceDir)
	root := sourceDir
	if mod != nil {
		root = mod.Dir
	}

	files := []string{filename}
	for abs := range moduleIdentities(mod, imports, sourceDir) {
		if rel, err := filepath.Rel(root, abs); err == nil && !strings.HasPrefix(rel, "..") {
			files = append(files, abs)
		}
	}
	sort.Strings(files[1:])
	return files
}

// mergeModuleGenerics adds a module's generic functions to the program's
// templates under their flat names, keeping what an instantiation needs to read
// the template as the module would have.
func mergeModuleGenerics(program, modProgram *ast.Program, scope *ast.ModuleScope) {
	for _, gd := range modProgram.GenericFuncs {
		flat := scope.Module + "_" + gd.Name
		if program.ModuleGenerics == nil {
			program.ModuleGenerics = map[string]*ast.ModuleGeneric{}
		}
		program.ModuleGenerics[flat] = &ast.ModuleGeneric{ModuleScope: scope, Decl: gd}
		merged := gd
		merged.Name = flat
		program.GenericFuncs = append(program.GenericFuncs, merged)
	}
}

// instantiateModuleFunc re-parses a module's template as that module, then
// renames and prefixes the body the way resolveModuleFile does the module's
// ordinary functions: its imports by the module's names, its own functions and
// globals to their flat names.
func (in Instantiator) instantiateModuleFunc(name string, mg *ast.ModuleGeneric, args []ast.Type) (*ast.Function, []ast.StructDef, error) {
	fn, structs, err := in.Parser.InstantiateDecl(&mg.Decl, args, parser.MangleGenericName(name, args), mg.ModuleScope)
	if err != nil || fn == nil {
		return fn, structs, err
	}

	renameModuleRefs(fn, mg.Renames)
	visible := withoutShadowed(mg.OwnNames, fn)
	for _, stmt := range fn.Body {
		prefixCallsInStmt(stmt, mg.Module, visible)
	}
	return fn, structs, nil
}

// registerStructTemplates captures a module's generic structs, with the import
// names and stdlib types an instance of one is read by.
func registerStructTemplates(mod *Mod, tokens []token.Token, module, filePath string, ids map[string]string) {
	decls := parser.CaptureGenericStructs(tokens, module)
	if len(decls) == 0 {
		return
	}

	refs := ExtractImports(tokens)
	dir := filepath.Dir(filePath)
	aliases, _ := fileAliases(mod, refs, dir, filePath, ids)
	paths := make([]string, 0, len(refs))
	for _, ref := range refs {
		paths = append(paths, ref.Path)
	}
	scope := &ast.ModuleScope{
		Module:   module,
		Aliases:  aliases,
		Imports:  fileImports(mod, refs, dir, ids),
		StdTypes: stdlib.ModuleTypesForImports(paths),
	}
	for _, decl := range decls {
		parser.RegisterModuleStructTemplate(decl, scope)
	}
}
