package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	opcda "github.com/dalugm/gopcda"
)

// reportTimeout records observed state without assigning the timeout to a
// particular layer. Internal RPC or cleanup deadlines can expire while ctx is
// still active. Diagnostics must not alter the returned error chain.
func reportTimeout(ctx context.Context, out io.Writer, err error, phase string,
	elapsed, commandTimeout, networkTimeout time.Duration,
) {
	if !errors.Is(err, context.DeadlineExceeded) {
		if networkErr, ok := errors.AsType[net.Error](err); !ok || !networkErr.Timeout() {
			return
		}
	}
	state := "active"
	switch ctx.Err() {
	case context.DeadlineExceeded:
		state = "deadline_exceeded"
	case context.Canceled:
		state = "canceled"
	}
	_, _ = fmt.Fprintf(out,
		"Timeout: phase=%s elapsed=%s context=%s command_timeout=%s network_timeout=%s\n",
		phase, elapsed.Round(time.Millisecond), state, commandTimeout, networkTimeout)
}

// formatCommandError adds write outcome details at the CLI boundary. The library
// remains silent, and run returns its original error chain for programmatic use.
func formatCommandError(command string, err error) string {
	message := err.Error()
	if command == "write" {
		switch {
		case errors.Is(err, opcda.ErrWriteAcknowledged):
			return message + "\nThe server acknowledged the write. Do not repeat it solely because this command failed."
		case errors.Is(err, opcda.ErrWriteOutcomeUnknown):
			return message + "\nWrite outcome unknown: the request may have executed. Verify the value before retrying."
		case errors.Is(err, opcda.ErrWriteNotAttempted):
			message += "\nWrite not attempted: no write request was sent."
		}
	}
	return message
}

type errorOutput struct {
	Error     string `json:"error,omitempty"`
	Operation string `json:"operation,omitempty"`
	HRESULT   string `json:"hresult,omitempty"`
}

func describeError(err error) errorOutput {
	row := errorOutput{Error: err.Error()}
	if hr, ok := errors.AsType[*opcda.HRESULTError](err); ok {
		row.Operation = hr.Operation
		row.HRESULT = fmt.Sprintf("0x%08x", hr.Code)
	}
	return row
}

type batchReadError []error

func (f batchReadError) Error() string {
	return fmt.Sprintf("read results without a value: %d", len(f))
}
func (f batchReadError) Unwrap() []error { return []error(f) }
