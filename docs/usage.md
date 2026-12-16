# Usage guide

[Back to README](../README.md)

## Connection errors

Use `errors.Is(err, context.DeadlineExceeded)` for setup timeouts and
`errors.As` with `net.Error` for network timeouts. A deadline error can also come
from an internal RPC deadline while the caller's context is still active; it
does not by itself identify which timeout expired. Forwarding a setup deadline
to an independently owned transport may also produce `context.Canceled`;
the returned error preserves both causes, so check for a deadline first.
An `io.EOF` during binding is a closed connection, not evidence of a timeout.
Operation descriptions and underlying errors are preserved; do not classify
failures by matching error strings.

`ServerConfig.NetworkTimeout` sets the limit for TCP dialing and individual RPC
network interactions across activation, object interfaces and the object exporter.
Zero uses `opcda.DefaultNetworkTimeout` (10 seconds); negative durations are
invalid. For example, set `NetworkTimeout: 30 * time.Second` for slower responses.
The setting is not a total operation budget: use contexts to bound setup and
individual calls. Internal cleanup and keepalive deadlines are independent and
may expire sooner. Increasing the network limit does not extend those deadlines.

The application owns retries of the initial `Connect`. It can retry transient
setup failures with backoff until its task context is canceled and report
configuration or authentication failures separately. After setup succeeds,
`ServerConfig.AutoReconnect` enables automatic session recovery.

## Persistent groups

Group operation errors include the operation and group name, including failures
before an RPC is sent. They preserve causes for `errors.Is` and `errors.As`.
Wrapping the operation error does not change partial results or per-item errors;
inspect both when a call returns them together.

Use a persistent group for periodic reads and on-demand writes. Register items
once, then reuse the group's connections and server handles:

```go
group, err := server.AddGroup(ctx, "process", 500*time.Millisecond, 0)
if err != nil {
    return err
}
fmt.Println("Server update interval:", group.RevisedUpdateRate())

items, err := group.AddItems(ctx, []string{"Pump.Speed", "Tank.Level"})
if err != nil {
    return err
}
for _, item := range items {
    if item.Error != nil {
        return fmt.Errorf("add %s: %w", item.ItemID, item.Error)
    }
    fmt.Printf("%s: canonical type=0x%04X, readable=%t, writable=%t\n",
        item.ItemID, item.CanonicalType,
        item.AccessRights&opcda.AccessRead != 0,
        item.AccessRights&opcda.AccessWrite != 0)
}

values, err := group.Read(ctx, opcda.SourceCache) // Use SourceDevice to request a device read.
if err != nil {
    return err
}
for _, value := range values {
    if value.Error != nil {
        return fmt.Errorf("read %s: %w", value.ItemID, value.Error)
    }
    if opcda.QualityIsGood(value.Quality) {
        fmt.Println(value.ItemID, value.Value, value.SourceTimestampMs)
    }
}
```

Repeat `Read` on your application's timer with a per-call timeout. Calls within a
group are serialized with cancellable waiting; independent groups can operate
concurrently. There is no FIFO guarantee between concurrent callers. Use an
ordered application queue if write order matters.

Status queries and group creation and removal share one `IOPCServer`
connection. These RPCs run one at a time, including temporary group creation
and removal for single-item operations. Canceling a queued call leaves the
active RPC running.

Set `cfg.BatchSize` before calling `Connect` to limit items per RPC for
`AddItems`, `Read`, `ReadItems`, `Write`, `WriteWithResults` and `RemoveItems`.
Zero uses `opcda.DefaultBatchSize` (512). Positive sizes must fit in the
protocol's unsigned 32-bit item count. Choose a size your server can handle.
For example, `cfg.BatchSize = 256` sends 600 items in three requests within
one group. The same limit applies when restoring registrations after reconnecting.

Duplicate ItemIDs and repeated `AddItems` calls reuse existing handles without another RPC.
The library owns the registration cache; callers do not need a second one.
Successful entries include the server's `CanonicalType` (a VARTYPE, including
flags such as `VTArray`) and the raw `AccessRights` bitmask. Check `Item.Error`
before using handles or metadata. Unknown type codes and access-rights bits are
preserved. This metadata is a snapshot from registration; repeated `AddItems`
returns the cached snapshot. Modifying a returned `Item` does not change the
registration or the server's capabilities.

`AddItems` always returns a separate entry for each requested ID, including
duplicates. If the request fails before dispatch, each entry carries the
failure in `Item.Error`. Use `errors.Is` or `errors.As` to inspect the cause.

Some `S_FALSE` replies include a complete array of per-item HRESULTs and no
handles or values. Group registration and reads preserve each rejection in
that case. If the server also reports a successful item without its required
data, the call returns an operation error and stops before the next batch.

