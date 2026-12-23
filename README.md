# bifrost

Bifrost: Yggdrasil's integrations, starting with its task tracker adapters

Part of [Yggdrasil](https://github.com/ouroboric-dev/yggdrasil), the agentic factory by
[Ouroboric](https://github.com/ouroboric-dev/ouroboric). Work on it from the Yggdrasil umbrella,
which holds every component as a submodule and builds them together through `go.work`.

## Build and test

```bash
go test ./...
go vet ./...
```

## Docs

- Architecture: [docs/architecture.md](docs/architecture.md)
- Design: <https://github.com/ouroboric-dev/yggdrasil/blob/main/docs/1-product/design/2026-12-22-tracker-adapters-design.md>

## Contributing

Run `uvx pre-commit install` once after cloning, so `gitleaks` checks each commit for secrets.

## Licence

Code is AGPL-3.0-only. `docs/`, this README and `AGENTS.md` are CC-BY-4.0. See `REUSE.toml`.
