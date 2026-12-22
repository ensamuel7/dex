package mimalloc

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const Version = "3.7.2"

//go:embed LICENSE include src
var sources embed.FS

var exported = []string{
	"malloc", "calloc", "realloc", "free", "cfree", "strdup", "strndup",
	"posix_memalign", "aligned_alloc", "memalign", "valloc", "pvalloc",
	"malloc_usable_size", "malloc_size", "malloc_good_size", "reallocarray", "reallocarr", "reallocf",
	"free_sized", "free_aligned_sized", "vfree",
	"__libc_malloc", "__libc_calloc", "__libc_realloc", "__libc_free", "__libc_cfree",
	"__libc_memalign", "__libc_valloc", "__libc_pvalloc", "__posix_memalign",
	"_Znw*", "_Zna*", "_Zdl*", "_Zda*",
}

func flags(version string) []string {
	clang := strings.Contains(version, "clang")
	flags := []string{
		"-O3", "-DNDEBUG", "-DMI_MALLOC_OVERRIDE", "-DMI_DEFAULT_ALLOW_THP=0", "-fPIC",
		"-fvisibility=hidden", "-ftls-model=initial-exec", "-fno-builtin-malloc",
		"-Wno-unknown-pragmas", "-w",
	}
	if runtime.GOOS == "darwin" {
		flags = append(flags, "-DMI_OSX_ZONE=1", "-DMI_OSX_INTERPOSE=1")
	}
	if clang {
		flags = append(flags, "-mno-outline")
		if strings.Contains(version, "Apple") && runtime.GOARCH == "arm64" {
			flags = append(flags, "-Xclang", "-fno-split-cold-code")
		}
	}
	return flags
}

func Link(compiler string) ([]string, error) {
	obj, err := object(compiler)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "darwin" {
		return []string{obj}, nil
	}
	list := filepath.Join(filepath.Dir(obj), "exports.list")
	if _, err := os.Stat(list); err != nil {
		body := "{\n\t" + strings.Join(exported, ";\n\t") + ";\n};\n"
		tmp := list + ".tmp" + strconv.Itoa(os.Getpid())
		if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, list); err != nil {
			return nil, err
		}
	}
	return []string{obj, "-Wl,--dynamic-list=" + list}, nil
}

func object(compiler string) (string, error) {
	path, err := exec.LookPath(compiler)
	if err != nil {
		return "", err
	}
	version, _ := exec.Command(path, "--version").Output()
	cflags := flags(string(version))
	sum := sha256.Sum256([]byte(Version + "\x00" + path + "\x00" + string(version) + "\x00" + strings.Join(cflags, "\x00") + "\x00" + runtime.GOOS + "/" + runtime.GOARCH))
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "dex", "mimalloc-"+Version+"-"+hex.EncodeToString(sum[:8]))
	obj := filepath.Join(dir, "mimalloc.o")
	if _, err := os.Stat(obj); err == nil {
		return obj, nil
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, "build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := extract(tmp); err != nil {
		return "", err
	}
	out := filepath.Join(tmp, "mimalloc.o")
	args := append(slices.Clone(cflags), "-I"+filepath.Join(tmp, "include"), "-c", filepath.Join(tmp, "src", "static.c"), "-o", out)
	if msg, err := exec.Command(path, args...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("building mimalloc %s: %v\n%s", Version, err, msg)
	}
	if err := os.Rename(out, obj); err != nil {
		return "", err
	}
	return obj, nil
}

func extract(dst string) error {
	return fs.WalkDir(sources, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dst, p)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		b, err := sources.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0644)
	})
}
