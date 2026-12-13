package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	opcda "github.com/dalugm/gopcda"
)

var usage = fmt.Sprintf(
	`usage: opcda resolve PROGID | status | browse [--filter PATTERN] | browse --organization | browse (--branches|--leaves) [--filter PATTERN] [PARENT_ID] | properties ITEM_ID | read [--source cache|device] ITEM_ID... | write ITEM_ID VALUE [TYPE] | poll ITEM_FILE INTERVAL [CYCLES] [cache|device]
Connection: OPCDA_HOST, OPCDA_CLSID or OPCDA_PROGID, OPCDA_DOMAIN, OPCDA_USERNAME, OPCDA_PASSWORD
Resolve uses the positional ProgID and ignores OPCDA_CLSID and OPCDA_PROGID.
Read source defaults to device. Browse --organization prints flat or hierarchical without enumerating items. Use --branches or --leaves to browse one level. Omit PARENT_ID for the root. Filter syntax depends on the server.
Optional: OPCDA_TIMEOUT=180s (connect + command), OPCDA_NETWORK_TIMEOUT=%s (per network interaction)
OPCDA_BATCH_SIZE=%d (items per RPC for read and poll), OPCDA_BROWSE_PAGE_SIZE=%d (names per browse page)
Write types: bool, int8/16/32/64, uint8/16/32/64, float32 (default), float64, string, date, currency, decimal, error, int, uint, empty, null`,
	opcda.DefaultNetworkTimeout,
	opcda.DefaultBatchSize,
	opcda.DefaultBrowsePageSize,
)

type server interface {
	GetServerStatus(context.Context) (*opcda.ServerStatus, error)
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
	pollingGroup
	ReadItems(context.Context, []string, opcda.ReadSource) ([]opcda.ReadResult, error)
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
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("%s", usage)
	}
	var writeValue any
	var poll *pollConfig
	var browse browseOptions
	readSource := opcda.SourceDevice
	params := args[1:]
	if args[0] == "browse" || args[0] == "read" {
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		if args[0] == "browse" {
			browse.flags(flags)
		} else {
			flags.Func("source", "read source (cache or device)", func(value string) error {
				var err error
				readSource, err = parseReadSource(value)
				return err
			})
		}
		if err := flags.Parse(params); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				_, err = fmt.Fprintln(out, usage)
			}
			return err
		}
		params = flags.Args()
	}
	switch args[0] {
	case "browse":
		if err := browse.setParent(params); err != nil {
			return err
		}
	case "status":
		if len(params) != 0 {
			return fmt.Errorf("%s", usage)
		}
	case "read":
		if len(params) == 0 || slices.Contains(params, "") {
			return fmt.Errorf("%s", usage)
		}
	case "resolve", "properties":
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("%s", usage)
		}
	case "write":
		if len(args) < 3 || len(args) > 4 || args[1] == "" {
			return fmt.Errorf("%s", usage)
		}
		kind := "float32"
		if len(args) == 4 {
			kind = args[3]
		}
		var err error
		writeValue, err = parseWriteValue(args[2], kind)
		if err != nil {
			return err
		}
	case "poll":
		var err error
		poll, err = parsePoll(args)
		if err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
	cfg, timeout, err := loadConfig(args[0], getenv)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	// Diagnostics are best effort; result output errors are returned to the caller.
	_, _ = fmt.Fprintf(diagnostics, "Connecting to %s (%s)...\n", cfg.Host, args[0])
	if args[0] == "resolve" {
		id, err := resolve(ctx, cfg, args[1])
		if err != nil {
			reportTimeout(
				ctx,
				diagnostics,
				err,
				"resolve",
				time.Since(started),
				timeout,
				cfg.NetworkTimeout,
			)
			return err
		}
		_, err = fmt.Fprintln(out, id)
		return err
	}
	srv, err := dial(ctx, cfg)
	if err != nil {
		reportTimeout(
			ctx,
			diagnostics,
			err,
			"connect",
			time.Since(started),
			timeout,
			cfg.NetworkTimeout,
		)
		return err
	}
	writeAcknowledged := false
	operationStarted := time.Now()
	defer func() {
		reportTimeout(
			ctx,
			diagnostics,
			retErr,
			args[0],
			time.Since(operationStarted),
			timeout,
			cfg.NetworkTimeout,
		)
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		cleanupStarted := time.Now()
		closeErr := srv.Close(cleanup)
		reportTimeout(
			cleanup,
			diagnostics,
			closeErr,
			"close",
			time.Since(cleanupStarted),
			timeout,
			cfg.NetworkTimeout,
		)
		if closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close session: %w", closeErr))
		}
		if writeAcknowledged && retErr != nil && !errors.Is(retErr, opcda.ErrWriteAcknowledged) {
			retErr = errors.Join(opcda.ErrWriteAcknowledged, retErr)
		}
	}()
	switch args[0] {
	case "properties":
		properties, err := srv.ItemProperties(ctx, args[1])
		if err != nil && properties == nil {
			return err
		}
		return errors.Join(err, printProperties(out, args[1], properties))
	case "poll":
		g, err := srv.AddGroup(ctx, "", poll.interval, 0)
		if err != nil {
			return err
		}
		return runPoll(ctx, poll, g, out, diagnostics)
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
		return browse.run(ctx, srv, out, diagnostics)
	case "write":
		status, writeErr := srv.WriteItemWithStatus(ctx, args[1], writeValue)
		if writeErr != nil && !errors.Is(writeErr, opcda.ErrWriteAcknowledged) {
			return writeErr
		}
		writeAcknowledged = true
		outputErr := json.NewEncoder(out).Encode(struct {
			ItemID       string `json:"itemId"`
			Value        any    `json:"value"`
			Type         string `json:"type"`
			Acknowledged bool   `json:"acknowledged"`
			Clamped      bool   `json:"clamped,omitempty"`
		}{args[1], writeValue, fmt.Sprintf("%T", writeValue), true, status == opcda.WriteClamped})
		if outputErr != nil {
			outputErr = fmt.Errorf("output write confirmation: %w", outputErr)
		}
		return errors.Join(writeErr, outputErr)
	case "read":
		return runRead(ctx, srv, params, readSource, out)
	}
	return nil
}