If the context is canceled between batches, the client stops before the next
RPC and preserves completed results. For `AddItems` and `RemoveItems`, use
`errors.Is` on the remaining item errors to check for `context.Canceled` or
`context.DeadlineExceeded`. A later batch failure never replaces an earlier
per-item rejection.

A requested update interval must be a positive whole number of milliseconds,
at most 4294967295ms. Fractional milliseconds are rejected instead of truncated.
The requested interval is not guaranteed:
inspect `RevisedUpdateRate()` and the returned timestamps. Cache polling frequency
does not establish the device's sampling frequency.

`ReadItems` reads a subset of registered items. If a later batch fails, `Read` and
`ReadItems` return earlier observations alongside the operation error, in request
order. Uncompleted registered items are omitted, not reported as missing or good.
Locally detected unregistered-item errors remain in the results. Always process
the results as well as the call error when partial observations matter.

`RemoveItems(ctx, itemIDs)` removes registrations from the existing group. It
returns a map keyed by distinct ItemID: nil means removed or already unregistered;
an error means removal was not confirmed. Confirmed removals are excluded from
future `Read` calls and may be registered again with `AddItems`. Per-item HRESULT
failures retain their handles. An operation error preserves earlier confirmed
removals but can leave remote state uncertain: close the group/session before
reuse. Removal does not delete server points or write device values.

`SetActive` changes the group's active state. `Remove(ctx)` releases a group;
`Server.Close(ctx)` cancels in-flight group operations, including removal, and
releases remaining groups and the activated server reference before closing the
session. Removed groups cannot be reused, even if the server later reuses their
handles. Persistent objects are kept alive
through DCOM ping sets. Cleanup failures are returned, not silently retried.
Server keepalive starts during connection setup, independently of group creation.
A failure to establish keepalive fails the connection. By default a later
keepalive failure is returned to the caller for explicit reconnection.
Cancellation before a ping-set update is dispatched leaves the session usable;
an update whose outcome is uncertain is treated as a keepalive failure.

## Automatic reconnection

Set `cfg.AutoReconnect = true` before calling `opcda.Connect(ctx, cfg)` to
enable recovery after the first successful connection. Initial setup still
returns its error directly. A terminal keepalive failure or a recognized
disconnect triggers recovery. After in-flight calls finish and the old session
closes, the worker immediately attempts to reconnect. If dialing or restoring
the connection fails, it cleans up the attempt and waits five seconds before
trying again. Closing the server interrupts this wait.
A network timeout on a persistent RPC connection can trigger recovery even
when the keepalive channel is healthy. Caller cancellation, an individual item
error and Bad quality alone do not trigger recovery. If cleanup reports an
explicit disconnect after a caller cancels, the client recovers the session
and returns both errors to the caller.

Keep using the original `*Server` and `*Group`. The worker recreates groups
with their requested update rate, deadband and last confirmed active state.
It registers their confirmed ItemIDs in order and uses the new server handles.
`Group.Read` includes entries rejected during restoration with their individual
errors. Successful entries remain readable. Use `AddItems` to retry rejected
items or obtain current handles and metadata. Previously returned `Item`
values describe the session in which they were obtained. A server rejection
affecting a whole group is returned by that group's operations.

An operation interrupted by disconnect returns its original results and error.
Later calls wait for recovery within their own contexts. Waiting writes that
expire report `ErrWriteNotAttempted`. An in-flight write with an unknown
outcome retains `ErrWriteOutcomeUnknown` and is never replayed. `Close(ctx)`
stops reconnect attempts and tears down the session.

## Writing values

Writes accept the value types below. Integers retain their exact bit width and
precision; no conversion through floating point occurs. Add each target item to the
group before writing:

```go
results, err := group.Write(ctx, map[string]any{
    "Pump.Speed": float32(12.5),
    "Tank.Level": float64(3.25),
})
for itemID, itemErr := range results {
    if itemErr != nil {
        fmt.Printf("%s: %v\n", itemID, itemErr)
    }
}
if err != nil {
    return err
}
```

Access rights returned by `AddItems` are a server hint, not a client-side write
authorization rule. Explicit writes use the server's current per-item HRESULT;
cached access rights never suppress a write request.
The presence of `AccessWrite` does not guarantee that the current account may
write, and `CanonicalType` does not guarantee that every value can be converted.

Always inspect both the result map and the call error: a nil call error does not
mean all items succeeded. The map contains every requested ItemID.
A returned entry with a nil error confirms
that item was acknowledged by the server. Batch writes are not transactions:
earlier batches may succeed before a later batch fails. Local validation failures
are reported per item; other valid items may still be written. Preflight and local
validation failures wrap `ErrWriteNotAttempted` and preserve the original cause.
This is distinct from `ErrWriteOutcomeUnknown`, where an RPC may have executed.

