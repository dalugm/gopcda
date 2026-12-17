package opcda

import (
	"encoding/binary"
	"testing"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	"github.com/oiweiwei/go-msrpc/ndr"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	iopcserver "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
)

func TestAddGroupBindingsPreserveUnicodeNameAndOptionalPointers(t *testing.T) {
	for _, tt := range []struct {
		name     string
		deadband float32
	}{
		{name: "non-zero deadband", deadband: 12.5},
		{name: "explicit zero deadband", deadband: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const groupName = "\u03a9\U0001f642"
			request := persistentGroupRequest(groupName, 500, tt.deadband)
			wire, err := ndr.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}

			// The name is one BMP code point, one surrogate pair and a NUL.
			for _, offset := range []int{32, 40} {
				if got := binary.LittleEndian.Uint32(wire[offset:]); got != 4 {
					t.Fatalf("UTF-16 count at offset %d = %d, want 4: %x", offset, got, wire)
				}
			}
			if got := binary.LittleEndian.Uint32(wire[36:]); got != 0 {
				t.Fatalf("UTF-16 offset = %d, want 0: %x", got, wire)
			}

			// A null time bias must be followed by a non-null deadband pointer.
			if binary.LittleEndian.Uint32(wire[64:]) != 0 ||
				binary.LittleEndian.Uint32(wire[68:]) == 0 {
				t.Fatalf("unexpected optional group pointers: %x", wire)
			}

			var decoded iopcserver.AddGroupRequest
			if err := ndr.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Name != groupName || !decoded.Active || decoded.RequestedUpdateRate != 500 ||
				decoded.ClientGroup != 0 || decoded.PercentDeadband != tt.deadband ||
				decoded.NullMask != iopcserver.AddGroupNullMaskTimeBias {
				t.Fatalf("decoded persistent group: %+v", decoded)
			}
		})
	}
}

func TestServerStatePreservesStatusCodes(t *testing.T) {
	for _, tt := range []struct {
		code binding.ServerState
		want ServerState
	}{
		{binding.ServerStateStatusRunning, ServerRunning},
		{binding.ServerStateStatusFailed, ServerFailed},
		{binding.ServerStateStatusNoConfig, ServerNoConfig},
		{binding.ServerStateStatusSuspended, ServerSuspended},
		{binding.ServerStateStatusTest, ServerTest},
		{6, ServerCommFault}, // OPC_STATUS_COMM_FAULT in the DA 3.0 IDL.
		{0xffff, 0xffff},
	} {
		status, err := serverStatusFromResponse(&iopcserver.GetStatusResponse{
			ServerStatus: &binding.ServerStatus{
				StartTime:      &dtyp.Filetime{},
				CurrentTime:    &dtyp.Filetime{},
				LastUpdateTime: &dtyp.Filetime{},
				ServerState:    tt.code,
			},
		})
		if err != nil || status.State != tt.want {
			t.Fatalf("server state %d: got %+v, %v, want %d", tt.code, status, err, tt.want)
		}
	}
}

func TestServerBindingsDecodeGeneratedResponses(t *testing.T) {
	groupWire, err := ndr.Marshal(&iopcserver.AddGroupResponse{
		That:              &dcom.ORPCThat{},
		ServerGroup:       123,
		RevisedUpdateRate: 1000,
		Unknown:           &dcom.Unknown{Data: []byte{1, 2, 3, 4}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var group iopcserver.AddGroupResponse
	if err := ndr.Unmarshal(groupWire, &group); err != nil {
		t.Fatal(err)
	}
	if group.ServerGroup != 123 || group.RevisedUpdateRate != 1000 || group.Unknown == nil ||
		string(group.Unknown.Data) != "\x01\x02\x03\x04" {
		t.Fatalf("decoded AddGroup response: %+v", group)
	}

	statusResponse := &iopcserver.GetStatusResponse{
		That: &dcom.ORPCThat{},
		ServerStatus: &binding.ServerStatus{
			StartTime:         &dtyp.Filetime{LowDateTime: 0x11111111, HighDateTime: 0x22222222},
			CurrentTime:       &dtyp.Filetime{LowDateTime: 0x33333333, HighDateTime: 0x44444444},
			LastUpdateTime:    &dtyp.Filetime{LowDateTime: 0x55555555, HighDateTime: 0x66666666},
			ServerState:       binding.ServerStateStatusRunning,
			GroupCount:        2,
			Bandwidth:         100,
			MajorVersion:      3,
			MinorVersion:      2,
			BuildNumber:       7,
			VendorInformation: "\u03a9\u00e9",
		},
	}
	statusWire, err := ndr.Marshal(statusResponse)
	if err != nil {
		t.Fatal(err)
	}
	var decoded iopcserver.GetStatusResponse
	if err := ndr.Unmarshal(statusWire, &decoded); err != nil {
		t.Fatal(err)
	}
	status, err := serverStatusFromResponse(&decoded)
	if err != nil {
		t.Fatal(err)
	}
	want := statusResponse.ServerStatus
	if status.StartTime != filetimeUTC(*want.StartTime) ||
		status.CurrentTime != filetimeUTC(*want.CurrentTime) ||
		status.LastUpdateTime != filetimeUTC(*want.LastUpdateTime) ||
		status.VendorInfo != want.VendorInformation {
		t.Fatalf("decoded GetStatus response: %+v", status)
	}
}
