# gopcda

[![Go Reference](https://pkg.go.dev/badge/github.com/dalugm/gopcda.svg)](https://pkg.go.dev/github.com/dalugm/gopcda)

A pure Go client for OPC Data Access (OPC DA). Discover servers, browse
ItemIDs, inspect properties, and read or write values directly over DCOM.

gopcda uses the synchronous interfaces in OPC DA 2.05a, including on
[DA 3.0 servers](docs/usage.md#server-capabilities) that expose them.
Subscriptions and asynchronous I/O are unsupported.

## Install

Use Go 1.26 or later.

```sh
go get github.com/dalugm/gopcda@latest
```

## Read an item

Use `ReadItem` for a single device read. It creates and removes a temporary
group on each call. For repeated reads, [register items once and poll a group](docs/usage.md#persistent-groups).

Set the [NTLM connection variables](docs/cli.md#connection-settings) for
your host, username, password and either a CLSID or ProgID. If you only
know the host and credentials, [list registered servers](docs/cli.md#servers).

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
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: read ITEM_ID")
		os.Exit(2)
	}
	if err := read(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func read(id string) error {
	setup, cancelSetup := context.WithTimeout(context.Background(), 10*time.Second)
	server, err := opcda.Connect(setup, opcda.ServerConfig{
		Host:     os.Getenv("OPCDA_HOST"),
		CLSID:    os.Getenv("OPCDA_CLSID"),
		ProgID:   os.Getenv("OPCDA_PROGID"),
		Domain:   os.Getenv("OPCDA_DOMAIN"),
		Username: os.Getenv("OPCDA_USERNAME"),
		Password: os.Getenv("OPCDA_PASSWORD"),
	})
	cancelSetup()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	result, err := server.ReadItem(ctx, id)
	cancel()
	err = errors.Join(err, server.Close())

	if result == nil {
		return err
	}
	if !result.Quality.IsGood() {
		return errors.Join(err, fmt.Errorf("%s: %s", id, result.Quality.Description()))
	}
	timestamp := result.SourceTimestamp.Format(time.RFC3339Nano)
	fmt.Printf("%s = %v at %s\n", id, result.Variant.Value, timestamp)
	return err
}
```

This example uses the API in the current checkout. Run it from the
repository root with the path to your file and a full ItemID.

```sh
go run /path/to/read.go 'Pump.Speed'
```

With good quality, the output looks like this.

```text
Pump.Speed = 12.5 at 2026-01-01T00:00:00.0000001Z
```

Reads, properties and writes share [`opcda.Variant`](docs/values.md).
`result.Variant.Type` preserves the OPC type and `result.Variant.Value`
holds the decoded Go value.

A completed read can return a sample alongside a cleanup error. The program
prints the good sample and still reports the error.

## Common tasks

| Task | How |
| --- | --- |
| [Find ItemIDs](docs/usage.md#browsing) | Check `QueryOrganization` first. On hierarchical servers, browse one branch at a time. |
| [Poll a group](docs/usage.md#registration-and-polling) | Use `ReadAll` or `ReadItems` with `SourceCache` or `SourceDevice`. |
| [Write values](docs/usage.md#writing-values) | Check each `WriteItems` result. A lost reply can leave the outcome unknown. The client never retries writes. |
| [Recover a session](docs/usage.md#automatic-reconnection) | Set `AutoReconnect` to `true` to restore groups and items after a disconnect. The default is `false`. |

## Try the CLI

[Set the connection variables](docs/cli.md#connection-settings), then run
these commands from the repository root. Replace `Pump.Speed` with your ItemID.

```sh
go run ./cmd/opcda status
go run ./cmd/opcda read 'Pump.Speed'
go run ./cmd/opcda watch --interval 1s --cycles 5 'Pump.Speed'
```

See [CLI troubleshooting](docs/cli.md#troubleshooting) for access errors,
unknown ItemIDs, timeouts and bad quality.

## Documentation

[Go guide](docs/usage.md) · [CLI](docs/cli.md) · [Value types](docs/values.md) ·
[Changelog](CHANGELOG.md) · [Security](SECURITY.md) · [MIT license](LICENSE)
