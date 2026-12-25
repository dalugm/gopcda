# Go client guide

[README](../README.md) · [CLI](cli.md) · [Value types](values.md)

Import `github.com/dalugm/gopcda` as `opcda`. Call `Connect` once per session
and reuse the returned `*opcda.Server`. The library leaves configuration,
scheduling and logging to your application.

Examples follow the current branch. For a released version, use the guide
at its tag. See the [migration table](../CHANGELOG.md#breaking-go-api-changes)
when upgrading.

- [Connect](#connecting) · [Discover servers](#server-identification) · [Check interfaces](#server-capabilities)
- [Browse](#browsing) · [Inspect properties](#item-properties) · [Read](#reading-one-item) · [Poll a group](#persistent-groups) · [Write](#writing-values)
- [Handle results](#errors-and-data-quality) · [Reconnect](#automatic-reconnection) · [Close](#closing-a-session)

## Connecting

Pass a `ServerConfig` to `opcda.Connect(ctx, cfg)`. The host must allow DCOM
activation and access on TCP port 135 and the endpoint returned by activation.
You can cancel the setup context as soon as `Connect` returns. The session
stays open until you [close it](#closing-a-session). The
[README example](../README.md#read-an-item) uses separate deadlines for
setup and reading.

| Setting | Default | Scope |
| --- | --- | --- |
| `Host` | Required | Hostname or IP for both OPCEnum and server activation |
| `CLSID`, `ProgID` | Supply one to connect | A CLSID takes precedence |
| `AuthMode` | `opcda.AuthNTLM` | Authentication for the session, including reconnects |
| `NetworkTimeout` | `10s` | Each TCP dial or RPC network interaction |
| `BatchSize` | `512` | Items per group RPC, including registration during recovery |
| `BrowsePageSize` | `128` | Names per enumeration page |
| `AutoReconnect` | `false` | Restore an established session after a disconnect |

Zero timeout and size values select the defaults. Negative values fail
validation. A positive size must fit in a `uint32`. The timeout for a whole
operation comes from its context. Cleanup and keepalive have independent
deadlines.

### Authentication

NTLM requires `Username` and `Password`, including on Windows. It uses RPC
packet privacy. Set `Domain` separately or supply `DOMAIN\user` or
`user@example.test` in `Username`. An explicit `Domain` takes precedence.
The library never falls back to anonymous access.

Use `opcda.AuthAnonymous` only when the server administrator permits
unauthenticated RPC on an isolated network. Omit `Username`, `Password`
and `Domain`. This mode provides no signing or encryption. OPCEnum and
the selected server can have different access policies.

Set `cfg.Password` directly. Go's `encoding/json` ignores this field on
both input and output. Formatting the configuration with `%v`, `%+v` or
`%#v` shows the host and username and omits the password.

### Server identification

| What you know | What to do |
| --- | --- |
| Host and credentials | Call `opcda.ListServers(ctx, cfg)` to find registered classes. |
| ProgID | Set `cfg.ProgID` and leave `cfg.CLSID` empty. To resolve a name separately, use `opcda.ResolveProgID(ctx, cfg, progID)`. |
| CLSID | Set `cfg.CLSID` to activate directly. Invalid CLSIDs and failed activations return an error without trying the ProgID. |

Both discovery functions use OPCEnum on the target host and ignore the
identifiers in `cfg`. Listing uses `IOPCServerList` and `IEnumGUID`.
Resolution uses `IOPCServerList2`. If OPCEnum is unavailable, connect
with a known CLSID.

`ListServers` queries DA 1.0, 2.0 and 3.0 categories without activating
the registered servers. Results are deduplicated and sorted by CLSID.
`RegisteredVersions` lists matching categories in ascending order.
Check each `ServerRegistration.Error` before using `ProgID` or `Description`.
A class lookup failure still leaves its CLSID and categories available.
A completed list can accompany a cleanup error.

### Server capabilities

gopcda uses selected OPC DA 2.05a interfaces for browsing and synchronous
I/O. It does not support subscriptions, asynchronous I/O or enumeration
across object exporters.

`server.Status(ctx)` reports vendor, product version, timestamps and server
state. Compare `status.State` with `opcda.ServerRunning` (1), `ServerFailed`
(2), `ServerNoConfig` (3), `ServerSuspended` (4), `ServerTest` (5) or
`ServerCommFault` (6). These follow the OPC Foundation's
[OPCSERVERSTATE definition](https://github.com/OPCF-Members/UA-.NET-Legacy/blob/master/SampleApplications/Include/opcda.idl#L84-L92).
Unknown codes retain their numeric value.

`server.Capabilities(ctx)` probes four interfaces on the activated object
in one `RemQueryInterface` call and releases the references. It creates
no groups and accesses no items. `Connect` skips this probe. Successful
results are cached until the session is replaced.

| `ServerCapabilities` field | COM interface | DA version | Client use |
| --- | --- | --- | --- |
| `BrowseAddressSpace` | `IOPCBrowseServerAddressSpace` | 1.0 and 2.0 | Browsing |
| `ItemProperties` | `IOPCItemProperties` | 2.0 | Property queries |
| `DA3Browse` | `IOPCBrowse` | 3.0 | Detection only |
| `DA3ItemIO` | `IOPCItemIO` | 3.0 | Detection only |

Check the returned error first. A false field on a successful probe means
`E_NOINTERFACE`. A failed query or cleanup leaves the result uncached.
These flags cannot establish an exact DA revision, group support or item
permissions. Group I/O uses `IOPCSyncIO` on servers that expose it, including
[compatible DA 3.0 servers](https://www.advosol.com/OpcSpecs/OPCDA3.00.pdf#page=22).

## Browsing

An ItemID such as `Pump.Speed` identifies a point in the server's address
space. If you know the full ItemID, [read it directly](#reading-one-item).
The client preserves server-specific suffixes such as `.VALUE`. ItemIDs
must be nonempty valid UTF-8 without NUL.

| Call | Scope |
| --- | --- |
| `server.QueryOrganization(ctx)` | Returns `opcda.NamespaceFlat` or `opcda.NamespaceHierarchical` without enumeration. |
| `server.BrowseBranches(ctx, parent, filter)` | Immediate child branches on a hierarchical server. |
| `server.BrowseLeaves(ctx, parent, filter)` | Immediate leaf ItemIDs on a hierarchical server. |
| `server.BrowseFlat(ctx, filter)` | Flat search across the address space. An empty filter requests every item. |

Use `""` as the root parent or pass a returned branch ID unchanged.
An empty filter matches all entries in the requested scope. The server
defines filter syntax and cost. Hierarchical browsing resolves each distinct
child name with `GetItemID`. Prefer a known parent on large servers.

Enumeration returns sorted, unique, fully qualified IDs. `BrowsePageSize`
limits each `IEnumString.Next` call. The client collects all pages, and a
small page size can still require a full server-side search. Three consecutive
full pages without a new ID stop enumeration with an error. A partial final
page may contain only duplicates. A failed browse returns no partial list.

If a position change loses its reply, the returned error wraps both
`opcda.ErrBrowsePositionUnknown` and the RPC cause. Use a fresh session to
browse again. Existing groups, reads, writes and organization queries remain
independent.

### Item properties

`server.ItemProperties(ctx, id)` queries and reads advertised properties
through `IOPCItemProperties` without creating a group. A non-nil empty
slice means the server advertised none. Inspect each `ItemProperty.Error`
before using its `Variant`. The advertised type is `p.DataType`, the returned
type is `p.Variant.Type` and the decoded payload is `p.Variant.Value`.
A completed result can accompany a cleanup error.

| Property ID | Meaning |
| --- | --- |
| 1 | Canonical VARTYPE of the point, interpreted using the [type table](values.md#type-mapping) |
| 3 | Quality word |
| 5 | Server-advertised access rights |
| 100 | Engineering units |
| 101 (`opcda.PropertyItemDescription`) | Optional description in `Variant.Value`. `Name` labels the property itself. |
| 102, 103 | High and low engineering limits |

A missing property, an empty description and a failed property read are
distinct outcomes. See [CLI property output](cli.md#properties) for examples.

## Reading one item

`server.ReadItem(ctx, id)` creates a temporary group, reads the device,
then removes the group. A failed read returns a nil result. If the read
completed before cleanup failed, preserve both the non-nil result and the
error. Check [quality](#errors-and-data-quality) before using the sample.

`ReadItem`, `ReadItems` and `ReadAll` return each sample as an
[`opcda.Variant`](values.md). Given `v := result.Variant`, inspect `v.Type` for
the VARTYPE returned by the server and use `v.Value` for the decoded payload.
Check each group result's `Error` first. A failed row has a zero-value
`Variant`, which also represents a successful `VT_EMPTY` read.

See the [complete Go program](../README.md#read-an-item) for a single
device read with quality checks and session cleanup.

## Persistent groups

For repeated reads, create a group once, register the ItemIDs and reuse
the group. The server can revise the requested update rate. Your polling
interval controls when your application reads the group. A cache read
can return the same sample several times.

### Registration and polling

This program reads the server cache once per second until you press Ctrl+C.
It reports rejected ItemIDs and continues with the accepted ones. Each
read has its own deadline. If a later batch fails, the program prints
the results it received before returning the call error.

Use the same [NTLM settings](cli.md#connection-settings) as the
[single read](../README.md#read-an-item). Save this as `poll.go` outside
the repository and run it from the repository root with your own ItemIDs.

```sh
go run /path/to/poll.go 'Pump.Speed' 'Tank.Level'
```

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: poll ITEM_ID...")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, ids []string) error {
	setup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	server, err := opcda.Connect(setup, opcda.ServerConfig{
		Host:     os.Getenv("OPCDA_HOST"),
		CLSID:    os.Getenv("OPCDA_CLSID"),
		ProgID:   os.Getenv("OPCDA_PROGID"),
		Domain:   os.Getenv("OPCDA_DOMAIN"),
		Username: os.Getenv("OPCDA_USERNAME"),
		Password: os.Getenv("OPCDA_PASSWORD"),
	})
	if err != nil {
		return err
	}

	group, err := server.AddGroup(setup, "", time.Second, 0)
	if err != nil {
		return errors.Join(err, server.Close())
	}
	fmt.Fprintln(os.Stderr, "Server update interval", group.RevisedUpdateRate())

	items, err := group.AddItems(setup, ids)
	cancel()
	accepted := 0
	for _, item := range items {
		if item.Error != nil {
			fmt.Fprintln(os.Stderr, item.ItemID, item.Error)
			continue
		}
		accepted++
	}
	if err == nil && accepted == 0 {
		err = errors.New("no items registered")
	}
	if err == nil {
		err = poll(ctx, group)
	}
	return errors.Join(err, server.Close())
}

func poll(ctx context.Context, group *opcda.Group) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		results, err := group.ReadAll(readCtx, opcda.SourceCache)
		cancel()
		for _, r := range results {
			switch {
			case r.Error != nil:
				fmt.Fprintln(os.Stderr, r.ItemID, r.Error)
			case !r.Quality.IsGood():
				fmt.Fprintln(os.Stderr, r.ItemID, r.Quality.Description())
			default:
				fmt.Println(r.ItemID, r.Variant.Value, r.SourceTimestamp)
			}
		}
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
	}
}
```

`server.Close()` releases the group when polling stops. To keep the session
open for other work, [remove just the group](#removing-items-and-groups).

### Group and item settings

`AddGroup` creates an active group. Request a whole number of milliseconds
from 1 through 4,294,967,295 and a deadband percentage from 0 through 100.
`RevisedUpdateRate` reports the period the server accepted.

`AddItems` returns `[]opcda.Item` in request order, including duplicates and
items canceled before dispatch. Each entry is a snapshot. Repeated IDs reuse
the registration and cached metadata. The `uint32` client and server handles
belong to the current group registration. Keep the ItemID across reconnects
and call `AddItems` again if you need the new handles.

After registration succeeds, inspect `item.CanonicalType` for the
[VARTYPE](values.md#type-mapping). Use `item.AccessRights.CanRead()` and
`item.AccessRights.CanWrite()` to check the access the server advertises.
The server decides permissions on each operation.

| Call | Result order |
| --- | --- |
| `group.ReadAll(ctx, source)` | All registered items in registration order |
| `group.ReadItems(ctx, ids, source)` | Requested IDs in input order, including duplicates. A nil or empty selection requests nothing. |

Choose `opcda.SourceCache` or `opcda.SourceDevice` explicitly. Both methods
return `[]opcda.ReadResult`. On partial failure, uncompleted registered items
are absent. Local `ErrItemNotRegistered` results remain. Match results by
`ItemID` when an operation fails.

### Batching and concurrency

`BatchSize` limits items per RPC for registration, reading, writing and
removal. One group can be larger. At the default size, 1,000 registered
items require two read requests of 512 and 488 items.

Calls within a group wait for one another and respect cancellation.
Independent groups can read concurrently. Concurrent calls have no FIFO
guarantee. Queue writes in the application when order matters. Status
queries and group creation and removal share a serialized `IOPCServer`
connection, including temporary groups.

### Removing items and groups

- `group.SetActive(ctx, active)` changes the active state while preserving
  update rate and deadband.
- `group.RemoveItems(ctx, ids)` returns one error per distinct ID. A nil
  entry means removed or already unregistered. Rejections retain their
  registrations. A call error preserves confirmed removals but can leave
  remote state uncertain. Retire that group or session before reuse.
- `group.Remove(ctx)` releases the group. A removed group stays invalid
  even if the server reuses its handle. Removing registrations or groups
  leaves server points and device values untouched.

## Writing values

Use `server.WriteItem(ctx, id, variant)` for one occasional write. It uses a
temporary group. A non-nil `*opcda.WriteResult` means the server acknowledged
the write, even if a later cleanup step failed. A nil result means you need
to inspect the error to determine the outcome.

Both write methods require an [`opcda.Variant`](values.md#choosing-a-write-type).
Pass `result.Variant` to retain a sample's VARTYPE when writing it back.
For a new value, check the target's `Item.CanonicalType` from a successful
`AddItems` call and choose a [matching payload](values.md#type-mapping).

For repeated writes, register targets once and call `group.WriteItems(ctx, requests)`.
An empty or nil slice sends no write RPC. Use each ItemID once per call.
All occurrences of a duplicate ID are rejected locally with `ErrWriteNotAttempted`,
even across batch boundaries. Other valid requests proceed in input order.

```go
func writeSetpoints(ctx context.Context, group *opcda.Group) ([]opcda.WriteResult, error) {
	results, err := group.WriteItems(ctx, []opcda.WriteRequest{
		{ItemID: "Test.Speed", Variant: opcda.Variant{Type: opcda.VTR4, Value: float32(12.5)}},
		{ItemID: "Test.Level", Variant: opcda.Variant{Type: opcda.VTR8, Value: float64(3.25)}},
	})
	for _, r := range results {
		switch {
		case errors.Is(r.Error, opcda.ErrWriteOutcomeUnknown):
			fmt.Println(r.ItemID, "verify the value before retrying")
		case r.Error != nil:
			fmt.Println(r.ItemID, r.Error)
		case r.Status == opcda.WriteClamped:
			fmt.Println(r.ItemID, "server limited the output")
		}
	}
	return results, err
}
```

Each `results[i]` corresponds to `requests[i]`, even after a call error.
Check each result's `Error` before `Status` even when the call error is nil.

| Outcome | How to recognize it |
| --- | --- |
| Acknowledged | A non-nil single result or a present group entry with nil `Error`. `WriteOK` is ordinary success. `WriteClamped` means the server limited the output. |
| Acknowledged before cleanup failed | Single result plus an error matching `ErrWriteAcknowledged`. |
| Unsent | `ErrWriteNotAttempted`, including registration, validation or pre-dispatch failures. Other items may still have been sent. |
| Unconfirmed | `ErrWriteOutcomeUnknown`. The write may have executed. Verify the value before deciding whether to retry. |
| Rejected | A write HRESULT failure. Inspect `*opcda.HRESULTError` after checking the outcome errors above. |

**The client never replays writes.** Acknowledgement confirms the server
accepted the request. Neither method verifies the physical value, reads it
back automatically or restores a previous value.

## Errors and data quality

Check the operation error **and** each result's `Error`. A successful RPC
can contain per-item failures. On cancellation between batches, completed
results keep their original outcomes. Pending additions and removals preserve
the cancellation cause. When `S_FALSE` supplies only per-item errors, the
client preserves rejections. An item reported as successful still needs
its handle or value.

Use `errors.Is` for causes and `errors.AsType` for typed errors. For example,
given a call or item error `err`, inspect the original HRESULT with

```go
if hr, ok := errors.AsType[*opcda.HRESULTError](err); ok {
	fmt.Printf("%s item=%q HRESULT=0x%08X\n", hr.Operation, hr.ItemID, hr.Code)
}
```

`ErrClosed` identifies a closed session and `ErrGroupClosed` a closed group.
Group errors include the operation and group name. Use the wrapped causes
for decisions. The application controls logging.

A successful read can still carry Bad or Uncertain quality. `Quality` retains
all 16 bits, including vendor and limit bits. Use `IsGood`, `IsBad` and
`IsUncertain` for classification and `Description` for display.
`SourceTimestamp` is a UTC `time.Time` with 100 ns FILETIME precision.
Use `SourceTimestamp.UnixMilli()` for Unix milliseconds. A zero FILETIME
maps to `1601-01-01T00:00:00Z`. Check quality and freshness before acting
on a value.

Per-item `Error` fields are excluded from JSON. Applications that publish
results should encode failures explicitly. In particular, check
`WriteResult.Error` before reporting `Status` as an acknowledgement.

### Connection errors

- Test `errors.Is(err, context.DeadlineExceeded)` before `context.Canceled`.
  Forwarding a setup deadline to a transport can preserve both causes.
- Use `errors.As` with `net.Error` to detect network timeouts. Internal RPC
  deadlines can expire while the caller's context is still active.
- `io.EOF` during binding indicates a closed connection. It does not identify
  a timeout. Your application decides whether to retry initial setup.

## Automatic reconnection

Server keepalive starts during connection setup, even with no groups.
If the initial DCOM ping set cannot be established, `Connect` fails.
Canceling a ping-set update before dispatch leaves the session usable.
An uncertain update counts as a keepalive failure.

Set `cfg.AutoReconnect = true` before `Connect` to enable recovery after
the first successful connection. With the default setting, the application
handles later disconnections.

1. A recognized session loss, terminal keepalive failure or network failure
   on a persistent RPC connection triggers recovery. Caller cancellation,
   one rejected item or Bad quality alone does not trigger it. A confirmed
   disconnect during cleanup can still trigger recovery after cancellation.
2. The client waits for in-flight calls, closes the old session and reconnects
   immediately. Failed attempts are cleaned up before a five-second wait.
   `Close` interrupts the wait.
3. Continue using the original `*opcda.Server` and `*opcda.Group`. The client
   recreates groups with the requested update rate, deadband and last confirmed
   active state. It registers confirmed ItemIDs in order using fresh handles.

An interrupted call returns its observed results and error. Later calls wait
within their own contexts. A write that expires while waiting is unsent.
An in-flight write with an unknown outcome stays unconfirmed.

`ReadAll` includes items rejected during restoration with their individual
errors. Successful registrations remain usable. Call `AddItems` again to
retry rejected registrations or refresh handle snapshots. Rejection of an
entire group surfaces on that group's operations.

## Closing a session

`server.Close()` implements `io.Closer` and uses a fresh 10-second deadline.
Use `server.CloseContext(ctx)` to set a different deadline. Both return
cleanup errors. Closing cancels pending operations and releases groups,
server references, ping sets and connections.

The first caller starts cleanup. Concurrent callers may stop waiting when
their own contexts expire. If the initiating deadline expires, local teardown
continues after in-flight calls unwind. Remote cleanup may remain incomplete.
Later calls return the original result without repeating cleanup.
