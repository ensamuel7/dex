package resolve

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ensamuel7/dex/ast"
	"github.com/ensamuel7/dex/stdlib"
)

const ModFileName = "dex.mod"

type Mod struct {
	File    string
	Dir     string
	Path    string
	Require map[string]string
	Replace map[string]string
	// Names maps the short name a require gives a module, `as savy`, to its
	// path, so `import "savy/route"` reads from that module.
	Names map[string]string
	// Dex is the oldest compiler the module builds with, from its `dex`
	// directive, as in "0.9.14"; empty when it names none. DexLine is the
	// directive's line, for an error that points at it.
	Dex     string
	DexLine int
}

var (
	modPathRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]*(/[A-Za-z0-9._~-]+)*$`)
	versionRe = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
)

func IsModulePath(path string) bool {
	first := path
	if i := strings.Index(path, "/"); i >= 0 {
		first = path[:i]
	}
	return first != "." && first != ".." && strings.Contains(first, ".")
}

func FindMod(dir string) (*Mod, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for {
		file := filepath.Join(abs, ModFileName)
		if src, err := os.ReadFile(file); err == nil {
			return ParseMod(file, string(src))
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return nil, nil
		}
		abs = parent
	}
}

func ParseMod(file, src string) (*Mod, error) {
	mod := &Mod{
		File:    file,
		Dir:     filepath.Dir(file),
		Require: map[string]string{},
		Replace: map[string]string{},
		Names:   map[string]string{},
	}
	errAt := func(line int, format string, args ...any) error {
		return fmt.Errorf("%s:%d: %s", file, line, fmt.Sprintf(format, args...))
	}

	block := ""
	scanner := bufio.NewScanner(strings.NewReader(src))
	for n := 1; scanner.Scan(); n++ {
		line := scanner.Text()
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}

		verb := block
		if block == "" {
			verb = fields[0]
			fields = fields[1:]
			if len(fields) == 1 && fields[0] == "(" && (verb == "require" || verb == "replace") {
				block = verb
				continue
			}
		} else if fields[0] == ")" && len(fields) == 1 {
			block = ""
			continue
		}

		switch verb {
		case "module":
			if mod.Path != "" {
				return nil, errAt(n, "module is declared twice")
			}
			if len(fields) != 1 || !modPathRe.MatchString(fields[0]) {
				return nil, errAt(n, "expected `module <path>`, as in module github.com/acme/app")
			}
			mod.Path = fields[0]

		case "dex":
			if mod.Dex != "" {
				return nil, errAt(n, "dex is declared twice")
			}
			if len(fields) != 1 {
				return nil, errAt(n, "expected `dex <version>`, the oldest compiler this module builds with, as in dex 0.9.14")
			}
			if !dexVersionRe.MatchString(fields[0]) {
				return nil, errAt(n, "%q is not a compiler version — write it as a release without the v, as in dex 0.9.14", fields[0])
			}
			mod.Dex, mod.DexLine = fields[0], n

		case "require":
			if len(fields) != 2 && !(len(fields) == 4 && fields[2] == "as") {
				return nil, errAt(n, "expected `require <module> <version>`, as in require github.com/acme/dexsqlite v1.0.0, optionally followed by `as <name>`")
			}
			path, version := fields[0], fields[1]
			if len(fields) == 4 {
				name := fields[3]
				if !shortNameRe.MatchString(name) {
					return nil, errAt(n, "%q cannot name a module — a name is letters, digits, - and _, starting with a letter", name)
				}
				if stdlib.Lookup(name) != nil {
					return nil, errAt(n, "%q is a standard library module, so `import \"%s/...\"` could not mean this one — choose another name", name, name)
				}
				if prev, dup := mod.Names[name]; dup {
					return nil, errAt(n, "%q already names %s", name, prev)
				}
				mod.Names[name] = path
			}
			if !modPathRe.MatchString(path) {
				return nil, errAt(n, "%q is not a module path", path)
			}
			if !versionRe.MatchString(version) {
				return nil, errAt(n, "%q is not a version — versions are git tags like v1.2.0", version)
			}
			if _, dup := mod.Require[path]; dup {
				return nil, errAt(n, "%s is required twice", path)
			}
			mod.Require[path] = version

		case "replace":
			if len(fields) != 3 || fields[1] != "=>" {
				return nil, errAt(n, "expected `replace <module> => <directory>`, as in replace github.com/acme/dexsqlite => ../dexsqlite")
			}
			path, target := fields[0], fields[2]
			if !modPathRe.MatchString(path) {
				return nil, errAt(n, "%q is not a module path", path)
			}
			if _, dup := mod.Replace[path]; dup {
				return nil, errAt(n, "%s is replaced twice", path)
			}
			if !strings.HasPrefix(target, ".") && !filepath.IsAbs(target) {
				return nil, errAt(n, "a replace names a local directory, written ./dir or ../dir — %q is neither", target)
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(mod.Dir, target)
			}
			mod.Replace[path] = filepath.Clean(target)

		default:
			return nil, errAt(n, "unknown directive %q — a dex.mod has module, dex, require and replace", verb)
		}
	}
	if block != "" {
		return nil, fmt.Errorf("%s: the %s ( block is never closed", file, block)
	}
	if mod.Path == "" {
		return nil, fmt.Errorf("%s: no module line — the first line is `module <path>`, as in module github.com/acme/app", file)
	}
	for path := range mod.Replace {
		if _, ok := mod.Require[path]; !ok {
			return nil, fmt.Errorf("%s: %s is replaced but not required — add `require %s v0.0.0` (any version, while it is replaced)", file, path, path)
		}
	}
	return mod, nil
}

