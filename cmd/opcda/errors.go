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
	var networkErr net.Error
	if !errors.Is(err, context.DeadlineExceeded) &&
		(!errors.As(err, &networkErr) || !networkErr.Timeout()) {
		return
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
			return message + "\nThe server acknowledged the write, but cleanup failed. Do not repeat the write solely because this command failed."
		case errors.Is(err, opcda.ErrWriteOutcomeUnknown):
			return message + "\nWrite outcome unknown: the request may have executed. Verify the value before retrying."
		case errors.Is(err, opcda.ErrWriteNotAttempted):
			message += "\nWrite not attempted: no write request was sent."
		}
	}
	var hr *opcda.HRESULTError
	if !errors.As(err, &hr) {
		return message
	}
	// A single-item write registers the item before issuing any Write RPC.
	// Do not infer this from the numeric code alone: Write itself may fail too.
	if command == "write" && hr.Operation == "AddItems" &&
		!errors.Is(err, opcda.ErrWriteNotAttempted) {
		message += "\nWrite not attempted: item registration failed."
	}
	return message
}
