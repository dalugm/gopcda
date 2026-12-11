package opcda

import (
	"errors"
	"fmt"

	iopcserverlist "github.com/oiweiwei/go-opcda/opc/opccomn/iopcserverlist/v0"
)

// CLSIDFromProgID has the same opnum and wire layout on both interfaces.
type progIDRequest struct {
	iopcserverlist.ClassIDFromProgrammaticIDRequest
}

func (*progIDRequest) OpName() string { return "/IOPCServerList2/v0/CLSIDFromProgID" }

func resolvedCLSID(
	progID string,
	r *iopcserverlist.ClassIDFromProgrammaticIDResponse,
) (string, error) {
	if r.Return < 0 {
		return "", fmt.Errorf(
			"resolve ProgID %q: %w",
			progID,
			hresultError("OPCEnum CLSIDFromProgID", "", r.Return),
		)
	}
	if r.ClassID.GUID().IsZero() {
		return "", errors.New("OPCEnum returned invalid CLSID: CLSID must not be zero")
	}
	clsid := r.ClassID.String()
	if clsid == "" {
		return "", errors.New("OPCEnum returned invalid CLSID")
	}
	return clsid, nil
}
