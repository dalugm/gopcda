package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
)

func TestSingleItemOperationErrorPrecedesValidation(t *testing.T) {
	s := connectTestSessions(t, true, newRecoveryTestConn(1))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check := func(want error) {
		t.Helper()
		_, read := s.ReadItem(ctx, "")
		_, props := s.ItemProperties(ctx, "")
		_, writeID := s.WriteItem(ctx, "", Variant{Type: VTBool, Value: true})
		_, writeValue := s.WriteItem(ctx, "A", Variant{Type: VTR4})
		for name, err := range map[string]error{
			"read": read, "properties": props, "write ID": writeID, "write value": writeValue,
		} {
			if !errors.Is(err, want) {
				t.Errorf("%s: got %v, want %v", name, err, want)
			}
		}
		if !errors.Is(writeID, ErrWriteNotAttempted) ||
			!errors.Is(writeValue, ErrWriteNotAttempted) {
			t.Errorf("lost write outcome: %v, %v", writeID, writeValue)
		}
	}
	check(context.Canceled)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	check(ErrClosed)
}

func TestHRESULTClassification(t *testing.T) {
	err := hresultError("Read", "A", int32(-1))
	var hr *HRESULTError
	if !errors.As(err, &hr) || hr.Code != 0xffffffff || hr.ItemID != "A" {
		t.Fatal(err)
	}
}

func TestWriteUnknownPreservesTransportCause(t *testing.T) {
	c, g, wire := testPersistent()
	g.items["A"] = registeredItem{handle: 1, rights: 3}
	wire.fail = io.EOF
	result, err := c.writeItems(
		context.Background(),
		1,
		[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(1)}}},
	)
	if !errors.Is(err, ErrWriteOutcomeUnknown) || !errors.Is(err, io.EOF) ||
		!errors.Is(result[0].Error, ErrWriteOutcomeUnknown) {
		t.Fatalf("%v %v", err, result)
	}
	if wire.calls.Load() != 1 {
		t.Fatal("write retried")
	}
}

type contractConn struct {
	connection
	statusFunc func(context.Context) (*ServerStatus, error)
	close      func(context.Context) error
}

func (c *contractConn) status(ctx context.Context) (*ServerStatus, error) {
	return c.statusFunc(ctx)
}

func (c *contractConn) closeContext(ctx context.Context) error {
	if c.close != nil {
		return c.close(ctx)
	}
	return nil
}

func testConnect(ctx context.Context, c *contractConn) (*Server, error) {
	return connect(
		ctx,
		ServerConfig{},
		func(context.Context, ServerConfig) (connection, error) { return c, nil },
	)
}

