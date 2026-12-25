package main

import (
	"bytes"
	"strings"
	"testing"
)

func runHelp(t *testing.T, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	err := run(t.Context(), args, func(string) string {
		t.Fatal("read configuration for help")
		return ""
	}, &out, &diag, nil, nil)
	if err != nil || diag.Len() != 0 {
		t.Fatalf("%v: err=%v diagnostics=%q", args, err, diag.String())
	}
	for line := range strings.Lines(out.String()) {
		if len(strings.TrimSuffix(line, "\n")) > 80 {
			t.Errorf("%v: help line exceeds 80 columns: %q", args, line)
		}
	}
	return out.String()
}

func TestHelpOverview(t *testing.T) {
	got := runHelp(t, "help")
	if got != runHelp(t, "--help") || got != runHelp(t, "-h") {
		t.Fatal("top-level help forms disagree")
	}
	for _, section := range []string{"Usage", "Commands", "Connection", "Environment defaults"} {
		if !strings.Contains(got, section+"\n") {
			t.Errorf("missing section %q", section)
		}
	}
	if strings.Contains(got, "Write types") || strings.Contains(got, "--filter") {
		t.Fatal("unexpected command-specific details in the overview")
	}
}

func TestCommandHelp(t *testing.T) {
	index := runHelp(t, "help")
	for name, detail := range map[string]string{
		"status":       "vendor",
		"capabilities": "IOPCItemIO",
		"servers":      "OPCEnum",
		"browse":       "--leaves",
		"properties":   "ITEM_ID",
		"read":         "--source",
		"write":        "float32",
		"watch":        "--summary",
	} {
		if !strings.Contains(index, "\n  "+name+" ") {
			t.Errorf("missing command %q", name)
		}
		got := runHelp(t, "help", name)
		if got != runHelp(t, name, "-h") || got != runHelp(t, name, "--help") {
			t.Errorf("%s: help forms disagree", name)
		}
		if !strings.HasPrefix(got, "Usage\n  opcda "+name) || !strings.Contains(got, detail) {
			t.Errorf("%s: unexpected help %q", name, got)
		}
	}
}

func TestHelpArguments(t *testing.T) {
	if runHelp(t, "read", "--source", "cache", "-h") != runHelp(t, "help", "read") {
		t.Fatal("expected read help after a flag")
	}
	for _, args := range [][]string{{"help", "unknown"}, {"help", "read", "extra"}, {"unknown", "-h"}, {"read"}, {"write"}} {
		var out bytes.Buffer
		err := run(t.Context(), args, nil, &out, &out, nil, nil)
		if err == nil || out.Len() != 0 {
			t.Fatalf("%v: err=%v output=%q", args, err, out.String())
		}
		if (args[0] == "read" || args[0] == "write") &&
			strings.Contains(err.Error(), "Commands\n") {
			t.Errorf("%v: expected command-specific usage", args)
		}
	}
}

func TestHelpFlagsAsData(t *testing.T) {
	read, err := parseCommand([]string{"read", "--", "--help"})
	if err != nil || len(read.readIDs) != 1 || read.readIDs[0] != "--help" {
		t.Fatalf("expected a literal ItemID, got %+v, %v", read, err)
	}
	write, err := parseCommand([]string{"write", "Batch.Name", "-h", "string"})
	if err != nil || write.writeValue.Value != "-h" {
		t.Fatalf("expected a literal string value, got %+v, %v", write, err)
	}
}
