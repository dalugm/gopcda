package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
)

type browseOptions struct {
	organization, branches, leaves bool
	filterSet                      bool
	filter, parent                 string
}

func (b *browseOptions) flags(f *flag.FlagSet) {
	f.BoolVar(
		&b.organization,
		"organization",
		false,
		"print namespace organization without enumerating items",
	)
	f.BoolVar(&b.branches, "branches", false, "list immediate child branches")
	f.BoolVar(&b.leaves, "leaves", false, "list immediate leaf ItemIDs")
	f.Func("filter", "server-specific browse filter", func(value string) error {
		b.filter, b.filterSet = value, true
		return nil
	})
}

func (b *browseOptions) setParent(args []string) error {
	switch {
	case b.organization && (b.branches || b.leaves || b.filterSet || len(args) != 0):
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
		ids, err = srv.BrowseItemIDsFiltered(ctx, b.filter)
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
