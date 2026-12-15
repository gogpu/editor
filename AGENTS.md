# AGENTS.md — gogpu/editor

> Pure Go text and code editor widget for Go desktop and WASM applications. Zero CGO.

## What is gogpu/editor

`gogpu/editor` is a reusable native text and code editor widget for Go — the Monaco Editor of the Go
ecosystem. Rendering goes through [gogpu/gg](https://github.com/gogpu/gg); the widget integrates with
[gogpu/ui](https://github.com/gogpu/ui).

**Status:** early development. The architecture is designed around a three-layer document model (piece
table over fixed 64 KiB chunks, persistent B-tree, ChangeSet) and `document/` is the first public package
being built. There is no importable API yet.

## Build & Test

```bash
go build ./...
go test ./...
go vet ./...
golangci-lint run --timeout=5m
```

## Architecture

```
editor/
├── document/     # Piece table + persistent B-tree, ChangeSet, undo/redo (stdlib only)
├── layout/       # Text layout engine, line breaking, styled runs
├── view/         # Editor widget, gutter, cursor, selection, minimap
├── input/        # Keyboard, mouse, IME
├── syntax/       # Syntax highlighting (TextMate, Tree-sitter)
└── lsp/          # Language Server Protocol client (future)
```

`document/` depends on the Go standard library only.

## Links

- GitHub: https://github.com/gogpu/editor
- Docs: https://pkg.go.dev/github.com/gogpu/editor
- Contributing: [CONTRIBUTING.md](CONTRIBUTING.md)
