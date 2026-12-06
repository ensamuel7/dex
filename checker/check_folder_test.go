package checker

import (
	"strings"
	"testing"
)

func folderProject(main string) map[string]string {
	return map[string]string{
		"main.dx":                    main,
		"migrations/2026_01_01_a.dx": "fn up(): void {}\nfn down(): void {}\n",
		"migrations/2026_01_02_b.dx": "fn up(): void {}\nfn down(): void {}\nfn seed(): int { return 1 }\n",
		"migrations/2026_01_03_c.dx": "fn up(): void {}\nfn down(x: int): void {}\n",
		"migrations/2026_01_04_d.dx": "fn up(): void {}\nfn down(): void {}\nprivate fn seed(): int { return 2 }\n",
		"empty/readme.txt":           "not a module\n",
	}
}

func TestFolderImportCommonFields(t *testing.T) {
	err := checkProject(t, folderProject(`import "migrations/*" as "migrations"

fn main(): void {
    foreach (migrations as m) {
        let n: string = m.name
        m.up()
    }
}
`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFolderImportErrors(t *testing.T) {
	cases := []struct {
		name, main, want string
	}{
		{"no alias", `import "migrations/*"
fn main(): void {}
`, `a folder import is a value, so it needs a name: import "migrations/*" as "<name>"`},
		{"empty folder", `import "empty/*" as "e"
fn main(): void {}
`, "no .dx files in empty"},
		{"missing folder", `import "nowhere/*" as "e"
fn main(): void {}
`, "no .dx files in nowhere"},
		{"field only some files declare", `import "migrations/*" as "migrations"
fn main(): void {
    foreach (migrations as m) {
        let n: int = m.seed()
    }
}
`, "m.seed: 2026_01_01_a, 2026_01_03_c have no fn seed(); 2026_01_04_d declares seed() private"},
		{"field read as a value", `import "migrations/*" as "migrations"
fn main(): void {
    let f = migrations[0].seed
}
`, "2026_01_01_a, 2026_01_03_c have no fn seed()"},
		{"signatures differ", `import "migrations/*" as "migrations"
fn main(): void {
    migrations[0].down()
}
`, "down() is fn(): void in 2026_01_01_a but fn(int): void in 2026_01_03_c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkProject(t, folderProject(tc.main))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}
