package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type groupErrorConn struct {
	connection
	err      error
	calls    int
	items    []Item
	reads    []ReadResult
	writes   []WriteResult
	outcomes map[string]error
}

func (c *groupErrorConn) addItems(context.Context, int, []string) ([]Item, error) {
	c.calls++
	return c.items, c.err
}

func (c *groupErrorConn) readAll(context.Context, int, bool) ([]ReadResult, error) {
	c.calls++
	return c.reads, c.err
}

func (c *groupErrorConn) readItems(context.Context, int, []string, bool) ([]ReadResult, error) {
	c.calls++
	return c.reads, c.err
}

func (c *groupErrorConn) writeItems(
	context.Context,
	int,
	[]WriteRequest,
) ([]WriteResult, error) {
	c.calls++
	return c.writes, c.err
}

func (c *groupErrorConn) removeItems(context.Context, int, []string) (map[string]error, error) {
	c.calls++
	return c.outcomes, c.err
}

func (c *groupErrorConn) removeGroup(context.Context, int) (bool, error) {
	c.calls++
	return false, c.err
}

func (c *groupErrorConn) setGroupActive(context.Context, int, bool) error {
	c.calls++
	return c.err
}

func TestGroupErrorsPreserveContextCausesAndResults(t *testing.T) {
	for _, operation := range []struct {
		name   string
		prefix string
		call   func(context.Context, *Group) (any, error)
	}{
		{"add", "add items to group %q", func(ctx context.Context, g *Group) (any, error) {
			return g.AddItems(ctx, []string{"A", "B"})
		}},
		{"read", "read group %q", func(ctx context.Context, g *Group) (any, error) {
			return g.ReadAll(ctx, SourceDevice)
		}},
		{"read items", "read items from group %q", func(ctx context.Context, g *Group) (any, error) {
			return g.ReadItems(ctx, []string{"A", "B"}, SourceCache)
		}},
		{"write items", "write items to group %q", func(ctx context.Context, g *Group) (any, error) {
			return g.WriteItems(ctx, []WriteRequest{{ItemID: "A", Variant: Variant{Type: VTI4, Value: int32(1)}}, {ItemID: "B", Variant: Variant{Type: VTI4, Value: int32(2)}}})
		}},
		{"remove items", "remove items from group %q", func(ctx context.Context, g *Group) (any, error) {
			return g.RemoveItems(ctx, []string{"A", "B"})
		}},
		{"remove", "remove group %q", func(ctx context.Context, g *Group) (any, error) {
			return nil, g.Remove(ctx)
		}},
		{"set active", "set group %q active=false", func(ctx context.Context, g *Group) (any, error) {
			return nil, g.SetActive(ctx, false)
		}},
	} {
		for _, scenario := range []string{"success", "transport", "HRESULT", "closed group", "canceled", "deadline", "closed session"} {
			t.Run(operation.name+"/"+scenario, func(t *testing.T) {
				itemErr := hresultError("item operation", "B", -1)
				conn := &groupErrorConn{
					items: []Item{
						{ItemID: "A", ServerHandle: 1},
						{ItemID: "B", Error: itemErr},
					},
					reads: []ReadResult{
						{
							ItemID:          "A",
							Variant:         Variant{Type: VTR4, Value: float32(2)},
							Quality:         0x44,
							SourceTimestamp: time.UnixMilli(1234).UTC(),
						},
						{ItemID: "B", Error: itemErr},
					},
					writes: []WriteResult{
						{ItemID: "A", Status: WriteClamped},
						{ItemID: "B", Error: itemErr},
					},
					outcomes: map[string]error{"A": nil, "B": itemErr},
				}
				g := &Group{name: `process "A"`, server: &Server{ctx: t.Context(), conn: conn}}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var cause error
				beforeRPC := false
				switch scenario {
				case "transport":
					cause = io.EOF
					if operation.name == "write items" {
						cause = unknownWrite(cause)
						conn.writes[1].Error = cause
					}
				case "HRESULT":
					cause = hresultError("group operation", "", -1)
				case "closed group":
					cause = ErrGroupClosed
				case "canceled":
					cancel()
					cause, beforeRPC = context.Canceled, true
				case "deadline":
					var done context.CancelFunc
					ctx, done = context.WithTimeout(ctx, -1)
					defer done()
					cause, beforeRPC = context.DeadlineExceeded, true
				case "closed session":
					g.server.closed = true
					cause, beforeRPC = ErrClosed, true
				}
				conn.err = cause
				wantReads := slices.Clone(conn.reads)
				wantWrites := slices.Clone(conn.writes)
				wantOutcomes := maps.Clone(conn.outcomes)
				result, err := operation.call(ctx, g)
				if !errors.Is(err, cause) {
					t.Fatalf("lost operation cause: %v, want %v", err, cause)
				}
				if err != nil {
					prefix := "opcda: " + fmt.Sprintf(operation.prefix, g.name) + ": "
					if !strings.HasPrefix(err.Error(), prefix) {
						t.Fatalf("missing operation context: %v", err)
					}
				}
				if scenario == "HRESULT" {
					var hr *HRESULTError
					if !errors.As(err, &hr) || !errors.Is(hr, cause) {
						t.Fatalf("lost HRESULT identity: %v", err)
					}
				}
				if scenario == "transport" && operation.name == "write items" &&
					(!errors.Is(err, ErrWriteOutcomeUnknown) || !errors.Is(err, io.EOF)) {
					t.Fatalf("lost unknown write outcome: %v", err)
				}
				if beforeRPC {
					if conn.calls != 0 {
						t.Fatal("operation reached transport after local rejection")
					}
					if items, ok := result.([]Item); ok {
						if len(items) != 2 {
							t.Fatalf("missing rejected registrations: %v", items)
						}
						for i, id := range []string{"A", "B"} {
							if items[i].ItemID != id ||
								!errors.Is(items[i].Error, cause) {
								t.Fatalf("lost registration failure for %q: %+v", id, items[i])
							}
						}
					}
					if writes, ok := result.([]WriteResult); ok {
						if len(writes) != 2 {
							t.Fatalf("missing rejected writes: %v", writes)
						}
						for i, id := range []string{"A", "B"} {
							itemErr := writes[i].Error
							if writes[i].ItemID != id || !errors.Is(itemErr, cause) ||
								!errors.Is(itemErr, ErrWriteNotAttempted) {
								t.Fatalf("lost local write outcome for %q: %v", id, itemErr)
							}
						}
					}
					if outcomes, ok := result.(map[string]error); ok {
						if len(outcomes) != 2 {
							t.Fatalf("missing rejected items: %v", outcomes)
						}
						for _, itemErr := range outcomes {
							if !errors.Is(itemErr, cause) {
								t.Fatalf("lost local item outcome: %v", itemErr)
							}
						}
					}
					return
				}
				if conn.calls != 1 {
					t.Fatalf("operation attempted %d times, want once", conn.calls)
				}
				switch values := result.(type) {
				case []Item:
					if !reflect.DeepEqual(values, []Item{
						{ItemID: "A", ServerHandle: 1},
						{ItemID: "B", Error: itemErr},
					}) {
						t.Fatalf("item outcomes changed: %+v", values)
					}
				case []ReadResult:
					if !reflect.DeepEqual(values, wantReads) {
						t.Fatalf("read observations changed: %+v", values)
					}
				case []WriteResult:
					if !slices.Equal(values, wantWrites) {
						t.Fatalf("write results changed: %+v", values)
					}
				case map[string]error:
					if !reflect.DeepEqual(values, wantOutcomes) {
						t.Fatalf("per-item outcomes changed: %v", values)
					}
				}
			})
		}
	}
}

func TestGroupReadValidationIncludesOperationContext(t *testing.T) {
	conn := &apiConn{}
	g := &Group{name: "process", server: &Server{ctx: t.Context(), conn: conn}}
	for _, subset := range []bool{false, true} {
		var err error
		if subset {
			_, err = g.ReadItems(t.Context(), nil, 0)
		} else {
			_, err = g.ReadAll(t.Context(), 0)
		}
		if err == nil || !strings.Contains(err.Error(), `group "process"`) || conn.calls != 0 {
			t.Fatalf("invalid source lost group context or reached transport: %v", err)
		}
	}
}