The library never retries writes automatically. A timeout or broken connection
can leave the outcome unknown. Verify the result before deciding whether to retry.
For occasional single-item writes, use `server.WriteItem(ctx, itemID, value)`.
Single-item validation and setup failures also wrap `ErrWriteNotAttempted`.
Neither method performs automatic readback or restores the previous value.

Use `WriteItemWithStatus` when the distinction between `WriteOK` and
`WriteClamped` matters. Both acknowledge the write. The returned status also
remains valid if a subsequent cleanup failure matches `ErrWriteAcknowledged`.
For a batch, `group.WriteWithResults(ctx, values)` returns one `ItemWriteResult`
per ItemID. Check each result's `Error` before inspecting its `Status`, including
when a later batch fails.

## Errors and data quality

Use `errors.Is` and `errors.As` instead of matching error text:

```go
var hr *opcda.HRESULTError
if errors.As(err, &hr) {
    fmt.Printf("%s: HRESULT 0x%08X, item %q\n", hr.Operation, hr.Code, hr.ItemID)
}
if errors.Is(err, opcda.ErrWriteOutcomeUnknown) {
    // The write may have executed. Verify before retrying.
}
```

| Error | Meaning |
| --- | --- |
| `*HRESULTError` | Server COM result, including the operation, raw code, and item ID when known |
| `ErrClosed` / `ErrGroupClosed` | Session or group is no longer available |
| `ErrItemNotRegistered` | The group has no handle for the requested item |
| `ErrWriteOutcomeUnknown` | A write was attempted but its outcome is uncertain |
| `ErrWriteNotAttempted` | No write RPC was attempted for the item |
| `ErrWriteAcknowledged` | A single-item write succeeded, but cleanup or CLI confirmation output failed |

Transport errors retain their causes. Context cancellation and deadline errors
remain available through `errors.Is`. Concurrent `Close` callers wait for the same
cleanup, can cancel their own wait, and receive the original cleanup result.
If the first caller's cleanup context is canceled or expires, `Close` returns its
context error and local connection teardown continues after in-flight operations unwind.
Remote cleanup may be incomplete. Later `Close` calls return the original result
without restarting cleanup or replaying remote reference releases.

`Item.Error`, `ReadResult.Error` and `ItemWriteResult.Error` are per-item errors. These fields are
excluded from JSON; applications should explicitly encode the error details they
need. Successful RPC calls can still return Bad or Uncertain quality. Preserve
quality codes and server-provided timestamps rather than treating every returned
value as a valid measurement.

Use `QualityIsGood`, `QualityIsBad`, and `QualityIsUncertain` for classification,
and `QualityDescription` for the standard class/sub-status description. These
helpers ignore vendor and limit bits; retain the original quality WORD for those
details. The library returns non-Good samples unchanged. Filtering, storage,
alerts, and connection recovery remain application decisions.

The library is silent: it does not initialize a logger, read logging environment
variables, or write to stdout/stderr. Logging and reconnection policy belong to the
calling application.

## Other operations

