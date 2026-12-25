package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	opcda "github.com/dalugm/gopcda"
)

type registrationOutput struct {
	ProgID             string   `json:"progId"`
	CLSID              string   `json:"clsid"`
	Description        string   `json:"description"`
	RegisteredVersions []string `json:"registeredVersions"`
	errorOutput
}

func printServers(out io.Writer, servers []opcda.ServerRegistration) error {
	rows := make([]registrationOutput, len(servers))
	var failures []error
	for i, server := range servers {
		rows[i] = registrationOutput{
			ProgID:             server.ProgID,
			CLSID:              server.CLSID,
			Description:        server.Description,
			RegisteredVersions: server.RegisteredVersions,
		}
		if server.Error != nil {
			rows[i].errorOutput = describeError(server.Error)
			failures = append(failures, fmt.Errorf("%s: %w", server.CLSID, server.Error))
		}
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return errors.Join(encoder.Encode(rows), errors.Join(failures...))
}

func runStatus(ctx context.Context, srv server, out io.Writer) error {
	status, err := srv.Status(ctx)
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
}

func runCapabilities(ctx context.Context, srv server, out io.Writer) error {
	caps, err := srv.Capabilities(ctx)
	if err != nil {
		return err
	}
	return printCapabilities(out, caps)
}

func printCapabilities(out io.Writer, caps opcda.ServerCapabilities) error {
	// OPC DA 3.00, "Required Interfaces", p. 22. A shared interface
	// belongs in both groups but does not establish DA conformance.
	byVersion := map[string][]string{"1.0": {}, "2.0": {}, "3.0": {}}
	if caps.BrowseAddressSpace {
		byVersion["1.0"] = append(byVersion["1.0"], "IOPCBrowseServerAddressSpace")
		byVersion["2.0"] = append(byVersion["2.0"], "IOPCBrowseServerAddressSpace")
	}
	if caps.ItemProperties {
		byVersion["2.0"] = append(byVersion["2.0"], "IOPCItemProperties")
	}
	if caps.DA3Browse {
		byVersion["3.0"] = append(byVersion["3.0"], "IOPCBrowse")
	}
	if caps.DA3ItemIO {
		byVersion["3.0"] = append(byVersion["3.0"], "IOPCItemIO")
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(struct {
		IOPCBrowseServerAddressSpace bool
		IOPCItemProperties           bool
		IOPCBrowse                   bool
		IOPCItemIO                   bool
		AvailableInterfacesByVersion map[string][]string `json:"availableInterfacesByVersion"`
	}{caps.BrowseAddressSpace, caps.ItemProperties, caps.DA3Browse, caps.DA3ItemIO, byVersion})
}
