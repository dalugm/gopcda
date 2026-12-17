# Working on gopcda

## Code and documentation

- Keep the root package `opcda` usable as a library. Return errors to callers.
  Leave logging, environment variables and terminal output to `cmd/` or the caller.
- Write documentation, comments and test names in English. Use Go initialisms
  such as `CLSID`, `IPID` and `OID` consistently.
- Keep tests beside the implementation and NDR codecs in `*_wire.go`.
  For API changes, update callers, tests and relevant documentation together.
- Use the toolchain and dependencies in `go.mod`. Discuss module cache patches,
  vendoring, forks or `replace` directives before using them.

## Protocol and session rules

- Use the bound connection and IPID for `IOPCServer`. Other COM interfaces
  require their own `QueryInterface` result, IPID and RPC presentation context.
- Preserve NDR pointer deferral and array layout. Test wire changes with
  malformed and truncated responses and partial HRESULT failures.
- The `Connect` context controls setup only. Canceling an operation must leave
  reusable transports alive. Coordinate `Close` with in-flight operations and
  return cleanup errors.
- Serialize calls within each group and let queued callers cancel. Release
  registry and health locks before network calls.
- Preserve per-item errors, HRESULTs, quality and timestamps. Keep causes
  available to `errors.Is` and `errors.As`. A successful read does not
  guarantee good quality or a fresh sample.
- Never retry writes automatically. Preserve partial success and distinguish
  unsent writes from writes with unknown outcomes.

## Validation

Run focused tests while editing. Before committing code, run these checks
with golangci-lint v2 and the Go version in `go.mod`.

```sh
golangci-lint fmt ./...
golangci-lint run ./...
go test -race ./...
go build ./...
git diff --check
```

The [justfile](justfile) provides `just fmt`, `just check` and `just fuzz`.
Keep lint checks enabled. Any `nolint` must name the rule and explain why.

Default tests run offline. Live tests are read-only. For a live run, set
the [NTLM connection variables](docs/cli.md#connection-settings) with a
CLSID and supply exactly 1,000 full ItemIDs, one per line.

```sh
OPCDA_LIVE=1 OPCDA_ITEMS_FILE=items.txt go test -run '^TestLivePersistentRead$' -v -count=1 .
```

Keep credentials, real point lists and generated artifacts out of commits.
Distinguish offline tests, live runs and user-reported results.
