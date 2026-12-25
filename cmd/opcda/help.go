package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	opcda "github.com/dalugm/gopcda"
)

type helpTopic struct {
	name    string
	summary string
	args    string
	details string
}

var helpTopics = []helpTopic{
	{
		name:    "servers",
		summary: "List OPC DA servers registered on the host",
		details: `Uses OPCEnum on OPCDA_HOST. Ignores OPCDA_CLSID and OPCDA_PROGID.
Prints progId, clsid, description and registeredVersions for each class.
The versions are DA registration categories reported by OPCEnum.
Listing does not start the registered servers or check their status.

Example
  opcda servers`,
	},
	{
		name:    "status",
		summary: "Show the server vendor, version and state",
		details: `Connects to the server selected by OPCDA_CLSID or OPCDA_PROGID.
OPCDA_CLSID takes precedence when both are set.
Use "opcda servers" to find registered servers on the host.`,
	},
	{
		name:    "capabilities",
		summary: "Check support for four OPC DA server interfaces",
		details: `JSON fields
  IOPCBrowseServerAddressSpace  DA 1.0 and 2.0 browsing
  IOPCItemProperties            DA 2.0 item properties
  IOPCBrowse                    DA 3.0 browsing
  IOPCItemIO                    DA 3.0 direct item access

availableInterfacesByVersion groups the available interfaces by DA version.
An empty list means none of the checked interfaces for that version exist.
This check creates no groups and does not browse or read items.
The results do not identify an exact OPC DA version.`,
	},
	{
		name:    "browse",
		summary: "Inspect the address space or list branches and items",
		args: `--organization
  opcda browse --branches [--filter PATTERN] [PARENT_ID]
  opcda browse --leaves [--filter PATTERN] [PARENT_ID]
  opcda browse [--filter PATTERN]`,
		details: `Options
  --organization    Print flat or hierarchical without listing items
  --branches        List immediate child branches
  --leaves          List immediate child ItemIDs
  --filter PATTERN  Pass a nonempty, quoted pattern to the server

Use mode flags without a value. Omit --filter to list all matches.
On hierarchical servers, omit PARENT_ID for the root or use a branch ID
exactly as printed. Put options before PARENT_ID.

Plain browse requests a flat listing and can scan the entire address space.
Filter syntax and search cost depend on the server.

Examples
  opcda browse --organization
  opcda browse --branches
  opcda browse --leaves --filter 'Pump*' 'Area1'`,
	},
	{
		name:    "properties",
		summary: "Show the properties of one item",
		args:    "ITEM_ID",
		details: `Example
  opcda properties Pump.Speed`,
	},
	{
		name:    "read",
		summary: "Read one or more items from the device or cache",
		args:    "[--source cache|device] ITEM_ID...",
		details: `The default source is device. Use --source cache for cached values.
Each sample includes the decoded type (type) and the OPC type (variantType).

Examples
  opcda read Pump.Speed
  opcda read --source cache Pump.Speed Pump.Enabled`,
	},
	{
		name:    "write",
		summary: "Write a value to one item",
		args:    "ITEM_ID VALUE [TYPE]",
		details: `The default type is float32.
The confirmation reports the requested value, type and variantType.

Write types
  bool, string, float32, float64
  int, int8, int16, int32, int64
  uint, uint8, uint16, uint32, uint64
  date, currency, decimal, error, empty, null

Examples
  opcda write Pump.Speed 12.5
  opcda write Pump.Enabled true bool`,
	},
	{
		name:    "watch",
		summary: "Read one or more items repeatedly using one group",
		args:    "[OPTIONS] ITEM_ID...",
		details: fmt.Sprintf(
			`Options
  --interval DURATION    Time between reads (default %s, 1ms to 1h)
  --cycles N             Number of reads (default %d)
  --source cache|device  Read source (default cache)
  --summary              Only print final timing and quality statistics

Put options before the ItemIDs. The first read starts immediately.
Each cycle prints one JSON line, an object for one item or an array for many.
The command timeout includes all cycles.

Examples
  opcda watch Pump.Speed
  opcda watch --interval 500ms --cycles 5 Pump.Speed Pump.Enabled
  opcda watch --summary --source device Pump.Speed`,
			defaultWatchInterval, defaultWatchCycles,
		),
	},
}

func overview() string {
	var b strings.Builder
	b.WriteString(`Usage
  opcda COMMAND [OPTIONS] [ARGUMENTS]
  opcda help [COMMAND]

Commands
`)
	for _, topic := range helpTopics {
		fmt.Fprintf(&b, "  %-14s%s\n", topic.name, topic.summary)
	}
	fmt.Fprintf(&b, `
Connection
  Host          OPCDA_HOST (required)
  Server        OPCDA_CLSID or OPCDA_PROGID (except for servers)
  Auth          OPCDA_AUTH=ntlm (default) or anonymous
  NTLM          OPCDA_USERNAME, OPCDA_PASSWORD, optional OPCDA_DOMAIN
  Anonymous     No credentials, RPC signing or encryption

Environment defaults
  OPCDA_TIMEOUT           %-6s Connection and command
  OPCDA_NETWORK_TIMEOUT   %-6s Each network interaction
  OPCDA_BATCH_SIZE        %-6d Items per RPC for read and watch
  OPCDA_BROWSE_PAGE_SIZE  %-6d Names per browse page

Run "opcda help COMMAND" or "opcda COMMAND --help" for details.`,
		fmt.Sprintf("%ds", defaultCommandTimeout/time.Second),
		opcda.DefaultNetworkTimeout, opcda.DefaultBatchSize, opcda.DefaultBrowsePageSize)
	return b.String()
}

func (t helpTopic) usage() string {
	s := "Usage\n  opcda " + t.name
	if t.args != "" {
		s += " " + t.args
	}
	return s
}

func isHelpFlag(arg string) bool {
	return arg == "-h" || arg == "--help"
}

func lookupHelp(name string) (helpTopic, error) {
	for _, topic := range helpTopics {
		if topic.name == name {
			return topic, nil
		}
	}
	return helpTopic{}, fmt.Errorf("unknown command %q\n\n%s", name, overview())
}

func printHelp(out io.Writer, args []string) error {
	if len(args) == 0 || (len(args) == 1 && isHelpFlag(args[0])) {
		_, err := fmt.Fprintln(out, overview())
		return err
	}
	if len(args) != 1 {
		return errors.New("help accepts at most one command")
	}
	topic, err := lookupHelp(args[0])
	if err != nil {
		return err
	}
	text := topic.usage() + "\n\n" + topic.summary + "."
	if topic.details != "" {
		text += "\n\n" + topic.details
	}
	_, err = fmt.Fprintln(out, text)
	return err
}

func usageError(name string) error {
	topic, err := lookupHelp(name)
	if err != nil {
		return err
	}
	return errors.New(topic.usage())
}
