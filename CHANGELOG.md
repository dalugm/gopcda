# Changelog

## Unreleased

### Breaking Go API changes

| Previous call or field | Replacement |
| --- | --- |
| `ServerConfig.Password` in JSON | Set `cfg.Password` directly. JSON encoding and decoding now ignore this field. |
| `server.GetServerStatus(ctx)` | `server.Status(ctx)` |
| `ServerStatus.State` as `int` | `opcda.ServerState` (underlying `uint16`). Compare with `opcda.ServerRunning` and the other named states. |
| `server.BrowseItemIDs(ctx)` | `server.BrowseFlat(ctx, "")` for an unfiltered flat browse |
| `server.BrowseItemIDsFiltered(ctx, filter)` | `server.BrowseFlat(ctx, filter)` |
| `server.Close(ctx)` | `server.CloseContext(ctx)` for the same deadline, or `server.Close()` for the default 10-second timeout |
| `group.AddItems` returning `[]*opcda.Item` | `[]opcda.Item`. Update interface signatures and remove nil checks on individual entries. Keep checking `item.Error`. |
| `Item.ClientHandle` and `Item.ServerHandle` as `int` | Both handles are now `uint32`. |
| `Variant.Type`, `Array.ElementType`, `Item.CanonicalType`, `ItemProperty.DataType` and `VT*` constants | Use `opcda.VariantType` with `String()`, `IsArray()` and `IsByRef()`. Convert raw codes with `opcda.VariantType(code)`. |
| `Item.AccessRights`, `AccessRead` and `AccessWrite` | Use `opcda.AccessRights` with `CanRead()` and `CanWrite()`. Convert raw masks with `opcda.AccessRights(mask)`. |
| `group.Read(ctx, source)` | `group.ReadAll(ctx, source)`. Use `ReadItems` for an explicit selection. |
| `ReadResult.Value` as `any` | `ReadResult.Variant` of type `opcda.Variant`. Use `result.Variant.Value` for the Go payload or pass `result.Variant` to writes to preserve the VARTYPE. |
| `ItemProperty.Value` | `ItemProperty.Variant` preserves the returned type and payload. `DataType` still holds the advertised type. |
| Bare Go values in `VTVariant` arrays | Wrap each element in `opcda.Variant`. Homogeneous arrays still take plain payloads matching `ElementType`. |
| `err := server.WriteItem(ctx, id, value)` | `result, err := server.WriteItem(ctx, id, variant)` requires an `opcda.Variant`. A non-nil result confirms acknowledgement. |
| `group.Write(ctx, values)` | `group.WriteItems(ctx, requests)` takes `[]opcda.WriteRequest` and returns `([]opcda.WriteResult, error)` in request order. Every occurrence of a duplicate ItemID is rejected locally. |
| `result.SourceTimestampMs` | `result.SourceTimestamp.UnixMilli()`. The new UTC `time.Time` field retains 100 ns FILETIME precision. |
| `opcda.QualityIsGood(q)`, `QualityIsBad(q)`, `QualityIsUncertain(q)` | `q.IsGood()`, `q.IsBad()`, `q.IsUncertain()` on `result.Quality`, now an unsigned 16-bit `opcda.Quality` |
| `opcda.QualityDescription(q)` | `q.Description()` |

### Other changes

- CLI `properties` reports the actual `variantType` alongside the advertised
  `dataType` and unwraps BYREF payloads in `value`.
- CLI `read`, `watch` and `write` add `variantType` alongside `type` to show
  the OPC VARTYPE. BYREF samples and explicit write types
  now expose the payload directly in `value`. Write confirmations describe
  the requested type and value.
- `ServerConfig` omits `Password` from `%#v` diagnostics.
- Both write methods expose `WriteClamped` when the server limits the output.
  The CLI reports `"clamped": true` in its confirmation.
- The CLI retains sub-millisecond precision in `timestamp` and continues to
  report Unix milliseconds in `timestampMs`.
- A repeated close returns the completed cleanup result even when the
  waiting caller's context is already canceled.
- Added explicit anonymous RPC via `ServerConfig.AuthMode` and
  `OPCDA_AUTH=anonymous`. This mode has no RPC signing or encryption.
  Password-based NTLM remains the default and never falls back to anonymous
  access. Missing hosts and invalid credential combinations fail before dialing.