func TestServerCloseImplementsCloserAndSharesCleanup(t *testing.T) {
	closed := 0
	c := &contractConn{close: func(ctx context.Context) error {
		closed++
		deadline, ok := ctx.Deadline()
		if !ok || ctx.Err() != nil || time.Until(deadline) > defaultCleanupTimeout {
			t.Errorf("unexpected cleanup deadline %v, err=%v", deadline, ctx.Err())
		}
		return io.ErrClosedPipe
	}}
	s, err := testConnect(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	var closer io.Closer = s
	if err := closer.Close(); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("lost cleanup failure: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.CloseContext(ctx); !errors.Is(err, io.ErrClosedPipe) || closed != 1 {
		t.Fatalf("CloseContext returned %v after %d cleanup attempts", err, closed)
	}
}

func TestSetupCancellationDoesNotCancelEstablishedSession(t *testing.T) {
	for range 100 {
		setup, cancel := context.WithCancel(context.Background())
		closed := 0
		c := &contractConn{
			statusFunc: func(ctx context.Context) (*ServerStatus, error) { return &ServerStatus{}, ctx.Err() },
			close:      func(context.Context) error { closed++; return nil },
		}
		s, err := testConnect(setup, c)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		if _, err = s.Status(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Status(context.Background()); !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil || closed != 1 {
			t.Fatal("duplicate cleanup", err, closed)
		}
	}
}

func TestCancelledSetupDoesNotDial(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := connect(ctx, ServerConfig{}, func(context.Context, ServerConfig) (connection, error) {
		t.Fatal("dialed cancelled setup")
		return nil, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCancellationAtDialCompletionCleansConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleaned := false
	_, err := connect(ctx, ServerConfig{}, func(context.Context, ServerConfig) (connection, error) {
		cancel()
		return &contractConn{close: func(context.Context) error { cleaned = true; return nil }}, nil
	})
	if !cleaned || !errors.Is(err, context.Canceled) {
		t.Fatal(cleaned, err)
	}
}

func TestStatusDeadlineAndCloseCancellation(t *testing.T) {
	started := make(chan struct{}, 2)
	c := &contractConn{statusFunc: func(ctx context.Context) (*ServerStatus, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	s, err := testConnect(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err = s.Status(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	<-started
	done := make(chan error, 1)
	go func() { _, err := s.Status(context.Background()); done <- err }()
	<-started
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestConcurrentCloseHonorsWaiterDeadlineAndRetainsFailure(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	c := &contractConn{
		close: func(context.Context) error { close(entered); <-resume; return io.ErrUnexpectedEOF },
	}
	s, err := testConnect(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = s.CloseContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(resume)
	if err = <-done; !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if err = s.Close(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("cleanup failure hidden", err)
	}
}

func TestItemErrorsExposeHRESULT(t *testing.T) {
	c, _, _ := testPersistent()
	items, err := c.addItems(context.Background(), 1, []string{"missing"})
	if err != nil {
		t.Fatal(err)
	}
	var hr *HRESULTError
	if !errors.As(items[0].Error, &hr) || hr.ItemID != "missing" {
		t.Fatal(items[0].Error)
	}
	r := &batchReadResponse{count: 1, states: []*binding.ItemState{{}}, errors: []int32{-1}}
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	if value := r.result(0, "A"); !errors.As(value.Error, &hr) || hr.ItemID != "A" {
		t.Fatal(value.Error)
	}
}

func TestReadTransportFailureReleasesGroupGate(t *testing.T) {
	c, g, wire := testPersistent()
	g.items["A"] = registeredItem{handle: 1, rights: 3}
	wire.fail = io.EOF
	if _, err := c.readItems(
		context.Background(),
		1,
		[]string{"A"},
		true,
	); !errors.Is(
		err,
		io.EOF,
	) {
		t.Fatal(err)
	}
	wire.fail = nil
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := c.readItems(ctx, 1, []string{"A"}, true); err != nil {
		t.Fatal(err)
	}
	if wire.calls.Load() != 2 {
		t.Fatal("unexpected implicit retry")
	}
}

func TestWriteFailurePreservesCompletedAndUnattemptedBatches(t *testing.T) {
	for _, failure := range []string{"transport", "missing results", "call HRESULT"} {
		t.Run(failure, func(t *testing.T) {
			c, g, wire := testPersistent()
			g.syncConn = &outcomeBatchConn{
				batchConn: wire,
				afterInvoke: func(op dcerpc.Operation, call int32) error {
					r := op.(*opcOp).resp.(*batchWriteResponse)
					if call == 1 {
						clear(r.errors)
						r.hresult = 0
						return nil
					}
					r.errors = nil
					switch failure {
					case "transport":
						return io.ErrUnexpectedEOF
					case "call HRESULT":
						r.hresult = -1
					}
					return nil
				},
			}
			const count = 2*DefaultBatchSize + 1
			values := make([]WriteRequest, count)
			for i := range count {
				id := fmt.Sprintf("tag%04d", i)
				g.items[id] = registeredItem{handle: uint32(i + 1), rights: 3}
				values[i] = WriteRequest{
					ItemID:  id,
					Variant: Variant{Type: VTR4, Value: float32(i)},
				}
			}
			result, err := c.writeItems(t.Context(), 1, values)
			if len(result) != count || wire.calls.Load() != 2 {
				t.Fatalf("got %d results and %d write calls", len(result), wire.calls.Load())
			}
			checkFailure := func(id string, err error) {
				t.Helper()
				if errors.Is(err, ErrWriteNotAttempted) {
					t.Fatalf("%s: sent write marked unattempted: %v", id, err)
				}
				if failure == "call HRESULT" {
					hr, ok := errors.AsType[*HRESULTError](err)
					if !ok || hr.Code != 0xffffffff || hr.ItemID != "" ||
						errors.Is(err, ErrWriteOutcomeUnknown) {
						t.Fatalf("%s: lost call HRESULT: %v", id, err)
					}
					return
				}
				if !errors.Is(err, ErrWriteOutcomeUnknown) {
					t.Fatalf("%s: expected unknown write outcome: %v", id, err)
				}
				if failure == "transport" && !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("%s: lost transport cause: %v", id, err)
				}
			}
			checkFailure("operation", err)
			for i := range count {
				id := fmt.Sprintf("tag%04d", i)
				if result[i].ItemID != id {
					t.Fatalf("write result %d belongs to %q, want %q", i, result[i].ItemID, id)
				}
				itemErr := result[i].Error
				switch {
				case i < DefaultBatchSize:
					if itemErr != nil {
						t.Fatalf("%s: lost completed write: %v", id, itemErr)
					}
				case i < 2*DefaultBatchSize:
					checkFailure(id, itemErr)
				default:
					if !errors.Is(itemErr, ErrWriteNotAttempted) ||
						errors.Is(itemErr, ErrWriteOutcomeUnknown) {
						t.Fatalf("%s: unexpected unsent outcome: %v", id, itemErr)
					}
				}
			}
		})
	}
}

func TestSingleWriteResultClassification(t *testing.T) {
	r := &batchWriteResponse{count: 1, errors: []int32{-1}}
	var hr *HRESULTError
	if _, err := r.singleResult("A"); !errors.As(err, &hr) || hr.Code != 0xffffffff {
		t.Fatal(err)
	}
	if _, err := (&batchWriteResponse{count: 1}).singleResult(
		"A",
	); !errors.Is(
		err,
		ErrWriteOutcomeUnknown,
	) {
		t.Fatal(err)
	}
}

func TestClosedAndRemovedGroupClassification(t *testing.T) {
	c, g, _ := testPersistent()
	g.closed = true
	if _, err := c.readItems(
		context.Background(),
		1,
		[]string{"A"},
		true,
	); !errors.Is(
		err,
		ErrGroupClosed,
	) {
		t.Fatal(err)
	}
	if _, err := c.readItems(
		context.Background(),
		99,
		[]string{"A"},
		true,
	); !errors.Is(
		err,
		ErrGroupClosed,
	) {
		t.Fatal(err)
	}
}
