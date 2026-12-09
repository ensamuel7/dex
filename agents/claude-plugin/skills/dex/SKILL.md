---
name: dex
description: Write, fix, run and test DexLang (Dex) code — .dx files, dex.mod projects, Savy apps. Use whenever a task touches a .dx file or asks for something in Dex, before writing any Dex.
---

# Writing Dex

Dex is a statically typed language that compiles to C. It looks like TypeScript and Go and is neither, so code written from memory of those languages usually fails to compile. The `dex` MCP server's tools hold the facts; use them instead of guessing.

## Workflow

1. **Look it up first.** `docs` with a query (`"foreach"`, `"optional struct"`, `"spawn channel"`, `"try catch"`) returns the reference sections. `stdlib` with a module name gives every function's exact signature.
2. **Write the code.**
3. **`check` after every edit.** It type-checks and lints without building and needs no C compiler. Fix every error before going on; the message names the line.
4. **`run` or `test` to see it work.** These build native code, so they need `cc` or `clang`. If that is missing, say so and carry on with `check`.
5. **`format`** before finishing, or let `run` do it (it formats the project's files first).

`check`, `run` and `format` take either `file` (relative to the project) or `code` (a whole program), so a snippet can be tried without writing a file.

## Things that differ from what you might expect

- `fn main(): void { ... }` — every function states its return type.
- Conditions take parentheses: `if (x > 1) { ... }`, `while (ok) { ... }`.
- `foreach (items as item) { ... }`, not `for item in items`.
- Output goes through a module: `import "fmt"` then `fmt.println("hi ${name}")`. There is no bare `print`.
- Variables are typed: `let count: int = 0`; `const` for immutable.
- `T?` is an optional; narrow it before use.
- Tests are `*_test.dx` files whose `main` uses `assert(...)`; a non-zero exit fails.
- Libraries come from `dex.mod`: use the `mod` tool (`get`, `tidy`) rather than editing `dex.sum`.

When unsure about any of these, `docs` is the authority, not this list.
