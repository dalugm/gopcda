package main

import (
	"bufio"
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

const usage = "usage: opcda resolve PROGID | status | browse [--organization | --filter PATTERN] | properties ITEM_ID | read [--source cache|device] ITEM_ID... | write ITEM_ID VALUE [TYPE] | poll ITEM_FILE INTERVAL [CYCLES] [cache|device]\nConnection: OPCDA_HOST, OPCDA_CLSID or OPCDA_PROGID, OPCDA_DOMAIN, OPCDA_USERNAME, OPCDA_PASSWORD\nResolve uses the positional ProgID and ignores OPCDA_CLSID and OPCDA_PROGID.\nRead source defaults to device. Browse --organization prints flat or hierarchical without enumerating items. Browse filter syntax depends on the server.\nOptional: OPCDA_TIMEOUT=180s (connect + command), OPCDA_NETWORK_TIMEOUT=10s (per network interaction)\nWrite types: bool, int8/16/32/64, uint8/16/32/64, float32 (default), float64, string, date, currency, decimal, error, int, uint, empty, null"

type server interface {
	GetServerStatus(context.Context) (*opcda.ServerStatus, error)
	QueryOrganization(context.Context) (opcda.NamespaceOrganization, error)
	BrowseItemIDsFiltered(context.Context, string) ([]string, error)
	ItemProperties(context.Context, string) ([]opcda.ItemProperty, error)
	ReadItem(context.Context, string) (*opcda.ReadResult, error)
	WriteItem(context.Context, string, any) error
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
	var filter string
	var filterSet bool
	var showOrganization bool
	readSource := opcda.SourceDevice
	params := args[1:]
	if args[0] == "browse" || args[0] == "read" {
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		if args[0] == "browse" {
			flags.BoolVar(
				&showOrganization,
				"organization",
				false,
				"print namespace organization without enumerating items",
			)
			flags.Func("filter", "server-specific browse filter", func(value string) error {
				filter, filterSet = value, true
				return nil
			})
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
		if showOrganization && filterSet {
			return errors.New("--organization and --filter cannot be combined")
		}
		params = flags.Args()
	}
	switch args[0] {
	case "status", "browse":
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
		if writeAcknowledged && retErr != nil {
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
		if showOrganization {
			kind, err := srv.QueryOrganization(ctx)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, kind)
			return err
		}
		ids, err := srv.BrowseItemIDsFiltered(ctx, filter)
		if err != nil {
			return err
		}
		w := bufio.NewWriter(out)
		for _, id := range ids {
			if _, err := fmt.Fprintln(w, id); err != nil {
				return err
			}
		}
		if err := w.Flush(); err != nil {
			return err
		}
		_, err = fmt.Fprintf(diagnostics, "Browsed %d unique ItemIDs.\n", len(ids))
		return err
	case "write":
		if err := srv.WriteItem(ctx, args[1], writeValue); err != nil {
			return err
		}
		writeAcknowledged = true
		err := json.NewEncoder(out).Encode(struct {
			ItemID       string `json:"itemId"`
			Value        any    `json:"value"`
			Type         string `json:"type"`
			Acknowledged bool   `json:"acknowledged"`
		}{args[1], writeValue, fmt.Sprintf("%T", writeValue), true})
		if err != nil {
			return fmt.Errorf("output write confirmation: %w", err)
		}
		return nil
	case "read":
		return runRead(ctx, srv, params, readSource, out)
	}
	return nil
}
