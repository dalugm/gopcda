package opcda

import (
	"context"
	"encoding/binary"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/oiweiwei/go-msrpc/ndr"
	browse "github.com/oiweiwei/go-opcda/opc/opcda/iopcbrowseserveraddressspace/v0"
)

// IEnumString::RemoteNext uses a conformant-varying pointer array:
// max_count, offset, actual_count, referents, deferred strings, fetched, HRESULT.
func nextFixture() []byte {
	b := make([]byte, 68)
	put := func(i int, v uint32) { binary.LittleEndian.PutUint32(b[i:], v) }
	put(8, 5)
	put(16, 2)
	put(20, 0x20000)
	put(24, 0x20004)
	put(28, 2)
	put(36, 2)
	put(40, 'A')
	put(44, 2)
	put(52, 2)
	put(56, 'B')
	put(60, 2)
	put(64, 1)
	return b
}

func TestEnumFinalPartialBatch(t *testing.T) {
	b := nextFixture()
	r := enumNextResponse{requested: 5}
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r.hresult != 1 || r.fetched != 2 || !reflect.DeepEqual(r.values, []string{"A", "B"}) {
		t.Fatalf("%+v", r)
	}
	for n := range b {
		r := enumNextResponse{requested: 5}
		if err := ndr.Unmarshal(b[:n], &r); err == nil {
			t.Fatalf("accepted truncation %d", n)
		}
	}
	for _, off := range []int{8, 12, 16, 60} {
		b := nextFixture()
		binary.LittleEndian.PutUint32(b[off:], 6)
		r := enumNextResponse{requested: 5}
		if err := ndr.Unmarshal(b, &r); err == nil {
			t.Fatalf("accepted invalid count at %d", off)
		}
	}
}

func TestCollectItemIDs(t *testing.T) {
	n := 0
	ids, err := collectItemIDs(
		context.Background(),
		func(context.Context) (*enumNextResponse, error) {
			n++
			if n == 1 {
				return &enumNextResponse{values: []string{"B", "A"}, fetched: 2}, nil
			}
			return &enumNextResponse{values: []string{"A", "C"}, fetched: 2, hresult: sFalse}, nil
		},
	)
	if err != nil || !reflect.DeepEqual(ids, []string{"A", "B", "C"}) || n != 2 {
		t.Fatalf("%v %v %d", ids, err, n)
	}
	for _, r := range []*enumNextResponse{{}, {hresult: -1}, {values: []string{""}, fetched: 1, hresult: sFalse}} {
		if _, err := collectItemIDs(
			context.Background(),
			func(context.Context) (*enumNextResponse, error) { return r, nil },
		); err == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := collectItemIDs(
		ctx,
		func(context.Context) (*enumNextResponse, error) { t.Fatal("called after cancel"); return nil, nil },
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatal(err)
	}
}

func TestBrowseStopsRepeatedFullPages(t *testing.T) {
	calls := 0
	ids, err := collectItemIDs(t.Context(), func(context.Context) (*enumNextResponse, error) {
		calls++
		if calls > 4 {
			t.Fatal("kept fetching pages without new IDs")
		}
		return &enumNextResponse{values: []string{"A", "B"}, fetched: 2}, nil
	})
	if ids != nil || err == nil || !strings.Contains(err.Error(), "no progress") || calls != 4 {
		t.Fatalf("got ids=%v, err=%v after %d calls", ids, err, calls)
	}
}

func TestBrowseToleratesOverlappingPages(t *testing.T) {
	pages := [][]string{
		{"A", "B"},
		{"B", "A"},
		{"A", "B"},
		{"B", "C"},
		{"A", "B"},
		{"C", "A"},
		{"B"},
	}
	ids, err := collectItemIDs(t.Context(), func(context.Context) (*enumNextResponse, error) {
		page := pages[0]
		pages = pages[1:]
		batch := &enumNextResponse{values: page, fetched: uint32(len(page))}
		if len(pages) == 0 {
			batch.hresult = sFalse
		}
		return batch, nil
	})
	if err != nil || !reflect.DeepEqual(ids, []string{"A", "B", "C"}) || len(pages) != 0 {
		t.Fatalf("ids=%v, err=%v, remaining pages=%d", ids, err, len(pages))
	}
}

func TestBrowseEnumeratorReference(t *testing.T) {
	// OBJREF_STANDARD for IEnumString, with an empty resolver DUALSTRINGARRAY.
	obj := make([]byte, 72)
	binary.LittleEndian.PutUint32(obj, 0x574f454d)
	binary.LittleEndian.PutUint32(obj[4:], 1)
	copy(obj[8:], enumStringSyntaxUUID.EncodeBinary())
	binary.LittleEndian.PutUint32(obj[28:], 1)
	binary.LittleEndian.PutUint64(obj[32:], 7)
	binary.LittleEndian.PutUint64(obj[40:], 9)
	obj[48] = 1
	binary.LittleEndian.PutUint16(obj[64:], 2)
	binary.LittleEndian.PutUint16(obj[66:], 1)
	b := make([]byte, 96)
	binary.LittleEndian.PutUint32(b[8:], 0x20000)
	binary.LittleEndian.PutUint32(b[12:], 72)
	binary.LittleEndian.PutUint32(b[16:], 72)
	copy(b[20:], obj)
	var r browse.BrowseOPCItemIDsResponse
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	std, err := decodeStandardReference(r.IEnumString.InterfacePointer(), enumStringSyntaxUUID)
	if err != nil || std.OXID != 7 || std.IPID.Data1 != 1 {
		t.Fatalf("%+v %v", std, err)
	}
	if _, err := decodeStandardReference(
		r.IEnumString.InterfacePointer(),
		browseSyntaxUUID,
	); err == nil {
		t.Fatal("accepted incorrect IID")
	}
	for n := range b {
		var r browse.BrowseOPCItemIDsResponse
		if err := ndr.Unmarshal(b[:n], &r); err == nil {
			t.Fatalf("accepted truncated pointer response %d", n)
		}
	}
	r.IEnumString.Data[0] = 0
	if _, err := decodeStandardReference(
		r.IEnumString.InterfacePointer(),
		enumStringSyntaxUUID,
	); err == nil {
		t.Fatal("accepted invalid OBJREF")
	}
}

type browseConnection struct {
	connection
	browse func(context.Context) ([]string, error)
}

func (c *browseConnection) browseItemIDs(
	ctx context.Context,
	_ browseQuery,
) ([]string, error) {
	return c.browse(ctx)
}

func TestBrowseServerDisconnectCancels(t *testing.T) {
	session, disconnect := context.WithCancel(context.Background())
	s := &Server{
		ctx: session,
		conn: &browseConnection{
			browse: func(ctx context.Context) ([]string, error) { disconnect(); <-ctx.Done(); return nil, ctx.Err() },
		},
	}
	if _, err := s.BrowseFlat(context.Background(), ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.conn = &browseConnection{
		browse: func(context.Context) ([]string, error) { t.Fatal("called after disconnect"); return nil, nil },
	}
	if _, err := s.BrowseFlat(context.Background(), ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBrowseTimeoutFetchingBatch(t *testing.T) {
	calls := 0
	ids, err := collectItemIDs(t.Context(), func(context.Context) (*enumNextResponse, error) {
		calls++
		if calls == 1 {
			return &enumNextResponse{values: []string{"A", "A", "B"}, fetched: 3}, nil
		}
		return nil, context.DeadlineExceeded
	})
	if ids != nil || !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "fetch browse batch 2 (2 unique ItemIDs received)") {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
}
