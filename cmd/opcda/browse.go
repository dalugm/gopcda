package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
)

type browseOptions struct {
	organization, branches, leaves bool
	filter, parent                 string
}

func (b *browseOptions) flags(f *flag.FlagSet) {
	// A disabled mode could silently turn a scoped query into a flat browse.
	mode := func(dst *bool, name, usage string) {
		f.BoolFunc(name, usage, func(value string) error {
			if enabled, err := strconv.ParseBool(value); err != nil || !enabled {
				return fmt.Errorf("use --%s without a value or omit it", name)
			}
			*dst = true
			return nil
		})
	}
	mode(&b.organization, "organization", "print namespace organization without enumerating items")
	mode(&b.branches, "branches", "list immediate child branches")
	mode(&b.leaves, "leaves", "list immediate leaf ItemIDs")
	f.Func("filter", "server-specific browse filter", func(value string) error {
		if value == "" {
			return errors.New("empty pattern: omit --filter for an unfiltered browse")
		}
		b.filter = value
		return nil
	})
}

func (b *browseOptions) setParent(args []string) error {
	switch {
	case b.organization && (b.branches || b.leaves || b.filter != "" || len(args) != 0):
		return errors.New("--organization must be used by itself")
	case b.branches && b.leaves:
		return errors.New("choose either --branches or --leaves")
	case len(args) > 1:
		return errors.New("expected at most one parent branch ID after the browse options")
	case len(args) == 1:
		if !b.branches && !b.leaves {
			return errors.New("a parent branch ID requires --branches or --leaves")
		}
		if args[0] == "" {
			return errors.New("empty parent branch ID: omit the argument to browse the root")
		}
		b.parent = args[0]
	}
	return nil
}

func (b browseOptions) run(ctx context.Context, srv server, out, diagnostics io.Writer) error {
	if b.organization {
		kind, err := srv.QueryOrganization(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, kind)
		return err
	}
	var ids []string
	var err error
	label := "ItemIDs"
	switch {
	case b.branches:
		label = "branch IDs"
		ids, err = srv.BrowseBranches(ctx, b.parent, b.filter)
	case b.leaves:
		ids, err = srv.BrowseLeaves(ctx, b.parent, b.filter)
	default:
		ids, err = srv.BrowseItemIDs(ctx, b.filter)
	}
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
	_, err = fmt.Fprintf(diagnostics, "Browsed %d unique %s.\n", len(ids), label)
	return err
}
