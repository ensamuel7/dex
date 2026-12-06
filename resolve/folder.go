package resolve

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ensamuel7/dex/ast"
)

// IsFolderImport reports an import naming every file in a folder: "dir/*".
func IsFolderImport(path string) bool {
	return strings.HasSuffix(path, "/*")
}

// folderMembers lists the files directly in the folder a folder import names,
// by base name in byte order, so dated names sort oldest first. The folder is
// found by resolving a file in it, so every kind of import path works as it
// does for one file.
func folderMembers(mod *Mod, fromDir, path string) ([]string, error) {
	probe, err := importFile(mod, fromDir, strings.TrimSuffix(path, "*")+"_")
	if err != nil {
		return nil, err
	}
	entries, _ := os.ReadDir(filepath.Dir(probe))
	var bases []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".dx") {
			bases = append(bases, strings.TrimSuffix(e.Name(), ".dx"))
		}
	}
	if len(bases) == 0 {
		return nil, fmt.Errorf("no .dx files in %s", strings.TrimPrefix(strings.TrimSuffix(path, "/*"), RootPrefix))
	}
	sort.Strings(bases)
	return bases, nil
}

// memberRef is the ordinary import a folder import makes of one of its files.
// Its name is never written by anyone, so it cannot clash with one that is.
func memberRef(folder ImportRef, base string) ImportRef {
	name := []byte(base)
	for i, c := range name {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			name[i] = '_'
		}
	}
	return ImportRef{
		Path:  strings.TrimSuffix(folder.Path, "*") + base,
		Alias: folder.Alias + "__" + string(name),
		Line:  folder.Line,
		Col:   folder.Col,
	}
}

// expandFolders replaces each folder import with an import of every file in
// it, which is all that module resolution, identities and aliases ever see. The
// first malformed folder import is returned as an error, positioned in file,
// and left out of the result.
func expandFolders(mod *Mod, dir, file string, refs []ImportRef) ([]ImportRef, error) {
	var firstErr error
	out := make([]ImportRef, 0, len(refs))
	for _, ref := range refs {
		if !IsFolderImport(ref.Path) {
			out = append(out, ref)
			continue
		}
		bases, err := folderMembers(mod, dir, ref.Path)
		if err == nil && ref.Alias == "" {
			err = fmt.Errorf("a folder import is a value, so it needs a name: import \"%s\" as \"<name>\"", ref.Path)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = posError(ast.Pos{File: file, Line: ref.Line, Col: ref.Col}, err)
			}
			continue
		}
		for _, base := range bases {
			out = append(out, memberRef(ref, base))
		}
	}
	return out, firstErr
}

func expandedImports(mod *Mod, dir string, refs []ImportRef) []ImportRef {
	out, _ := expandFolders(mod, dir, "", refs)
	return out
}

// FolderFiles is the files a folder import names, for an editor.
func FolderFiles(sourceDir, fromDir, path string) ([]string, error) {
	mod, err := FindMod(sourceDir)
	if err != nil {
		return nil, err
	}
	bases, err := folderMembers(mod, fromDir, path)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(bases))
	for _, base := range bases {
		if file, err := importFile(mod, fromDir, memberRef(ImportRef{Path: path}, base).Path); err == nil {
			files = append(files, file)
		}
	}
	return files, nil
}

// export is a top-level function a module declares, as a folder import sees it.
type export struct {
	name    string
	private bool
	generic bool
}

func moduleExports(modProgram *ast.Program) []export {
	var out []export
	for _, fn := range modProgram.Functions {
		if fn.Name != "main" {
			out = append(out, export{name: fn.Name, private: fn.IsPrivate})
		}
	}
	for _, gd := range modProgram.GenericFuncs {
		out = append(out, export{name: gd.Name, generic: true})
	}
	return out
}