func importFile(mod *Mod, fromDir, path string) (string, error) {
	if rest, ok := strings.CutPrefix(path, RootPrefix); ok {
		return rootFile(fromDir, path, rest)
	}
	if full, ok := mod.named(path); ok {
		local := filepath.Join(fromDir, path+".dx")
		if _, err := os.Stat(local); err == nil {
			return "", fmt.Errorf("import %q could be %s, which %s names, or the file %s — rename the folder, or the module's `as` in %s", path, full, ModFileName, local, ModFileName)
		}
		path = full
	}
	if !IsModulePath(path) {
		return filepath.Join(fromDir, path+".dx"), nil
	}
	if mod == nil {
		return "", fmt.Errorf("import %q names a module, and there is no %s here or above — create one with: dex mod init <module path>", path, ModFileName)
	}

	root, modulePath := "", ""
	if within(path, mod.Path) {
		root, modulePath = mod.Dir, mod.Path
	} else if m := longestPrefix(path, mod.Replace); m != "" {
		root, modulePath = mod.Replace[m], m
	} else if m := longestPrefix(path, mod.Require); m != "" {
		cache, err := ModCache()
		if err != nil {
			return "", err
		}
		dir := ModuleDir(cache, m, mod.Require[m])
		if _, err := os.Stat(dir); err != nil {
			return "", fmt.Errorf("import %q is in %s %s, which is not downloaded — run: dex mod download", path, m, mod.Require[m])
		}
		root, modulePath = dir, m
	} else {
		return "", fmt.Errorf("import %q is in no module %s requires — add it with: dex get %s", path, mod.File, path)
	}
	// Another module was written against some compiler. Asking before any of
	// its files is returned is what keeps an old compiler from failing inside
	// the package instead. The program's own module is checked once, up front,
	// by CheckMainCompiler.
	if modulePath != mod.Path {
		if err := checkModuleCompiler(root, modulePath); err != nil {
			return "", err
		}
	}

	rest := strings.TrimPrefix(strings.TrimPrefix(path, modulePath), "/")
	if rest == "" {
		rest = filepath.Base(modulePath)
	}
	return filepath.Join(root, filepath.FromSlash(rest)+".dx"), nil
}

func CheckModuleImports(imports []ImportRef, sourceDir, filename string) error {
	if err := CheckMainCompiler(sourceDir); err != nil {
		return err
	}
	mod, err := FindMod(sourceDir)
	if err != nil {
		return err
	}
	for _, ref := range expandedImports(mod, sourceDir, imports) {
		if _, named := mod.named(ref.Path); !named && !IsModulePath(ref.Path) {
			continue
		}
		if _, err := importFile(mod, sourceDir, ref.Path); err != nil {
			return posError(ast.Pos{File: filename, Line: ref.Line, Col: ref.Col}, err)
		}
	}
	return nil
}

// RootPrefix starts an import read from the root of the module the importing
// file belongs to: `@/app/controllers/users` is that module's own path followed
// by the rest, without having to spell the path out.
const RootPrefix = "@/"

// rootFile resolves an `@/` import against the dex.mod nearest the importing
// file, not the program's: a library's `@/response` is the library's, wherever
// the program reading it lives.
func rootFile(fromDir, path, rest string) (string, error) {
	owner, err := FindMod(fromDir)
	if err != nil {
		return "", err
	}
	if owner == nil {
		return "", fmt.Errorf("import %q starts at the project root, and there is no %s here or above to say where that is — create one with: dex mod init <module path>", path, ModFileName)
	}
	return filepath.Join(owner.Dir, filepath.FromSlash(rest)+".dx"), nil
}

func ImportFile(sourceDir, fromDir, path string) (string, error) {
	mod, err := FindMod(sourceDir)
	if err != nil {
		return "", err
	}
	return importFile(mod, fromDir, path)
}

func within(path, module string) bool {
	return path == module || strings.HasPrefix(path, module+"/")
}

func longestPrefix(path string, m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, k := range keys {
		if within(path, k) {
			return k
		}
	}
	return ""
}

func InitMod(dir, path string) (string, error) {
	if !modPathRe.MatchString(path) {
		return "", fmt.Errorf("%q is not a module path — a module is named by its URL, as in github.com/acme/app", path)
	}
	file := filepath.Join(dir, ModFileName)
	if _, err := os.Stat(file); err == nil {
		return "", fmt.Errorf("%s already exists", file)
	}
	// A new module records the compiler it is started with, as `go mod init`
	// writes the go line, so it says what it needs from its first release. A
	// compiler built straight from a checkout has no version to record.
	content := "module " + path + "\n"
	if core, _, _ := strings.Cut(compilerVersion, "-"); dexVersionRe.MatchString(core) {
		content += "\ndex " + core + "\n"
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		return "", err
	}
	return file, nil
}

var shortNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// named turns an import whose first segment is a require's short name into the
// module path it stands for: "savy/route" into
// "github.com/ensamuel7/savy/route".
func (m *Mod) named(path string) (string, bool) {
	if m == nil {
		return "", false
	}
	first, rest, _ := strings.Cut(path, "/")
	module, ok := m.Names[first]
	if !ok {
		return "", false
	}
	if rest == "" {
		return module, true
	}
	return module + "/" + rest, true
}
