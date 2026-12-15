# Contributing to gogpu/editor

Thank you for your interest in contributing to gogpu/editor!

## Prerequisites

The required Go version is stated once in the [README](README.md); `go.mod` is the source of truth for tooling.

## Building & Testing

```bash
go build ./...                   # build all packages
go test ./...                    # run all tests
go test -v -run TestName         # run a single test
go test -cover ./...             # check coverage
go test -bench=. -benchmem ./... # run benchmarks
golangci-lint run --timeout=5m   # lint
```

## Code Style

- Run `go fmt ./...` before every commit
- Follow standard Go naming conventions
- Exported types and functions must have doc comments
- `document/` and `schema/` depend on the Go standard library only
- Zero CGO

## Pull Request Workflow

1. Fork and create a feature branch:
   ```bash
   git checkout -b feat/my-feature
   ```
2. Make changes, add tests
3. Verify:
   ```bash
   go build ./...
   go test ./...
   golangci-lint run --timeout=5m
   ```
4. Push and open a pull request against `main`

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/):
```
feat: add the piece table byte store
fix: hold back a trailing CR at a read boundary
docs: update the architecture overview
```

## Changelog

Contributors never edit `CHANGELOG.md`. The maintainer writes the `[Unreleased]` entry with your credit
(`(#123, by @you)`) — as a separate commit or at release preparation.

## License

By contributing, you agree that your contributions will be licensed under the [MIT License](LICENSE).