// folderValues gives each folder import of one file its value: a module-level
// constant array, one element per file in name order, of a struct holding the
// file's name and a function value for each function every file declares
// alike. It is built from ordinary declarations, so the checker and codegen
// see a const and struct literals naming functions.
func (r *resolver) folderValues(prog *ast.Program, module string, refs []ImportRef, dir, file string) error {
	byName := map[string]*ast.Function{}
	for i := range r.program.Functions {
		byName[r.program.Functions[i].Name] = &r.program.Functions[i]
	}
	taken := map[string]bool{}
	for _, ref := range refs {
		if !IsFolderImport(ref.Path) {
			taken[LocalName(ref)] = true
		}
	}
	for _, ref := range refs {
		if !IsFolderImport(ref.Path) {
			continue
		}
		pos := ast.Pos{File: file, Line: ref.Line, Col: ref.Col}
		if taken[ref.Alias] {
			return posError(pos, fmt.Errorf("two imports are both named '%s' — give one another name", ref.Alias))
		}
		taken[ref.Alias] = true
		bases, err := folderMembers(r.mod, dir, ref.Path)
		if err != nil {
			return posError(pos, err)
		}
		members := make([]folderMember, 0, len(bases))
		for _, base := range bases {
			mref := memberRef(ref, base)
			target, err := importFile(r.mod, dir, mref.Path)
			if err != nil {
				return posError(pos, err)
			}
			abs, err := filepath.Abs(target)
			if err != nil {
				return posError(pos, err)
			}
			if !r.visited[abs] {
				return posError(pos, fmt.Errorf("%s imports this file back, so a folder import of it cannot list its functions", base))
			}
			members = append(members, folderMember{base: base, id: r.identity(abs, mref), exports: r.exports[abs]})
		}
		def, err := folderStruct(module, ref, members, byName)
		if err != nil {
			return posError(pos, err)
		}
		structType := ast.RegisterStructType(def)
		prog.Structs = append(prog.Structs, def)
		lits := make([]ast.Expr, len(members))
		for i, m := range members {
			names := []string{"name"}
			values := []ast.Expr{&ast.StringLit{Pos: pos, Value: m.base}}
			for _, f := range def.Fields[1:] {
				names = append(names, f.Name)
				values = append(values, &ast.Ident{Pos: pos, Name: m.id + "_" + f.Name})
			}
			lits[i] = &ast.StructLitExpr{Pos: pos, Name: def.Name, FieldNames: names, FieldValues: values}
		}
		prog.GlobalLets = append(prog.GlobalLets, ast.LetStmt{
			Pos:     pos,
			Name:    ref.Alias,
			Type:    ast.ArrayTypeOf(structType),
			Value:   &ast.ArrayLitExpr{Pos: pos, ElemType: structType, Elems: lits},
			IsConst: true,
		})
	}
	return nil
}

type folderMember struct {
	base    string
	id      string
	exports []export
}

// folderStruct is the element type of a folder import: `name`, then a field
// for each public, non-generic function every member declares with the same
// signature, in the first member's order. A function only some declare alike
// is recorded in Absent with the reason, which the checker reports at a use.
func folderStruct(module string, ref ImportRef, members []folderMember, funcs map[string]*ast.Function) (ast.StructDef, error) {
	def := ast.StructDef{
		Name:    ast.QualifiedStructName(module, ref.Alias+"__Module"),
		Module:  module,
		Display: ref.Path,
		Fields:  []ast.StructField{{Name: "name", Type: ast.TypeString}},
		Absent:  map[string]string{},
	}
	var order []string
	seen := map[string]bool{}
	for _, m := range members {
		for _, e := range m.exports {
			if !seen[e.name] {
				seen[e.name] = true
				order = append(order, e.name)
			}
		}
	}
	for _, name := range order {
		var missing, private, generic []string
		types := make([]ast.Type, len(members))
		for i, m := range members {
			found := false
			for _, e := range m.exports {
				if e.name != name {
					continue
				}
				found = true
				switch {
				case e.generic:
					generic = append(generic, m.base)
				case e.private:
					private = append(private, m.base)
				default:
					if fn := funcs[m.id+"_"+name]; fn != nil {
						params := make([]ast.Type, len(fn.Params))
						for j, p := range fn.Params {
							params[j] = p.Type
						}
						types[i] = ast.FuncTypeOf(params, fn.ReturnType)
					}
				}
			}
			if !found {
				missing = append(missing, m.base)
			}
		}
		var reasons []string
		if len(missing) > 0 {
			verb := "has"
			if len(missing) > 1 {
				verb = "have"
			}
			reasons = append(reasons, fmt.Sprintf("%s %s no fn %s()", strings.Join(missing, ", "), verb, name))
		}
		if len(private) > 0 {
			reasons = append(reasons, fmt.Sprintf("%s declares %s() private", strings.Join(private, ", "), name))
		}
		if len(generic) > 0 {
			reasons = append(reasons, fmt.Sprintf("%s declares %s() generic", strings.Join(generic, ", "), name))
		}
		if len(reasons) == 0 {
			for i := 1; i < len(members); i++ {
				if types[i] != types[0] {
					reasons = append(reasons, fmt.Sprintf("%s() is %s in %s but %s in %s", name,
						ast.DisplayType(types[0]), members[0].base, ast.DisplayType(types[i]), members[i].base))
					break
				}
			}
		}
		if len(reasons) > 0 {
			def.Absent[name] = strings.Join(reasons, "; ")
			continue
		}
		if name == "name" {
			return def, fmt.Errorf("every file in %s declares fn name(), which the name of the file hides — rename the function", strings.TrimSuffix(ref.Path, "/*"))
		}
		def.Fields = append(def.Fields, ast.StructField{Name: name, Type: types[0]})
	}
	return def, nil
}

// expandFolderImports is expandFolders for the main program's parsed imports.
func expandFolderImports(mod *Mod, dir string, imports []ast.Import) ([]ast.Import, error) {
	out := make([]ast.Import, 0, len(imports))
	for _, imp := range imports {
		if !IsFolderImport(imp.Path) {
			out = append(out, imp)
			continue
		}
		refs, err := expandFolders(mod, dir, imp.Pos.File, []ImportRef{{Path: imp.Path, Alias: imp.Alias, Line: imp.Pos.Line, Col: imp.Pos.Col}})
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			out = append(out, ast.Import{Pos: imp.Pos, Path: ref.Path, Alias: ref.Alias})
		}
	}
	return out, nil
}
