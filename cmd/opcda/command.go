package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	opcda "github.com/dalugm/gopcda"
)

type server interface {
	GetServerStatus(context.Context) (*opcda.ServerStatus, error)
	Capabilities(context.Context) (opcda.ServerCapabilities, error)
	QueryOrganization(context.Context) (opcda.NamespaceOrganization, error)
	BrowseItemIDsFiltered(context.Context, string) ([]string, error)
	BrowseBranches(context.Context, string, string) ([]string, error)
	BrowseLeaves(context.Context, string, string) ([]string, error)
	ItemProperties(context.Context, string) ([]opcda.ItemProperty, error)
	ReadItem(context.Context, string) (*opcda.ReadResult, error)
	WriteItemWithStatus(context.Context, string, any) (opcda.WriteStatus, error)
	AddGroup(context.Context, string, time.Duration, float32) (commandGroup, error)
	Close(context.Context) error
}

type commandGroup interface {
	AddItems(context.Context, []string) ([]*opcda.Item, error)
	ReadItems(context.Context, []string, opcda.ReadSource) ([]opcda.ReadResult, error)
	Remove(context.Context) error
	RevisedUpdateRate() time.Duration
}

type connector func(context.Context, opcda.ServerConfig) (server, error)

func run(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	out, diagnostics io.Writer,
	dial connector,
	resolve func(context.Context, opcda.ServerConfig, string) (string, error),
) (retErr error) {
	if len(args) > 0 && (args[0] == "help" || isHelpFlag(args[0])) {
		return printHelp(out, args[1:])
	}
	cmd, err := parseCommand(args)
	if errors.Is(err, flag.ErrHelp) {
		return printHelp(out, args[:1])
	}
	if err != nil {
		return err
	}
	cfg, timeout, err := loadConfig(cmd.name, getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	report := func(ctx context.Context, phase string, start time.Time, err error) {
		reportTimeout(ctx, diagnostics, err, phase, time.Since(start), timeout, cfg.NetworkTimeout)
	}

	started := time.Now()
	// Diagnostics are best effort; result output errors are returned to the caller.
	_, _ = fmt.Fprintf(diagnostics, "Connecting to %s (%s)...\n", cfg.Host, cmd.name)
	if cmd.name == "resolve" {
		id, err := resolve(ctx, cfg, cmd.progID)
		if err != nil {
			report(ctx, "resolve", started, err)
			return err
		}
		_, err = fmt.Fprintln(out, id)
		return err
	}
	srv, err := dial(ctx, cfg)
	if err != nil {
		report(ctx, "connect", started, err)
		return err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), cleanupTimeout)
		defer done()
		closeStarted := time.Now()
		closeErr := srv.Close(cleanup)
		report(cleanup, "close", closeStarted, closeErr)
		if closeErr != nil {
			// A successful write stays acknowledged even if session cleanup fails.
			if cmd.name == "write" && retErr == nil {
				retErr = opcda.ErrWriteAcknowledged
			}
			retErr = errors.Join(retErr, fmt.Errorf("close session: %w", closeErr))
		}
	}()

	started = time.Now()
	err = cmd.execute(ctx, srv, out, diagnostics)
	report(ctx, cmd.name, started, err)
	return err
}

func (cmd *command) execute(ctx context.Context, srv server, out, diagnostics io.Writer) error {
	switch cmd.name {
	case "properties":
		properties, err := srv.ItemProperties(ctx, cmd.itemID)
		if err != nil && properties == nil {
			return err
		}
		return errors.Join(err, printProperties(out, cmd.itemID, properties))
	case "watch":
		return cmd.runWatch(ctx, srv, out, diagnostics)
	case "capabilities":
		caps, err := srv.Capabilities(ctx)
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(struct {
			IOPCBrowseServerAddressSpace bool
			IOPCItemProperties           bool
			IOPCBrowse                   bool
			IOPCItemIO                   bool
		}{caps.BrowseAddressSpace, caps.ItemProperties, caps.Browse, caps.ItemIO})
	case "status":
		status, err := srv.GetServerStatus(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(
			out,
			"Server status: vendor=%q version=%q state=%d\n",
			status.VendorInfo,
			status.ProductVersion,
			status.State,
		)
		return err
	case "browse":
		return cmd.browse.run(ctx, srv, out, diagnostics)
	case "write":
		return runWrite(ctx, srv, cmd.itemID, cmd.writeValue, out)
	case "read":
		return runRead(ctx, srv, cmd.readIDs, cmd.readSource, out)
	default:
		return fmt.Errorf("unknown server command %q", cmd.name)
	}
}

func runWrite(ctx context.Context, srv server, id string, value any, out io.Writer) error {
	status, err := srv.WriteItemWithStatus(ctx, id, value)
	if err != nil && !errors.Is(err, opcda.ErrWriteAcknowledged) {
		return err
	}
	outputErr := json.NewEncoder(out).Encode(struct {
		ItemID       string `json:"itemId"`
		Value        any    `json:"value"`
		Type         string `json:"type"`
		Acknowledged bool   `json:"acknowledged"`
		Clamped      bool   `json:"clamped,omitempty"`
	}{id, value, fmt.Sprintf("%T", value), true, status == opcda.WriteClamped})
	if outputErr != nil {
		if err == nil {
			err = opcda.ErrWriteAcknowledged
		}
		return errors.Join(err, fmt.Errorf("output write confirmation: %w", outputErr))
	}
	return err
}
