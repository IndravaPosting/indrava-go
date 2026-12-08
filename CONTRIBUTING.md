# Contributing

Issues and pull requests are welcome.

- `operations_gen.go` is generated: do not edit it by hand. Edit `internal/gen/main.go` or `openapi.json`, then run `go generate ./...`.
- Run `go vet ./... && go test ./...` before opening a pull request. Tests use `httptest` and never call the real API.
- Keep the change small and say why it is needed.
