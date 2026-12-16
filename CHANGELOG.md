# Changelog

## Unreleased

- Added explicit anonymous RPC via `ServerConfig.AuthMode` and
  `OPCDA_AUTH=anonymous`. This mode has no RPC signing or encryption.
  Password-based NTLM remains the default and never falls back to anonymous
  access. Missing hosts and invalid credential combinations fail before dialing.
- Replaced `opcda resolve PROGID` with `opcda servers`, which lists registered
  OPC DA classes on the configured host without activating them. Each CLSID
  includes its OPCEnum DA categories in `registeredVersions`. The Go API
  adds `ListServers` and retains `ResolveProgID`. A known ProgID can still
  be supplied directly in `OPCDA_PROGID` when `OPCDA_CLSID` is unset.
- Fixed a panic when decoding NDR32 responses that reuse a pointer ID
  for incompatible types in VARIANTs or OPC item result arrays.
- Reading a BSTR or VARIANT array now fails if the NDR decoder treats
  independent elements as aliases. Previously a string could silently
  become empty.
- Added `Server.Capabilities` and `opcda capabilities` to check DA 2 and DA 3
  server interfaces on demand without creating groups or accessing items.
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
  an explicitly empty parent before connecting.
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
- Added `Server.WriteItemWithStatus` and `Group.WriteWithResults` to expose
  per-item write acknowledgements such as `OPC_S_CLAMP`. The CLI reports
  clamped writes in its JSON confirmation.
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
  [Automatic reconnection](README.md#automatic-reconnection)
- Added `Server.QueryOrganization` and `opcda browse --organization` to report
  whether the address space is flat or hierarchical without enumerating items.
- Fixed DCOM keepalive handling for browse enumerators, removed groups and
  expired ping sets. If fetching a browse batch fails, the error includes
  the batch number and the number of unique ItemIDs already received.