- `server.GetServerStatus(ctx)` queries server status with a per-call deadline.
- `server.Capabilities(ctx)` checks [four interfaces](#server-capabilities) on the activated server object.
- `server.QueryOrganization(ctx)` reports `flat` or `hierarchical` without enumerating items.
- `server.BrowseItemIDs(ctx)` returns sorted, unique ItemIDs from a flat browse.
- `server.BrowseItemIDsFiltered(ctx, filter)` passes a vendor-specific filter to the server. An empty filter browses all items.
- `server.BrowseBranches(ctx, parent, filter)` returns full IDs of immediate child branches. Use an empty parent for the root, or pass a previously returned branch ID.
- `server.BrowseLeaves(ctx, parent, filter)` returns full ItemIDs of immediate leaves. Both hierarchical methods return sorted, unique results. An empty filter selects all children of the requested kind.
- `server.ReadItem(ctx, itemID)` performs one synchronous device read using a temporary group.
- `server.ItemProperties(ctx, itemID)` reads advertised properties without creating a group.

### Server capabilities

`Capabilities` sends one `RemQueryInterface` request for all four interfaces
and releases the references it acquires. It caches the result for the current
session. After a reconnect, the next call queries the new server object.
`Connect` and other operations never trigger this check automatically.

| `ServerCapabilities` field | CLI JSON key | Defined in |
| --- | --- | --- |
| `BrowseAddressSpace` | `IOPCBrowseServerAddressSpace` | DA 1.0 and 2.0 |
| `ItemProperties` | `IOPCItemProperties` | DA 2.0 |
| `Browse` | `IOPCBrowse` | DA 3.0 |
| `ItemIO` | `IOPCItemIO` | DA 3.0 |

Check the returned error first. Only a per-interface `E_NOINTERFACE` means
that an interface is unavailable. A failed query or cleanup returns an
error and leaves the result uncached. Interface availability alone cannot
establish an exact DA revision, group capabilities or item access rights.

A server can expose interfaces from several DA versions. For example,
if `Browse` is true and `BrowseAddressSpace` is false, the server exposes
the DA 3.0 browsing interface but gopcda cannot browse it yet. See the
[supported operations](../README.md#opc-da-support).

### Browsing and item results

Set `cfg.BrowsePageSize` before calling `Connect` to control how many names
each `IEnumString.Next` call requests. Zero uses `opcda.DefaultBrowsePageSize`
(128). Positive sizes must fit in an unsigned 32-bit count. This setting is
independent of `BatchSize` and applies to flat, branch and leaf enumeration.
The client collects all matches across pages. Smaller pages may still require
the server to search the entire address space.

Browse calls tolerate overlapping pages. Three consecutive full pages
without a new ID stop enumeration with an error and discard the partial list.
Any new ID resets this counter. The final partial page can contain only duplicates.

If a browse position change loses its reply, the move may still execute on
the server. The call returns both `ErrBrowsePositionUnknown` and the RPC cause
through `errors.Is`. Further enumeration on that session returns
`ErrBrowsePositionUnknown`. Open a new session to resume browsing. Existing
groups, reads, writes and organization queries use independent operations.

`ReadItem` and `ItemProperties` return completed results alongside any subsequent
cleanup error. Inspect a non-nil result before returning or logging the error;
keep the original quality/timestamp and check each property's `Error` before using
its value. For properties, a non-nil empty slice means the query completed and
the server advertised no properties. A failed read returns a nil result.
The CLI prints completed results even when cleanup fails, then reports the error
and exits with a nonzero status.

Browse results and value ItemIDs depend on the server. Some servers require a
property suffix such as `.VALUE`; the library does not append or infer suffixes.

## Authentication

Set `ServerConfig.Host` to a hostname or IP address for all connections,
including OPCEnum queries. Select one authentication mode for the entire
session. Reconnection uses the same mode and credentials.

| Go `AuthMode` | CLI `OPCDA_AUTH` | Credentials and RPC protection |
| --- | --- | --- |
| `opcda.AuthNTLM` (default) | `ntlm` (default) | Username and password required, optional domain. Uses packet privacy. |
| `opcda.AuthAnonymous` | `anonymous` | Omit username, password and domain. No authentication, signing or encryption. |

`AuthNTLM` accepts `Username` in the form `user`, `DOMAIN\user` or `user@example.test`.
An explicit `Domain` overrides the domain in `Username`. The CLI reads these
values from `OPCDA_USERNAME`, `OPCDA_PASSWORD` and `OPCDA_DOMAIN` on all
platforms. Missing credentials and failed authentication never trigger a
change of mode.

Use anonymous RPC only on trusted, isolated networks where the administrator
explicitly permits it. OPCEnum and the selected server may have different
access policies. Supplying any credentials in anonymous mode is an error.
For example, discovery without credentials in a fresh PowerShell session
uses the following settings.

```powershell
$env:OPCDA_HOST = "192.0.2.10"
$env:OPCDA_AUTH = "anonymous"
.\opcda.exe servers
```

Set `$env:OPCDA_AUTH = "ntlm"` before supplying credentials for another
connection. The Go equivalent for anonymous discovery is
`opcda.ListServers(ctx, opcda.ServerConfig{Host: host, AuthMode: opcda.AuthAnonymous})`.

## Server identification

With the host and authentication configured, call `opcda.ListServers(ctx, cfg)`
to obtain a slice of `opcda.ServerRegistration` values. This operation
ignores `cfg.CLSID` and `cfg.ProgID`. It asks OPCEnum for DA 1.0, 2.0 and
3.0 registrations, deduplicates them by CLSID and sorts them by CLSID.
`RegisteredVersions` contains every matching DA category in ascending order,
for example `[]string{"2.0", "3.0"}`.
Check each registration's `Error` before using its `ProgID` or `Description`.
A failure to retrieve details for one class preserves its CLSID, registered
versions and the other registrations. A cleanup error can accompany a
completed list.

Discovery requires OPCEnum's `IOPCServerList` and `IEnumGUID` interfaces.
Registration alone does not confirm that a server is running, accessible
or supports a particular interface. Discovery does not activate the DA
servers or browse their address spaces.

Provide `CLSID` for direct activation, or leave it empty and set `ProgID`:

```go
cfg := opcda.ServerConfig{
    Host: "192.0.2.10",
    Domain: "YOUR_DOMAIN",
    Username: "YOUR_USER",
    Password: "YOUR_PASSWORD",
    ProgID: "Vendor.Server.1",
}
server, err := opcda.Connect(ctx, cfg)
```

When both are set, `CLSID` takes precedence and OPCEnum is not contacted.
An invalid CLSID or a failed activation returns an error without trying
the ProgID. Clear `OPCDA_CLSID` before switching the CLI to a ProgID.
To resolve a name without connecting to the OPC DA server, use
`opcda.ResolveProgID(ctx, cfg, "Vendor.Server.1")`. Resolution uses the target
machine's OPCEnum service and returns a CLSID string. It does not consult the
client's local registry. If OPCEnum is unavailable or access is denied, supply
an independently verified CLSID to connect directly.

## Value types

| Go type | COM VARIANT type |
| --- | --- |
| `bool` | `VT_BOOL` |
| `int8`, `int16`, `int32`, `int64` | `VT_I1`, `VT_I2`, `VT_I4`, `VT_I8` |
| `uint8`, `uint16`, `uint32`, `uint64` | `VT_UI1`, `VT_UI2`, `VT_UI4`, `VT_UI8` |
| `float32`, `float64` | `VT_R4`, `VT_R8` |
| `string` | `VT_BSTR` |
| `time.Time` | `VT_DATE` |
| `opcda.Currency` | `VT_CY`, signed integer in units of 1/10000 |
| `opcda.Decimal` | `VT_DECIMAL`, exact 96-bit coefficient, scale 0..28 and sign |
| `opcda.ErrorCode` | `VT_ERROR`, a data value, not an operation error |
| `opcda.Variant{Type: opcda.VTEmpty}` / `{Type: opcda.VTNull}` | Explicit `VT_EMPTY` / `VT_NULL` writes |
| `opcda.Variant{Type: opcda.VTInt, Value: int32(n)}` / `{Type: opcda.VTUint, Value: uint32(n)}` | Explicit `VT_INT` / `VT_UINT` writes |
| `opcda.Array` | `VT_ARRAY` with element type, bounds and flat values |
| `opcda.Variant{Type: baseType \| opcda.VTByRef, Value: value}` | `VT_BYREF` wrapper |

These types are supported by single-item and persistent-group reads and writes.
Strings must be valid UTF-8 and are encoded as UTF-16, including embedded NULs.
An empty Go string writes an empty BSTR. Floats must be finite. Writes reject
`int`, `uint`, pointers, slices, and other types; convert to an explicit supported
type first. The server still decides whether a value can be written or converted
to a point's canonical type, and reports failures through per-item HRESULTs.

DATE is read and written at millisecond precision, in years 100..9999. It carries
no timezone: returned `time.Time` uses UTC as a representation convention. Writes
normalize the supplied time to UTC; callers must apply any server-specific wall
clock convention themselves. Currency and decimal JSON values are exact decimal
strings, not floating-point approximations. `ErrorCode` does not implement
`error`; inspect the operation/per-item error and quality separately.

Ordinary EMPTY/NULL reads both return nil; INT/UINT return int32/uint32. Within
VARIANT arrays and BYREF values, `Variant.Type` retains the original type tag.
BYREF is a value snapshot, not a usable pointer into the server's memory.
`VT_VARIANT|VT_BYREF` requires a nested `Variant` value.

### Arrays

`Array.Bounds` uses SAFEARRAY wire order: the rightmost, fastest-changing dimension
comes first. `Values` is flattened in that order. Lower bounds need not be zero.
The number of values must equal the product of the dimension counts. For example:

```go
value := opcda.Array{
    ElementType: opcda.VTR8,
    Bounds: []opcda.ArrayBound{{Lower: -1, Count: 3}},
    Values: []any{float64(1.5), float64(2.5), float64(3.5)},
}
err := server.WriteItem(ctx, "Pump.History", value)
```

Supported element types are integers, floats, BOOL, BSTR, CY, DATE, ERROR and
VARIANT. Use `ElementType: opcda.VTVariant` and `Variant` elements for mixed values or DECIMAL:
MS-OAUT does not permit a native DECIMAL SAFEARRAY. Nested arrays are represented
inside VARIANT elements. Nil bounds and nil values together denote a null array;
a dimension with count zero denotes an empty array. Limits are 32 dimensions,
1,048,576 elements per array and 32 VARIANT levels, including the outermost
value. A `VT_VARIANT | VT_BYREF` target and each VARIANT array element count as
one further level. Typed array elements and scalar BYREF pointers stay at the
current level. COM objects and custom records
are not exposed or written: known payloads are consumed and reported as per-item
unsupported-value errors, preserving valid siblings and server HRESULTs.
Malformed or unknown wire encodings can fail the containing RPC.

Some servers use the same nonzero pointer marker for multiple BSTR or VARIANT
elements. If the NDR decoder aliases those elements, gopcda fails the read
to avoid returning incorrect values.

```go
amount := opcda.Decimal{Lo: 12345, Scale: 2} // 123.45, without float rounding
reference := opcda.Variant{Type: opcda.VTI4 | opcda.VTByRef, Value: int32(42)}
```

## Command-line tool

Use `help` to list commands and connection settings. Both forms of command
help work without configuration or a server connection.

```sh
go run ./cmd/opcda help
go run ./cmd/opcda help browse
go run ./cmd/opcda browse --help
```

Configure the connection before running the following commands from a checkout.

```sh
export OPCDA_HOST=192.0.2.10
export OPCDA_AUTH=ntlm
export OPCDA_DOMAIN=YOUR_DOMAIN  # Optional
export OPCDA_USERNAME=YOUR_USER
# Set OPCDA_PASSWORD securely in your local environment.

go run ./cmd/opcda servers
export OPCDA_CLSID=YOUR_SERVER_CLSID
go run ./cmd/opcda status
go run ./cmd/opcda capabilities
go run ./cmd/opcda browse
go run ./cmd/opcda browse --organization
go run ./cmd/opcda browse --filter 'Pump.*'
go run ./cmd/opcda browse --branches
go run ./cmd/opcda browse --branches 'Area1'
go run ./cmd/opcda browse --leaves --filter 'Pump*' 'Area1'
go run ./cmd/opcda read "Pump.Speed"
go run ./cmd/opcda read --source cache "Pump.Speed" "Pump.Enabled"
go run ./cmd/opcda watch "Pump.Speed"
go run ./cmd/opcda watch --interval 500ms --cycles 10 "Pump.Speed" "Pump.Enabled"
go run ./cmd/opcda watch --source device --cycles 5 "Pump.Speed"
go run ./cmd/opcda properties "Pump.Speed"
go run ./cmd/opcda write "Pump.Speed" 12.5 float32
go run ./cmd/opcda write "Pump.Enabled" true bool
go run ./cmd/opcda write "Counter.Total" 18446744073709551615 uint64
go run ./cmd/opcda write "Batch.Name" "Batch A" string
go run ./cmd/opcda write "Batch.Timestamp" "2026-09-15T10:00:00Z" date
go run ./cmd/opcda write "Batch.Amount" "123.4500" currency
go run ./cmd/opcda write "Batch.PreciseAmount" "123.456789" decimal
```

`capabilities` prints a boolean for each of the [four server interfaces](#server-capabilities).
`availableInterfacesByVersion` groups the positive results using the
[OPC DA interface table](https://www.advosol.com/OpcSpecs/OPCDA3.00.pdf#page=22).
The shared browsing interface appears under both 1.0 and 2.0. An empty
array means none of the interfaces checked for that version were available.
The version groups use the same probe results and require no OPCEnum lookup
when connecting by CLSID.

```json
{
  "IOPCBrowseServerAddressSpace": true,
  "IOPCItemProperties": true,
  "IOPCBrowse": false,
  "IOPCItemIO": false,
  "availableInterfacesByVersion": {
    "1.0": ["IOPCBrowseServerAddressSpace"],
    "2.0": ["IOPCBrowseServerAddressSpace", "IOPCItemProperties"],
    "3.0": []
  }
}
```

The command does not determine the exact DA revision of the server.
It creates no group, enumerates no items and performs no item reads or writes.
The result does not change which interfaces other commands use.

`browse --organization` queries the address space organization without
enumerating ItemIDs. It prints `flat` or `hierarchical`. A subsequent
`browse` still requests a flat enumeration. `browse --filter` passes its
pattern to the server, which determines the matching syntax and the cost of
the search. Quote patterns so the shell passes them through.

On a hierarchical server, use `--branches` or `--leaves` to browse just
the immediate children of one branch. Put flags before the optional parent
ID. Use an ID from `--branches` exactly as printed, or omit it for the root.
Passing an explicit empty parent, such as an empty shell variable, is an error.
Both commands check the organization themselves and return an error on a flat
server before requesting an enumeration. Each distinct matching child name
requires one `GetItemID` call to resolve its full ID. Use a narrow parent
and filter when a level has many children.

Set `OPCDA_BROWSE_PAGE_SIZE` to a positive integer to override the default of
128 names per page. For example, to request up to 64 names at a time, use

```sh
OPCDA_BROWSE_PAGE_SIZE=64 go run ./cmd/opcda browse --leaves 'Area1'
```

`read` defaults to `--source device`. A single ItemID produces a JSON object.
Multiple ItemIDs are registered in one group and produce a JSON array in input
order. Failed items have an `error` field and cause a nonzero exit status.
For server HRESULT failures, both read and property rows include the operation
reported by the library and a hexadecimal code (for example, `"operation":
"AddItems"` and `"hresult": "0xc0040007"`). Batch reads print per-item details
to stdout and the failure count and any call-level error to stderr. If registration
fails mid-batch, the command reports available registration outcomes and skips
the read. If a later read batch fails, it still prints the values it received.
Place `--source` before the ItemIDs. Use `--` before an ItemID starting with a dash.

`watch` registers the supplied ItemIDs once in a persistent group. It reads
immediately, then on a timer. The defaults are `--interval 1s --cycles 20
--source cache`. Specify a positive cycle count and an interval from 1ms to
1h in whole milliseconds. Put options before the ItemIDs. The server can
revise the group update rate independently of the client's timer, so repeated
cache reads can return the same timestamp.

Each cycle prints one compact JSON line with the same fields as `read`.
One ItemID produces an object and multiple ItemIDs produce an array in
argument order. All items must register successfully. Per-item read errors
appear in the output and cause a nonzero exit after the remaining cycles.
An RPC failure stops the command after printing any results already received.

Use `watch --summary` to print only a final report with the requested and
revised intervals, read latency, overruns and sample counts. The report
counts successful reads by quality in `goodSamples`, `badQualitySamples`,
`uncertainQualitySamples` and `reservedQualitySamples`. Per-item read failures
count only toward `failedSamples` and the first is recorded in `firstError`.

`OPCDA_*` variables belong to this optional tool and the opt-in live tests,
not the library API. Set `OPCDA_PROGID` instead of `OPCDA_CLSID` to resolve a
server name. If both are set, CLSID takes precedence. The write type defaults
to `float32`. CLI types are bool, int8/16/32/64, uint8/16/32/64, float32/64,
string, date (RFC3339), currency, decimal, error (decimal or hex code),
int/uint (explicit 32-bit VT_INT/VT_UINT), empty (`""`) and null (`null`).
Currency/decimal inputs use plain base-10 notation without exponents. Array and
BYREF writes are available through the Go API, not through CLI text parsing.

When the server reports `OPC_S_CLAMP`, the `write` confirmation includes
`"acknowledged": true` and `"clamped": true`. The `value` field is the requested
value. Clamping alone yields exit status zero. A cleanup or output failure
still yields a nonzero exit status.

`read ITEM_ID` preserves the original quality WORD and explains its class and
standard sub-status, for example:

```json
{
  "quality": "0x00C0",
  "qualityClass": "good",
  "qualityDescription": "Good"
}
```

`qualityClass` is `good`, `uncertain`, `bad` or `reserved`. It replaces the
`qualityGood` boolean; scripts can test `qualityClass == "good"`, or interpret
the raw quality code with `(code & 0xC0) == 0xC0`. Comparing the entire WORD to
`0xC0` would miss Good samples containing other sub-status, limit or vendor bits.
`qualityDescription` is display text, not a machine-readable status identifier.
It does not decode vendor bits or limit bits; these remain in `quality`.
The library still returns `ReadResult.Quality` unchanged and provides
`QualityIsGood` / `QualityDescription` helpers.

`properties ITEM_ID` includes readable names for the access-rights property
(ID 5), alongside its original numeric `value`:

```json
{
  "id": 5,
  "name": "Item Access Rights",
  "dataType": "0x0003",
  "dataTypeName": "VT_I4 (int32)",
  "value": 3,
  "accessRights": ["read", "write"]
}
```

Each property includes `dataTypeName` alongside the original `dataType` code.
Names include the Automation symbol and its meaning, such as `VT_I4 (int32)` or
`VT_BSTR (string)`. Array and reference flags are shown explicitly, for example
`VT_BYREF | VT_ARRAY | VT_R8 (float64)`; unknown codes remain visible.
This is the type of the property's value. For access rights, `VT_I4` describes
the integer mask, not the point's measurement type.

Property 1 contains the point's canonical VARTYPE. Its `canonicalTypeName`
explains that code: `value: 4` means `VT_R4 (float32)`, even though the property's
own `dataTypeName` is `VT_I2 (int16)`. Property 3 contains the quality WORD and
adds `qualityClass` and `qualityDescription`, so `value: 192` is shown as `good`.
Both retain the original numeric `value`. These annotations are omitted for
failed properties or values that are not 16-bit integers; unknown type codes
and the reserved quality class remain explicit.

An empty `accessRights` array means neither known flag is set. Unknown bits appear
as `unknown(0x...)`. If the property is missing, failed or not a 32-bit integer,
the names are omitted rather than interpreted as denied access. These are
server-advertised capabilities, not a guarantee of the current account's permissions.

`servers` requires `OPCDA_HOST` and uses the configured authentication and
timeouts. It ignores both server identifiers. Its JSON output is an array
of registrations with `progId`, `clsid`, `description` and `registeredVersions`,
or `[]` when no DA classes are registered. If OPCEnum fails to retrieve
details for one class, its row includes the error and the command exits
unsuccessfully. A failure to enumerate classes is reported on stderr.

Use `status` to connect to one selected server and query its vendor,
version and state. For example, in PowerShell with credentials already set,
choose a CLSID from the output of the first command.

```powershell
$env:OPCDA_HOST = "192.0.2.10"
.\opcda.exe servers
$env:OPCDA_CLSID = "YOUR_SERVER_CLSID"
.\opcda.exe status
```

Known HRESULTs include their symbolic name and meaning in the error text.
The library describes OPC-specific errors and uses go-msrpc for standard HRESULTs;
unknown codes retain their hexadecimal value. The CLI adds write outcome details on
stderr, for example:

```text
opcda: write "Device.Tag": AddItems: HRESULT 0xc0040007 (OPC_E_UNKNOWNITEMID): the ItemID is not available in the server address space
Write not attempted: item registration failed.
```

A failed AddItems registration precedes the write request. A transport failure
during writing instead reports an unknown outcome and asks you to verify the
value before retrying. Acknowledged writes with cleanup failures remain distinct.
The CLI never retries a write automatically. Library callers
should continue using `errors.As` / `errors.Is`, not parsing the error text.

For `read` and `watch`, set `OPCDA_BATCH_SIZE` to a positive integer to override
the default of 512 items per RPC. Smaller batches can require more round trips.

```sh
OPCDA_BATCH_SIZE=256 go run ./cmd/opcda watch --summary --cycles 5 Pump.Speed Pump.Enabled
```

The default command timeout is 180 seconds for connection setup and the command
together; override it with `OPCDA_TIMEOUT=10m`. `OPCDA_NETWORK_TIMEOUT` separately
limits TCP dialing and individual RPC network interactions (default `10s`).
Both environment values must be positive durations. For example:

```sh
OPCDA_TIMEOUT=180s OPCDA_NETWORK_TIMEOUT=30s go run ./cmd/opcda properties "Pump.Speed"
```

On a timeout, stderr includes the phase, elapsed time for that phase, current
phase context state and configured limits, followed by the original error:

```text
Timeout: phase=properties elapsed=10s context=active command_timeout=3m0s network_timeout=10s
```

`context=active` means the phase's caller context has not expired or been canceled;
the timeout may originate inside the RPC or cleanup path. The configured limits
are diagnostic context, not proof of which one fired. The CLI closes the session
with a fresh 10-second context; its timeout is reported separately as `phase=close`.
An operation may also perform its own internal cleanup before returning, which
is included in that operation's elapsed time. Cancellation and EOF alone are not
reported as timeouts.
The tool prints results to stdout and diagnostics to stderr. Libraries embedding
this package do not need to invoke it.

## Compatibility and limitations

- Scalar and array reads and writes are supported, including native `VT_UI8` as
  `uint64`. Preserve integer types downstream to avoid floating-point precision loss.
- DATE values use `time.Time` at millisecond precision, including property
  timestamps. DATE contains no timezone; UTC is a representation convention.
- COM object values and custom records are not supported.
- DA 3.0 `IOPCBrowse` and `IOPCItemIO` support is limited to interface detection.
- Cross-exporter enumeration, asynchronous I/O and subscriptions are not implemented.

This project is under development and may still contain undiscovered issues.

## Development

Use the Go version in `go.mod` and golangci-lint v2 (tested with v2.16.0).
Tests run offline by default.

```sh
just fmt    # gofumpt and goimports
just check  # lint, race tests, and build
just fuzz   # mutate VARIANT and SAFEARRAY inputs for 15 seconds
```

Without just:

```sh
golangci-lint fmt ./...
golangci-lint run ./...
go test -race ./...
go build ./...
go test -run='^$' -fuzz='^FuzzVariantNDR$' -fuzztime=15s -parallel=2 .
```

Ordinary tests replay the fuzz seeds. For a longer local run, increase
`-fuzztime`. Keep a regression test for each failure after reducing it to
the smallest useful input.

The optional live test requires connection variables and a file containing exactly
1,000 complete ItemIDs. It reads values and does not write them:

```sh
OPCDA_LIVE=1 OPCDA_ITEMS_FILE=items.txt go test -run '^TestLivePersistentRead$' -v -count=1 .
```

Keep credentials and real point lists out of commits. Source, comments, tests,
and documentation use English. See [AGENTS.md](../AGENTS.md) for maintenance guidance.
