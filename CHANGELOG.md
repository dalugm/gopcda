# Changelog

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
