# dexlang-mcp

An MCP server that lets an AI agent write [Dex](https://github.com/ensamuel7/dex) without anyone installing it first. On first start it downloads the matching `dex` release into `~/.dex/mcp/` and runs `dex mcp`.

```json
{
  "mcpServers": {
    "dex": { "command": "npx", "args": ["-y", "dexlang-mcp"] }
  }
}
```

In Claude Code: `claude mcp add dex -- npx -y dexlang-mcp`, or install the plugin, which also teaches the agent when to use it:

```
/plugin install dex --marketplace ensamuel7/dex
```

## Tools

| Tool | What it does |
|---|---|
| `check` | Type-check and lint a file or snippet, without building |
| `run` | Build and run a program, with a timeout |
| `test` | Run `*_test.dx` files |
| `format` | Format a file in place, or return formatted code |
| `docs` | Search the language reference |
| `stdlib` | List stdlib modules, or one module's signatures |
| `mod` | `init`, `get`, `download`, `verify`, `tidy` |

`check`, `format`, `docs` and `stdlib` need nothing else. `run` and `test` compile C, so the machine needs `cc` or `clang` (on macOS, `xcode-select --install`).

macOS and Linux, amd64 or arm64. Set `DEX_PATH` to use a `dex` you already have.
