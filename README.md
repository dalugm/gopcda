# gopcda

A high-level, pure Go OPC DA client built on
[go-opcda](https://github.com/oiweiwei/go-opcda) bindings and
[go-msrpc](https://github.com/oiweiwei/go-msrpc) RPC/DCOM transport.
Browse items, read values, and write values synchronously through DCOM
without a Windows COM runtime or a sidecar. Long-running clients can
keep using their groups after a disconnect with
[automatic reconnection](#automatic-reconnection).

Run `go run ./cmd/opcda help` for a [command overview](docs/usage.md#command-line-tool)
or `go run ./cmd/opcda help browse` for one command's options and examples.

If you know the host but have no CLSID or ProgID, set `OPCDA_HOST` and
[configure authentication](docs/usage.md#authentication), then run
`go run ./cmd/opcda servers`. This asks
OPCEnum for [registered DA servers](docs/usage.md#server-identification)
and lists each class's DA categories in `registeredVersions`.
Choose one CLSID or ProgID before running `go run ./cmd/opcda status`.

## OPC DA support

gopcda uses selected methods from the interfaces defined in OPC DA 2.05a.
[DA 3.0 retains the group model](https://www.advosol.com/OpcSpecs/OPCDA3.00.pdf#page=22),
so gopcda can use the same `IOPCSyncIO` interface for group reads and
writes on servers that expose it.

| Operation | Interfaces used by gopcda | DA 3.0 interfaces detected only |
| --- | --- | --- |
| Browse the address space | `IOPCBrowseServerAddressSpace` | `IOPCBrowse` |
| Read item properties | `IOPCItemProperties` | `IOPCBrowse` |
| Read and write synchronously | `IOPCSyncIO` on a group | `IOPCItemIO` |
| Manage groups and items | `IOPCServer`, `IOPCGroupStateMgt`, `IOPCItemMgt` | — |

Run `go run ./cmd/opcda capabilities` or call `server.Capabilities(ctx)`
to check [four server interfaces](docs/usage.md#server-capabilities).
The CLI also groups available interfaces by DA version in
`availableInterfacesByVersion`.
This check creates no groups and accesses no items. It does not select a
protocol version or test group interfaces. For [periodic acquisition](#periodic-acquisition),
poll a persistent group. Data change subscriptions are not implemented.

## Browsing and item properties

Check the address space organization before browsing a large server:

```sh
go run ./cmd/opcda browse --organization
```

This prints `hierarchical` or `flat` without enumerating items. On a
hierarchical server, list the root branches, then use a returned branch ID
to search one level. For example, if the server returns `Area1`:

```sh
go run ./cmd/opcda browse --branches
go run ./cmd/opcda browse --leaves --filter 'Pump*' 'Area1'
```

Use `--branches 'Area1'` to list its subbranches. Both options return full
IDs and require a hierarchical namespace. Omit the parent argument to browse
the root. If a position change returns `opcda.ErrBrowsePositionUnknown`, use
a new session for further browsing. Plain `browse --filter PATTERN`
requests a flat enumeration. Filter syntax and search cost depend on the server.

Browse requests 128 names per page by default. Set `ServerConfig.BrowsePageSize`
or `OPCDA_BROWSE_PAGE_SIZE` in the CLI to change the page size. Smaller pages
require more round trips for the same results and may still require a full
server-side search. Browsing stops with an error if three consecutive full
pages add no new IDs.

Query item metadata separately from value reads:

```sh
go run ./cmd/opcda properties 'Pump.Speed'
```

Uses the same `OPCDA_*` connection environment variables as
`read`. The library API is `server.ItemProperties(ctx, itemID)`. It
enumerates advertised properties and reads their values through
`IOPCItemProperties`, without creating a group.  Property 101 is the
optional item description; 100 is engineering units and 102/103 are
the high/low engineering limits. The property's name is a label, not
the item's description: read the value of property 101.

CLI `descriptionStatus` distinguishes `available`, `empty`,
`notProvided` and `error`. Per-property failures remain in the JSON
output and cause a nonzero exit status; interface or transport
failures are reported on stderr. Property values use the same
conversions as `ReadItem`. Known unsupported values are reported per
property; malformed or unknown wire types can fail the containing
RPC. The server may omit optional metadata entirely.  If a read
completes but resource cleanup fails, `read` and `properties` still
print the results, report the cleanup error on stderr and exit
unsuccessfully.

## Installation

Requires Go 1.26.0 or later. Use the latest patch release of a
supported Go version.

```sh
go get github.com/dalugm/gopcda
```

See the [changelog](CHANGELOG.md) for release notes.

The server must permit DCOM activation and access for the chosen identity. Allow
TCP port 135 and the object endpoint returned by activation. Supply a
CLSID, or a ProgID resolved through the server's OPCEnum service;
CLSID takes precedence.

## Quick start

This example reads one item using a temporary group. Supply your
connection settings through `ServerConfig`. The library does not read
environment variables; the calling application owns configuration and
secret storage.

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() (err error) {
	setup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	server, err := opcda.Connect(setup, opcda.ServerConfig{
		Host:     "192.0.2.10",
		Domain:   "YOUR_DOMAIN",
		Username: "YOUR_USER",
		Password: "YOUR_PASSWORD",
		CLSID:    "YOUR_SERVER_CLSID",
	})
	cancel()
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = errors.Join(err, server.Close(cleanup))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	value, err := server.ReadItem(ctx, "Pump.Speed")
	if value == nil {
		return err
	}
	if !opcda.QualityIsGood(value.Quality) {
		return errors.Join(err, fmt.Errorf("item quality is 0x%04X", uint16(value.Quality)))
	}
	fmt.Printf("%s = %v (%T)\n", value.ItemID, value.Value, value.Value)
	return err // Preserve a cleanup error even when a value was read.
}
```

`Connect` uses its context only during setup. Canceling that context
after a successful connection does not end the session. Pass an
operation context to each call and always close the server with
`Close(ctx)`, checking its cleanup error.  Use a fresh cleanup context
if the operation context has already expired.  The connection
maintains DCOM keepalive even when no persistent group exists.

`Host` is required. The default `AuthNTLM` mode uses `Username` and `Password`
with RPC packet privacy. `Domain` is optional. A qualified `Username` such as
`DOMAIN\user` or `user@example.test` also works. Credentials are required
even on Windows. The library never falls back to anonymous access.
Explicit [anonymous access](docs/usage.md#authentication) requires server
support and provides no RPC authentication, integrity or encryption.

`ServerConfig.NetworkTimeout` limits TCP dialing and individual RPC
network interactions. Zero uses `DefaultNetworkTimeout` (10 seconds);
negative values are rejected. Shorter operation contexts and internal
cleanup/keepalive deadlines can expire first. This is separate from
the total budget for an operation.  ItemIDs must be nonempty valid
UTF-8 without NUL; invalid names are rejected without substituting
characters or changing the target item.

## Periodic acquisition

Reuse one server session and a persistent group for periodic reads and
writes: create it with `AddGroup(ctx, name, 500*time.Millisecond,
deadband)`, register ItemIDs once with `AddItems`, then call `Read` on
your application's timer.  The group owns and reuses registration
handles.

Set `ServerConfig.BatchSize` before connecting to limit how many items each
group RPC sends. Zero uses `opcda.DefaultBatchSize` (512). A read of 1,000
registered items then uses two requests of 512 and 488 within one group.
The CLI accepts `OPCDA_BATCH_SIZE` for `read` and `watch`.

Use `watch` to read one or more ItemIDs in a persistent group. By default
it reads the server cache once per second for 20 cycles and prints one
JSON line per cycle. Use `--summary` for a single report at the end.

```sh
go run ./cmd/opcda watch Pump.Speed
go run ./cmd/opcda watch --interval 500ms --cycles 10 Pump.Speed Pump.Enabled
go run ./cmd/opcda watch --summary Pump.Speed
```

- Independent groups can read concurrently. Status queries, group creation
  and group removal take turns on the shared server connection.
- Batch operations check for cancellation before each RPC and retain results
  from completed batches.
- `AddItems` returns one result per requested ID in input order, even when
  canceled before dispatch. Check each `Item.Error` and the operation error.
- Group registration and reads retain per-item rejections when `S_FALSE`
  includes the item error codes but omits the result array. A successful
  item still requires its handle or value.
- `Read(ctx, opcda.SourceCache)` reads the server cache;
  `opcda.SourceDevice` requests device values.
- Check `RevisedUpdateRate()`: the requested group interval may be
  revised.
- Successful `AddItems` entries expose `CanonicalType` (a `VT*` code)
  and `AccessRights` (`AccessRead` / `AccessWrite` bits) from the
  registration response.  These describe server-advertised
  capabilities, not guaranteed authorization.
- Polling is not a subscription, and a cache read does not imply a
  fresh device sample.
- Use `ReadItems` for a registered subset, `Write` for explicit
  writes, and `RemoveItems` to unregister items without deleting
  server points.

See the [usage guide](docs/usage.md) for complete examples, batch
behavior, errors, supported value types, CLI commands, and development
checks.

### Automatic reconnection

Automatic reconnection defaults to off. To enable it, set
`cfg.AutoReconnect = true` before calling `opcda.Connect(ctx, cfg)`.

`Connect` returns initial setup errors to the caller. After a successful
connection, a detected disconnect or keepalive failure triggers recovery.
Recovery also starts if DCOM reports that the activated OPC server object
no longer exists during an interface query.
Once in-flight calls finish and the old session closes, the first reconnect
attempt starts immediately. After each failed attempt, the client cleans up
and waits five seconds before trying again. `Server.Close(ctx)` interrupts
the wait.

Continue polling with the same `*opcda.Server` and `*opcda.Group`. The
library recreates persistent groups and registers their confirmed ItemIDs
using fresh server handles. Check each `ReadResult.Error` for items the
server rejected during recovery. An interrupted call returns its results
and error. Subsequent calls wait for recovery within their own contexts.
See the [recovery details](docs/usage.md#automatic-reconnection).

## Value types

The following mappings apply to item reads, property values and
writes. Named constants such as `opcda.VTR8`, `opcda.VTArray` and
`opcda.VTByRef` match the Automation definitions; tests check their
values against the upstream bindings.

| Automation type                            | Code                           | Go read value                                     | Go write input                                                                      |
|--------------------------------------------|--------------------------------|---------------------------------------------------|-------------------------------------------------------------------------------------|
| `VT_EMPTY`                                 | `0x0000`                       | `nil`                                             | `Variant{Type: VTEmpty}`                                                            |
| `VT_NULL`                                  | `0x0001`                       | `nil`                                             | `Variant{Type: VTNull}`                                                             |
| `VT_I1` / `VT_UI1`                         | `0x0010` / `0x0011`            | `int8` / `uint8`                                  | Same                                                                                |
| `VT_I2` / `VT_UI2`                         | `0x0002` / `0x0012`            | `int16` / `uint16`                                | Same                                                                                |
| `VT_I4` / `VT_UI4`                         | `0x0003` / `0x0013`            | `int32` / `uint32`                                | Same                                                                                |
| `VT_I8` / `VT_UI8`                         | `0x0014` / `0x0015`            | `int64` / `uint64`                                | Same                                                                                |
| `VT_INT` / `VT_UINT`                       | `0x0016` / `0x0017`            | `int32` / `uint32`                                | `Variant{Type: VTInt, Value: int32(n)}` / `Variant{Type: VTUint, Value: uint32(n)}` |
| `VT_R4` / `VT_R8`                          | `0x0004` / `0x0005`            | `float32` / `float64`                             | Same; finite values only                                                            |
| `VT_CY`                                    | `0x0006`                       | `Currency` (scaled `int64`, units of 1/10000)     | Same                                                                                |
| `VT_DATE`                                  | `0x0007`                       | `time.Time` (milliseconds, UTC convention)        | `time.Time`                                                                         |
| `VT_BSTR`                                  | `0x0008`                       | `string`                                          | UTF-8 `string`, encoded as UTF-16                                                   |
| `VT_ERROR`                                 | `0x000A`                       | `ErrorCode` (`uint32` data, not `error`)          | Same                                                                                |
| `VT_BOOL`                                  | `0x000B`                       | `bool`                                            | Same                                                                                |
| `VT_DECIMAL`                               | `0x000E`                       | `Decimal` (96-bit coefficient, sign, scale)       | Same                                                                                |
| `VT_ARRAY \| T`                            | `0x2000 \| T`                  | `Array` (element type, bounds, flat values)       | Same                                                                                |
| `VT_BYREF \| T`                            | `0x4000 \| T`                  | `Variant` retaining the type tag and value        | Same                                                                                |
| `VT_VARIANT`                               | `0x000C`                       | `Variant` inside a VARIANT array or BYREF wrapper | Same contexts; not a standalone scalar                                              |
| `VT_DISPATCH` / `VT_UNKNOWN` / `VT_RECORD` | `0x0009` / `0x000D` / `0x0024` | Per-item unsupported-value error                  | Not supported                                                                       |

Types and constants in the table belong to `opcda`, except standard Go
types.  Currency/Decimal JSON values are exact decimal strings. Arrays
retain lower bounds and dimensions; native DECIMAL arrays use VARIANT
elements instead.  Ordinary EMPTY/NULL reads both return nil; their
tags remain distinct inside VARIANT arrays and BYREF values. Other
VARENUM entries used only in type descriptions or property sets are
not OPC DA VARIANT data types.

See [value details and examples](docs/usage.md#value-types) for array
ordering, DATE timezone semantics and CLI input formats.

## Important contracts

- Inspect both operation errors and per-item results: batches can
  partially succeed.
- `ReadItem` and `ItemProperties` retain completed results alongside
  cleanup errors.  A non-nil result is available for inspection even
  when the operation returns an error; property values still require
  checking each `ItemProperty.Error`.
- Preserve quality and server timestamps. RPC success does not imply
  Good quality.  Use `QualityIsGood` and `QualityDescription` when
  interpreting samples.  CLI reads expose the raw `quality`,
  `qualityClass` and `qualityDescription`; scripts can test
  `qualityClass == "good"` instead of the former `qualityGood`.
  A zero FILETIME appears as `1601-01-01T00:00:00Z` (Unix milliseconds
  `-11644473600000`). Check the quality before using the sample.
- The library never retries writes automatically. Use `errors.Is` to check
  write errors. A write that expires while waiting for recovery reports
  `ErrWriteNotAttempted`. If the connection drops before an acknowledgement
  arrives, `ErrWriteOutcomeUnknown` means the write may have reached the
  device. For single-item writes, `ErrWriteAcknowledged` means the server
  confirmed the write before a later cleanup or CLI output error.
- To detect output clamping, use `Server.WriteItemWithStatus` or
  `Group.WriteWithResults`. A successful item with status `WriteClamped`
  was accepted with a limited output value. The CLI includes `"clamped": true`
  in its acknowledgement when the server reports this status.
- Calls within a group are serialized, without a FIFO guarantee. The
  caller owns scheduling, logging, secret storage and the choice of reconnection policy.
- Always close sessions; `Close(ctx)` reports cleanup failures.  If
  its context is canceled or expires, local connection teardown
  continues in the background; remote cleanup may be incomplete, and
  repeated `Close` calls do not retry it.

## Limitations

Standard scalar values, exact currency/decimal values, DATE,
SAFEARRAYs and BYREF values are supported. See [value
types](docs/usage.md#value-types) for representations, array bounds
and write examples. DATE carries no timezone; UTC is a representation
convention, not inferred from the server.

No COM object values (`VT_UNKNOWN`/`VT_DISPATCH`), custom records
(`VT_RECORD`), asynchronous I/O, or
cross-exporter enumeration. Use complete server ItemIDs; suffixes are
not inferred.

This project is under active development and may still contain
undiscovered issues.  See [validation
details](docs/usage.md#compatibility-and-limitations) and [security
notes](SECURITY.md).

## Implementation

`gopcda` owns the application-facing server/group API, persistent
registrations, cancellable operations, per-item errors and session
cleanup. Generated `go-opcda` bindings provide OPC request/response
codecs; `go-msrpc` provides the underlying RPC/DCOM runtime. The
existing bound connection and interface IPID remain responsible for
routing each call.

The adapters interpret HRESULTs in this library, preserving successful
results when an operation reports partial success (`S_FALSE`). Small
compatibility codecs remain where generated bindings cannot express
existing contracts: length-counted BSTR reads, BYREF values and strict
VARIANT/array validation.  UTF-16 strings and optional group-state
fields use the upstream codecs.

Source layout:

| Area                                             | Files                                                                                     |
|--------------------------------------------------|-------------------------------------------------------------------------------------------|
| Package overview and shared ItemID validation    | `opcda.go` |
| Connection options, authentication and defaults | `config.go` |
| Session and group lifecycle                     | `server.go`, `group.go` |
| Values, quality codes and types                 | `value.go`, `quality.go`, `vartype.go` |
| Shared error types and error handling            | `errors.go`; operation-specific context stays at the call site                            |
| DCOM activation, transport and interface binding | `dcom.go`, `dcom_interfaces.go`, `rpc.go`, `transport.go`, `group_dcom.go`                |
| Session teardown and object keepalive            | `dcom_lifetime.go`, `keepalive.go`                                                        |
| Automatic session and group recovery             | `reconnect.go`, `reconnect_group.go` |
| OPCEnum server discovery and ProgID resolution   | `opcenum.go`, `opcenum_wire.go` |
| OPC operations                                   | `read.go`, `write.go`, `batch.go`, `remove.go`, `browse.go`, `properties.go`, `capabilities.go` |
| Value conversion                                 | `scalar.go`, `array.go`, `date.go`                                                        |
| NDR encoding and decoding                        | `*_wire.go`, including DCOM object references in `dcom_reference_wire.go`                 |
| Optional command-line tool                       | `cmd/opcda/`                                                                              |
| Tests and usage documentation                    | Adjacent `*_test.go` files and `docs/usage.md`                                            |

## License

[MIT](LICENSE). Dependencies retain their own licenses.