- Replaced `opcda resolve PROGID` with `opcda servers`, which lists registered
  OPC DA classes on the configured host without activating them. Each CLSID
  includes its OPCEnum DA categories in `registeredVersions`. The Go API
  adds `ListServers` and retains `ResolveProgID`. A known ProgID can still
  be supplied directly in `OPCDA_PROGID` when `OPCDA_CLSID` is unset.
- Fixed NDR32 decoding when servers reuse nonzero pointer markers across
  OPC item results, BYREF values or BSTR and VARIANT array elements.
- Added `Server.Capabilities` and `opcda capabilities` to check DA 2 and DA 3
  server interfaces on demand without creating groups or accessing items.
  The Go fields for `IOPCBrowse` and `IOPCItemIO` are `DA3Browse` and `DA3ItemIO`.
  The CLI keeps the four boolean fields and adds an
  `availableInterfacesByVersion` object. Decoders that assume all top-level
  values are booleans must handle this field separately.
- Replaced `opcda poll` with `opcda watch [OPTIONS] ITEM_ID...`. Pass ItemIDs
  directly. File input and positional polling options have been removed.
  The default output is one JSON line per cycle. Use `--summary` for the
  previous timing and quality report.
- Added `Server.BrowseBranches`, `Server.BrowseLeaves` and the corresponding
  `opcda browse --branches` and `--leaves` options for one-level browsing on
  hierarchical DA2 servers. Both accept a parent branch ID and a server-side
  filter and return fully qualified IDs.
- Browse calls return `ErrBrowsePositionUnknown` when a move cannot be
  confirmed. Further enumeration requires a fresh session. The CLI rejects
  empty parent IDs, empty filters and disabled browse modes such as
  `--leaves=false` before connecting.
- Added `ServerConfig.BrowsePageSize` and CLI `OPCDA_BROWSE_PAGE_SIZE`.
  Browse requests 128 names per page by default, down from 500. It stops
  with an error after three consecutive full pages yield no new IDs.
- Added `ServerConfig.BatchSize` to limit items per group RPC, including
  registration during recovery. The default changed from 1,000 to 512.
  Set `BatchSize: 1000` to retain the previous limit. CLI `read` and `watch`
  accept `OPCDA_BATCH_SIZE`.
- Fixed automatic reconnection when an item property call reports a session
  failure or cleanup reports a disconnect after an item error or caller cancellation.
- `AddGroup` rejects invalid names and deadbands before waiting for reconnection.
- Fixed recovery when DCOM returns `RPC_E_INVALID_OBJECT` for an interface
  query on the activated OPC server object.
- If binding an activated interface fails, the client attempts to release the
  granted reference before closing the object transport.
- Fixed NTLM authentication with a domain-qualified username and an empty
  `ServerConfig.Domain`.
- Added validation of the object exporter and IPID before using or releasing queried
  interfaces, including partially successful group setup.
- Session teardown retries unconfirmed temporary group removals after single-item
  reads and writes. An acknowledged write is sent only once.
- Group cleanup accepts `OPC_S_INUSE` as confirmation that the server has
  marked the group for deletion and skips a second removal during teardown.
- Fixed writes of nested BYREF values and arrays at the 32-level VARIANT limit.
- Serialized calls on the shared `IOPCServer` connection to prevent concurrent
  requests from corrupting responses. Independent group reads can still overlap.
- Batch reads, additions and removals stop before the next RPC when canceled
  and preserve completed results. Recovery keeps each item's original rejection
  separate from failures in later registration batches.
- Group registration and reads retain per-item HRESULTs when `S_FALSE`
  omits the result array. `AddItems` also returns per-item errors for
  requests canceled before dispatch.
- Reduced allocations when registering items and polling persistent groups.

## v0.4.0 (2026-12-11)

- Added `ServerConfig.AutoReconnect` for opt-in recovery of an established
  session, its persistent groups and their registered items after a disconnect.
  Writes retain their original outcomes and are never replayed.
  [Automatic reconnection](docs/usage.md#automatic-reconnection)
- Added `Server.QueryOrganization` and `opcda browse --organization` to report
  whether the address space is flat or hierarchical without enumerating items.
- Fixed DCOM keepalive handling for browse enumerators, removed groups and
  expired ping sets. If fetching a browse batch fails, the error includes
  the batch number and the number of unique ItemIDs already received.
