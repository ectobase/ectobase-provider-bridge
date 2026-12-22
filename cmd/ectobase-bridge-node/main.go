// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

// Command ectobase-bridge-node is the bridge provider's host agent: the
// NetworkPlugin the computelet attaches interfaces through. It needs
// CAP_NET_ADMIN and /dev/net/tun. Its taps are the kernel's and outlive it;
// it adopts them again when it starts.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"google.golang.org/grpc"

	"github.com/ectobase/ectobase/eri/socket"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
	"github.com/ectobase/ectobase-provider-bridge/internal/node"
)

func main() {
	endpoint := flag.String("endpoint", "unix:///run/ectobase/plugins/bridge.sock", "Unix socket the NetworkPlugin listens on, in the computelet's --plugin-dir.")
	stateDir := flag.String("state-dir", "/var/lib/ectobase-bridge", "Directory of the agent's state (node.json).")
	allowed := flag.String("allowed-bridges", "", "The bridges that Machines may be attached to, separated by commas. Every one must exist on the host. Required.")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *endpoint, *stateDir, *allowed); err != nil {
		slog.Error("running the bridge agent", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, endpoint, stateDir, allowed string) error {
	bridges, err := bridge.ParseAllowed(strings.FieldsFunc(allowed, func(r rune) bool { return r == ',' }))
	if err != nil {
		return fmt.Errorf("--allowed-bridges: %w", err)
	}
	n, err := node.New(node.Config{Allowed: bridges, StateDir: stateDir, Links: node.Kernel{}})
	if err != nil {
		return err
	}
	lis, err := socket.Listen(endpoint)
	if err != nil {
		return err
	}
	s := grpc.NewServer()
	n.Register(s)
	go func() {
		<-ctx.Done()
		s.GracefulStop()
	}()
	slog.Info("serving the NetworkPlugin", "endpoint", endpoint, "bridges", bridges.String())
	return s.Serve(lis)
}
