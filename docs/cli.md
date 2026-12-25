# opcda command-line tool

[README](../README.md) · [Go guide](usage.md) · [Value types](values.md)

Run the examples from the repository root. Help works without credentials
or a network connection.

```sh
go run ./cmd/opcda help
go run ./cmd/opcda help browse
go run ./cmd/opcda browse --help
```

| Task | Command |
| --- | --- |
| Find a server | [`servers`](#servers) |
| Check the selected server | [`status` and `capabilities`](#status-and-capabilities) |
| Find a full ItemID | [`browse`](#browse) |
| Read once or repeatedly | [`read`](#read) and [`watch`](#watch) |
| Inspect metadata | [`properties`](#properties) |
| Send a value | [`write`](#write) |
| Diagnose a failure | [Troubleshooting](#troubleshooting) and [timeout diagnostics](#diagnostics) |

## Connection settings

Set the host and credentials in your shell. Supply `OPCDA_PASSWORD` through
your local secret management mechanism. Example addresses and ItemIDs are
placeholders. If you know a CLSID or ProgID, skip `servers`.

**macOS or Linux**

```sh
export OPCDA_HOST=192.0.2.10
export OPCDA_USERNAME=YOUR_USER
# Set OPCDA_PASSWORD before running the next command.
go run ./cmd/opcda servers
```

Select a CLSID from the output and check the server.

```sh
export OPCDA_CLSID=YOUR_SERVER_CLSID
go run ./cmd/opcda status
```

**Windows PowerShell**

```powershell
$env:OPCDA_HOST = "192.0.2.10"
$env:OPCDA_USERNAME = "YOUR_USER"
# Set OPCDA_PASSWORD before running the next command.
go run ./cmd/opcda servers
```

```powershell
$env:OPCDA_CLSID = "YOUR_SERVER_CLSID"
go run ./cmd/opcda status
```

| Variable | Default or requirement |
| --- | --- |
| `OPCDA_HOST` | Required hostname or IP address |
| `OPCDA_CLSID`, `OPCDA_PROGID` | Supply one except for `servers`. CLSID takes precedence. |
| `OPCDA_AUTH` | `ntlm`. Set `anonymous` explicitly only where permitted. |
| `OPCDA_USERNAME`, `OPCDA_PASSWORD` | Required for NTLM, including on Windows |
| `OPCDA_DOMAIN` | Optional. Overrides the domain in a qualified username. |
| `OPCDA_TIMEOUT` | `180s` for setup and the whole command, including all watch cycles |
| `OPCDA_NETWORK_TIMEOUT` | `10s` per dial or network interaction |
| `OPCDA_BATCH_SIZE` | `512` items per group RPC for `read` and `watch` |
| `OPCDA_BROWSE_PAGE_SIZE` | `128` names per page for `browse` |

Use positive durations and positive integer sizes. To switch to ProgID,
unset `OPCDA_CLSID` first. Anonymous RPC requires all three credential
variables to be unset and provides no authentication, signing or encryption.
See [authentication](usage.md#authentication) for the Go equivalents.

## Servers

`servers` asks OPCEnum for registered classes on the host, ignoring both
server identifiers. It prints an array with `progId`, `clsid`, `description`
and `registeredVersions`. An empty array means there were no matching
registrations. A class whose details could not be retrieved retains its
CLSID and categories with an `error`. The command exits unsuccessfully.

Registration lists DA categories. To check a server's current status,
select it by CLSID or ProgID and connect.

## Status and capabilities

```sh
go run ./cmd/opcda status
go run ./cmd/opcda capabilities
```

`status` prints the vendor, product version and [server state](usage.md#server-capabilities).
`capabilities` checks four interfaces without creating a group or accessing
items. This example shows a server exposing both of the DA 2.0 interfaces
the client checks.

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

The shared browsing interface appears under both 1.0 and 2.0. Here neither
probed DA 3.0 interface was available. The probe cannot certify the exact DA
revision or change the interfaces used by other commands.

## Browse

If you know a full ItemID, skip browsing and [read it](#read). Otherwise
start with an organization query. It prints `flat` or `hierarchical` without
enumerating items.

```sh
go run ./cmd/opcda browse --organization
```

On a **hierarchical** server, use the narrowest known branch. For example,
if `Pump` is a complete branch ID and you need its suffixes, run

```sh
go run ./cmd/opcda browse --leaves 'Pump'
```

If the parent is unknown, list one level at a time. Omit the parent for the
root. Use each returned branch ID exactly as printed. Put options before
the parent. An explicitly empty parent is an error.

```sh
go run ./cmd/opcda browse --branches
go run ./cmd/opcda browse --branches 'Area1'
go run ./cmd/opcda browse --leaves --filter 'Pump*' 'Area1'
```

Both hierarchical commands check the organization and stop on a flat server.
Each distinct child name requires a separate `GetItemID` lookup. Even one
level can be expensive when it has many children.

On a **flat** server, quote the filter to keep the shell from expanding it.

```sh
go run ./cmd/opcda browse --filter 'Pump.*'
```

The CLI rejects an empty `--filter` and disabled modes such as
`--leaves=false` before connecting. Omit `--filter` to browse without a
filter. Pass `--organization`, `--branches` or `--leaves` without a value.

**Plain `browse` requests the entire address space.** A previous
`--organization` query does not change this behavior. With `--filter`,
the server determines matching syntax and may still scan all items.
Reducing the page size changes the number of names fetched per call,
without capping total results. See [browse limits](usage.md#browsing).

## Read

```sh
go run ./cmd/opcda read 'Pump.Speed'
go run ./cmd/opcda read --source cache 'Pump.Speed' 'Pump.Enabled'
```

`read` defaults to `device`. Put options before ItemIDs. Use `--` before
an ID starting with a dash. One successful read prints an object. Multiple
IDs produce an array in input order. A successful sample can look like this.

```json
{
  "itemId": "Pump.Speed",
  "value": 12.5,
  "type": "float32",
  "variantType": "VT_R4",
  "quality": "0x00C0",
  "qualityClass": "good",
  "qualityDescription": "Good",
  "timestamp": "2026-01-01T00:00:00.0000001Z",
  "timestampMs": 1767225600000
}
```

`variantType` identifies the OPC type returned by the server, including
`VT_ARRAY` and `VT_BYREF` flags. `type` describes the decoded value.
For example, `VT_INT` and `VT_I4` both decode to `int32`. `VT_EMPTY` and
`VT_NULL` both have a JSON `null` value and a `type` of `"<nil>"`.

For scripts, test `qualityClass == "good"` or mask the parsed quality word
with `(code & 0xC0) == 0xC0`. Other classes are `uncertain`, `bad` and
`reserved`. `qualityDescription` is display text. Vendor and limit bits
remain in `quality`. `timestamp` preserves UTC sub-millisecond precision.
`timestampMs` gives Unix milliseconds. A zero FILETIME appears as
`1601-01-01T00:00:00Z`.

Failed batch rows contain `error`. HRESULT errors can also include
`operation` and `hresult`. A registration RPC failure stops the read. If a
later read RPC fails, earlier values remain in the output. Check the exit
status even when stdout contains valid JSON.

## Watch

```sh
go run ./cmd/opcda watch 'Pump.Speed'
go run ./cmd/opcda watch --interval 500ms --cycles 10 'Pump.Speed' 'Pump.Enabled'
go run ./cmd/opcda watch --summary --source device --cycles 5 'Pump.Speed'
```

`watch` registers all items once. The first read runs immediately. Defaults
are `--source cache`, `--interval 1s` and `--cycles 20`. The interval must be
a whole number of milliseconds from 1 ms through 1 hour. The cycle count
must be positive. Allow enough `OPCDA_TIMEOUT` for setup and all cycles.
The server can revise its update rate, so cached timestamps can repeat.

- **Default output.** Each cycle prints one compact JSON line in the
  [read format](#read). Per-item read failures appear in the output.
  Polling continues and the final exit status is nonzero. A failed RPC
  stops the command after any completed results have been printed.
- **`--summary`.** A completed run prints one report with requested and
  revised intervals, latency, deadline misses and sample counts.
  Check `failedSamples` and `firstError` even on a zero exit status.
  Successful reads count toward `goodSamples`, `badQualitySamples`,
  `uncertainQualitySamples` or `reservedQualitySamples`. A failed RPC
  stops the command before the final report.

Both modes require successful registration of every item.

## Properties

```sh
go run ./cmd/opcda properties 'Pump.Speed'
```

The object contains `itemId`, `descriptionStatus` and `properties`.
Description status is `available`, `empty`, `notProvided` or `error`.
A failed property keeps its error and the command exits unsuccessfully.
A property row for read/write access might look like this.

```json
{
  "id": 5,
  "name": "Item Access Rights",
  "dataType": "0x0003",
  "dataTypeName": "VT_I4 (int32)",
  "variantType": "VT_I4",
  "value": 3,
  "accessRights": ["read", "write"]
}
```

`dataType` and `dataTypeName` describe the advertised type. On a successful
read, `variantType` shows the actual VARTYPE and `value` holds the decoded
payload. The CLI adds annotations for [standard properties](usage.md#item-properties).

- Property 1 adds `canonicalTypeName` for the point's type. A value of 4
  means `VT_R4 (float32)` even if the property uses `VT_I2`.
- Property 3 adds `qualityClass` and `qualityDescription`. A value of 192
  means Good. Both properties require a 16-bit code for these annotations.
- Property 5 adds `accessRights` for 32-bit masks. An empty list means
  neither known bit is set. Unknown bits appear as `unknown(0x...)`.
  Missing or failed values omit the annotation. Advertised rights do
  not guarantee permission for the current account.

## Write

`write ITEM_ID VALUE [TYPE]` sends a real write. Use only a designated
writable test point when trying the command. The default type is `float32`.

```sh
go run ./cmd/opcda write 'Test.Speed' 12.5 float32
```

| Type | Input |
| --- | --- |
| `bool`, `string` | Boolean or quoted text |
| `int8`, `int16`, `int32`, `int64` and unsigned equivalents | Base-10 integer in range |
| `int`, `uint` | Explicit 32-bit `VT_INT` or `VT_UINT` |
| `float32`, `float64` | Finite decimal value |
| `date` | RFC 3339 timestamp such as `2026-01-01T00:00:00Z` |
| `currency`, `decimal` | Plain base-10 notation, up to 4 or 28 fractional digits respectively |
| `error` | Decimal or hexadecimal code |
| `empty`, `null` | Pass `""` for empty and `null` for null |

[Arrays and BYREF values](values.md#arrays) require the Go API.
The confirmation uses the same `value`, `type` and `variantType` fields
as [read](#read). They describe the request. For example, writing `42` with
type `int` produces the following confirmation.

```json
{
  "itemId": "Test.Counter",
  "value": 42,
  "type": "int32",
  "variantType": "VT_INT",
  "acknowledged": true
}
```

`"clamped": true` means the server limited the output. Clamping alone
returns exit status zero. The command never performs automatic readback.

A registration failure means no write was sent. A lost write response
means the request may have executed. A cleanup or output error can cause a
nonzero exit even after acknowledgement. Check the outcome before deciding
whether to retry. The CLI never retries writes.

## Troubleshooting

If a server is already selected, start with `go run ./cmd/opcda status`.
Then [read one known ItemID](#read). These checks require no address space
enumeration and help separate connection failures from item errors.

### Unknown CLSID or ProgID

Set the host and credentials, then run `go run ./cmd/opcda servers`.
Copy the desired class's `clsid` into `OPCDA_CLSID`. If [OPCEnum](#servers)
is unavailable, ask the server administrator for the CLSID. An explicit
CLSID skips the OPCEnum lookup. Unset it when testing a ProgID.

### Access denied during activation

[`0x80070005` (E_ACCESSDENIED)](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-erref/705fb797-2175-4a90-b5a3-3918024b10b8)
and [`0x00000005` (ERROR_ACCESS_DENIED)](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-erref/18d8fbe8-a967-4f1c-ae50-99ca8e491d2d)
both indicate that Windows denied access. The code alone cannot tell you why.

If another client connects, compare its host, CLSID, account and domain
with the [CLI settings](#connection-settings). Use `OPCDA_USERNAME`.
An explicit `OPCDA_DOMAIN` overrides the domain in `DOMAIN\user`.
If the failure names `RemoteActivation`, ask the administrator to check
DCOM launch and activation permissions for that account and server class.
Item access rights are checked later.

### Unknown ItemID or expensive browsing

[`0xC0040007` (OPC_E_UNKNOWNITEMID)](https://github.com/OPCF-Members/UA-.NET-Legacy/blob/master/SampleApplications/Include/opcerror.h)
during `AddItems` means the selected server did not recognize the ID.
Check the selected class, full path and suffix. A branch may have several
leaf items.

Run `go run ./cmd/opcda browse --organization` first. If it prints
`hierarchical` and you know the branch, list only that branch's leaves
with `go run ./cmd/opcda browse --leaves 'Pump'`. Copy a returned ID
exactly. On a busy server, avoid plain `browse`. Even a flat
[`--filter` query](#browse) can cause a full scan.

### Bad quality and a timestamp in 1601

`1601-01-01T00:00:00Z` is the [Windows FILETIME epoch](https://learn.microsoft.com/en-us/windows/win32/api/minwinbase/ns-minwinbase-filetime).
The server returned a zero timestamp. With `"qualityClass": "bad"`, a displayed
value of `0` is unreliable. Check the data source and compare a single
`read --source device` with the cached result. A successful RPC alone
does not establish freshness.

## Diagnostics

The CLI prints results to stdout and diagnostics to stderr. A completed
read, property query or write may produce output before a cleanup error.

For a timeout, inspect the phase and elapsed time alongside the original
error. For example, a network interaction can time out while the overall
command is still active.

```text
Timeout: phase=properties elapsed=10s context=active command_timeout=3m0s network_timeout=10s
```

A `context deadline exceeded` error can appear before `OPCDA_TIMEOUT`
expires. Read the `context` field together with `phase`.

- `active` means the phase still had time left. Check the failing RPC and
  `OPCDA_NETWORK_TIMEOUT` (10 seconds per network interaction by default).
  An internal RPC or cleanup deadline can also expire first.
- `deadline_exceeded` means the phase's context expired. Connection setup
  and the command share `OPCDA_TIMEOUT` (180 seconds by default). For
  `watch`, allow time for setup, all cycles and the last read.
- `canceled` means the phase was canceled. Cancellation or EOF alone
  does not establish a timeout.

Session close has a separate 10-second deadline and reports `phase=close`.
If a write times out, check the [write outcome](#write) before considering
another attempt.
