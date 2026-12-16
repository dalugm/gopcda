package opcda

import (
	"encoding/binary"
	"errors"
	"testing"
	"unicode/utf16"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/ndr"
	iopcserverlist "github.com/oiweiwei/go-opcda/opc/opccomn/iopcserverlist/v0"
)

func TestProgIDWire(t *testing.T) {
	req := &progIDRequest{}
	req.This = orpcThis()
	req.ProgrammaticID = "Vendor.Server.1"
	if req.OpNum() != 5 || req.OpName() != "/IOPCServerList2/v0/CLSIDFromProgID" {
		t.Fatalf("unexpected RPC method %s (opnum %d)", req.OpName(), req.OpNum())
	}
	b, err := ndr.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	units := utf16.Encode([]rune("Vendor.Server.1\x00"))
	if binary.LittleEndian.Uint32(b[32:]) != uint32(len(units)) ||
		binary.LittleEndian.Uint32(b[36:]) != 0 ||
		binary.LittleEndian.Uint32(b[40:]) != uint32(len(units)) {
		t.Fatalf("string header: %x", b)
	}
	for i, u := range units {
		if binary.LittleEndian.Uint16(b[44+i*2:]) != u {
			t.Fatalf("string data: %x", b)
		}
	}
	// ORPCTHAT, inline CLSID (little-endian GUID fields), HRESULT.
	reply := []byte{
		0,
		0,
		0,
		0,
		0,
		0,
		0,
		0,
		0x51,
		0x6d,
		0x48,
		0x13,
		0x21,
		0x48,
		0xd2,
		0x11,
		0xa4,
		0x94,
		0x3c,
		0xb3,
		6,
		0xc1,
		0,
		0,
		0,
		0,
		0,
		0,
	}
	var r iopcserverlist.ClassIDFromProgrammaticIDResponse
	if err := ndr.Unmarshal(reply, &r); err != nil {
		t.Fatal(err)
	}
	if id, err := resolvedCLSID("Vendor.Server.1", &r); err != nil || id != opcEnumCLSID {
		t.Fatalf("%s %v", id, err)
	}
	for n := range reply {
		if err := ndr.Unmarshal(reply[:n], &r); err == nil {
			t.Fatalf("accepted truncation %d", n)
		}
	}
	binary.LittleEndian.PutUint32(reply[24:], 0x80040154)
	if err := ndr.Unmarshal(reply, &r); err != nil {
		t.Fatal(err)
	}
	_, err = resolvedCLSID("Vendor.Server.1", &r)
	var hr *HRESULTError
	if !errors.As(err, &hr) || hr.Code != 0x80040154 || hr.ItemID != "" {
		t.Fatalf("lost HRESULT: %v", err)
	}
	clear(reply)
	if err := ndr.Unmarshal(reply, &r); err != nil {
		t.Fatal(err)
	}
	if _, err := resolvedCLSID("missing", &r); err == nil {
		t.Fatal("accepted zero CLSID")
	}
}

func TestResolveRejectsMissingAndMalformedClassID(t *testing.T) {
	for _, id := range []*dcom.ClassID{nil, {Data1: 1, Data4: []byte{1}}} {
		resp := &iopcserverlist.ClassIDFromProgrammaticIDResponse{ClassID: id}
		if _, err := resolvedCLSID("Vendor.Server", resp); err == nil {
			t.Fatalf("accepted invalid CLSID: %#v", id)
		}
	}
}
