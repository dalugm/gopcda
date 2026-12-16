package main

import (
	"errors"
	"flag"
	"io"
	"slices"

	opcda "github.com/dalugm/gopcda"
)

type command struct {
	name       string
	progID     string
	itemID     string
	writeValue any
	readIDs    []string
	readSource opcda.ReadSource
	browse     browseOptions
	watch      watchOptions
}

func parseCommand(args []string) (*command, error) {
	if len(args) == 0 {
		return nil, errors.New(overview())
	}
	cmd := &command{name: args[0]}
	params := args[1:]
	if len(params) == 1 && isHelpFlag(params[0]) {
		return nil, flag.ErrHelp
	}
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
	case "read", "watch":
		flags := commandFlags(cmd.name)
		cmd.readSource = opcda.SourceDevice
		if cmd.name == "watch" {
			cmd.readSource = opcda.SourceCache
			cmd.watch.flags(flags)
		}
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
			return nil, usageError(cmd.name)
		}
		if cmd.name == "watch" {
			if err := cmd.watch.validate(); err != nil {
				return nil, err
			}
		}
	case "status", "capabilities":
		if len(params) != 0 {
			return nil, usageError(cmd.name)
		}
	case "resolve", "properties":
		if len(params) != 1 || params[0] == "" {
			return nil, usageError(cmd.name)
		}
		if cmd.name == "resolve" {
			cmd.progID = params[0]
		} else {
			cmd.itemID = params[0]
		}
	case "write":
		if len(params) < 2 || len(params) > 3 || params[0] == "" {
			return nil, usageError(cmd.name)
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
	default:
		return nil, usageError(cmd.name)
	}
	return cmd, nil
}

func commandFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}
