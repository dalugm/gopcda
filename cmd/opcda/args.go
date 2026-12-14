package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	opcda "github.com/dalugm/gopcda"
)

var usage = fmt.Sprintf(
	`usage: opcda resolve PROGID | status | capabilities | browse [--filter PATTERN] | browse --organization | browse (--branches|--leaves) [--filter PATTERN] [PARENT_ID] | properties ITEM_ID | read [--source cache|device] ITEM_ID... | write ITEM_ID VALUE [TYPE] | poll ITEM_FILE INTERVAL [CYCLES] [cache|device]
Connection: OPCDA_HOST, OPCDA_CLSID or OPCDA_PROGID, OPCDA_DOMAIN, OPCDA_USERNAME, OPCDA_PASSWORD
Resolve uses the positional ProgID and ignores OPCDA_CLSID and OPCDA_PROGID.
Capabilities reports DA 2 and DA 3 server interfaces as JSON without browsing or reading items.
Read source defaults to device. Browse --organization prints flat or hierarchical without enumerating items. Use --branches or --leaves to browse one level. Omit PARENT_ID for the root. Filter syntax depends on the server.
Optional: OPCDA_TIMEOUT=%ds (connect + command), OPCDA_NETWORK_TIMEOUT=%s (per network interaction)
OPCDA_BATCH_SIZE=%d (items per RPC for read and poll), OPCDA_BROWSE_PAGE_SIZE=%d (names per browse page)
Write types: bool, int8/16/32/64, uint8/16/32/64, float32 (default), float64, string, date, currency, decimal, error, int, uint, empty, null`,
	defaultCommandTimeout/time.Second,
	opcda.DefaultNetworkTimeout,
	opcda.DefaultBatchSize,
	opcda.DefaultBrowsePageSize,
)

type command struct {
	name       string
	progID     string
	itemID     string
	writeValue any
	readIDs    []string
	readSource opcda.ReadSource
	browse     browseOptions
	poll       *pollConfig
}

func parseCommand(args []string) (*command, error) {
	if len(args) == 0 {
		return nil, errors.New(usage)
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		return nil, flag.ErrHelp
	}
	cmd := &command{name: args[0]}
	params := args[1:]
	switch cmd.name {
	case "browse":
		flags := commandFlags(cmd.name)
		cmd.browse.flags(flags)
		if err := flags.Parse(params); err != nil {
			return nil, err
		}
		if err := cmd.browse.setParent(flags.Args()); err != nil {
			return nil, err
		}
	case "read":
		flags := commandFlags(cmd.name)
		cmd.readSource = opcda.SourceDevice
		flags.Func("source", "read source (cache or device)", func(value string) error {
			source, err := parseReadSource(value)
			cmd.readSource = source
			return err
		})
		if err := flags.Parse(params); err != nil {
			return nil, err
		}
		cmd.readIDs = flags.Args()
		if len(cmd.readIDs) == 0 || slices.Contains(cmd.readIDs, "") {
			return nil, errors.New(usage)
		}
	case "status", "capabilities":
		if len(params) != 0 {
			return nil, errors.New(usage)
		}
	case "resolve", "properties":
		if len(params) != 1 || params[0] == "" {
			return nil, errors.New(usage)
		}
		if cmd.name == "resolve" {
			cmd.progID = params[0]
		} else {
			cmd.itemID = params[0]
		}
	case "write":
		if len(params) < 2 || len(params) > 3 || params[0] == "" {
			return nil, errors.New(usage)
		}
		kind := "float32"
		if len(params) == 3 {
			kind = params[2]
		}
		value, err := parseWriteValue(params[1], kind)
		if err != nil {
			return nil, err
		}
		cmd.itemID, cmd.writeValue = params[0], value
	case "poll":
		poll, err := parsePoll(params)
		if err != nil {
			return nil, err
		}
		cmd.poll = poll
	default:
		return nil, fmt.Errorf("unknown command %q\n%s", cmd.name, usage)
	}
	return cmd, nil
}

func commandFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}
