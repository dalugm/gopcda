// opcda provides discovery, status, browse, read and write commands for the opcda library.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(
		ctx,
		os.Args[1:],
		os.Getenv,
		os.Stdout,
		os.Stderr,
		connect,
		opcda.ResolveProgID,
	); err != nil {
		command := ""
		if len(os.Args) > 1 {
			command = os.Args[1]
		}
		fmt.Fprintln(os.Stderr, formatCommandError(command, err))
		os.Exit(1)
	}
}

func connect(ctx context.Context, cfg opcda.ServerConfig) (server, error) {
	srv, err := opcda.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &cliServer{Server: srv}, nil
}

type cliServer struct{ *opcda.Server }

func (s *cliServer) AddGroup(
	ctx context.Context,
	name string,
	rate time.Duration,
	deadband float32,
) (commandGroup, error) {
	group, err := s.Server.AddGroup(ctx, name, rate, deadband)
	if err != nil {
		return nil, err
	}
	return group, nil
}
