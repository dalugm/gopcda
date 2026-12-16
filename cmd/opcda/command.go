package main

import (
	"context"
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
	listServers func(context.Context, opcda.ServerConfig) ([]opcda.ServerRegistration, error),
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
	if cfg.AuthMode == opcda.AuthAnonymous {
		_, _ = fmt.Fprintln(
			diagnostics,
			"Anonymous RPC has no authentication, signing or encryption.",
		)
	}
	_, _ = fmt.Fprintf(diagnostics, "Connecting to %s (%s)...\n", cfg.Host, cmd.name)
	if cmd.name == "servers" {
		servers, err := listServers(ctx, cfg)
		report(ctx, cmd.name, started, err)
		if servers == nil && err != nil {
			return err
		}
		return errors.Join(err, printServers(out, servers))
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
		return runProperties(ctx, srv, cmd.itemID, out)
	case "watch":
		return cmd.runWatch(ctx, srv, out, diagnostics)
	case "capabilities":
		return runCapabilities(ctx, srv, out)
	case "status":
		return runStatus(ctx, srv, out)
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
