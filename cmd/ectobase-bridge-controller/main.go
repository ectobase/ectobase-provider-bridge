// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

// Command ectobase-bridge-controller is the bridge provider's central side:
// core's networkprovider library with the provider's hooks, and the
// NetworkRuntime it drives, in one process.
//
// ectobase-bridge-controller --register=SERVICEACCOUNT instead registers
// that ServiceAccount as the plugin's identity, and exits. An operator (the
// chart's install hook) runs it: central lets no provider register itself.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	networkingv1alpha1 "github.com/ectobase/ectobase/api/networking/v1alpha1"
	runtimev1alpha1 "github.com/ectobase/ectobase/api/runtime/v1alpha1"
	"github.com/ectobase/ectobase/eri/socket"
	"github.com/ectobase/ectobase/pkg/networkprovider"

	bridgev1alpha1 "github.com/ectobase/ectobase-provider-bridge/api/v1alpha1"
	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
	"github.com/ectobase/ectobase-provider-bridge/internal/controller"
)

type options struct {
	allowed, leaderElectionNamespace, providerLeaseNamespace string
}

func main() {
	var o options
	register := flag.String("register", "", "Register this ServiceAccount of the namespace "+runtimev1alpha1.ProviderNamespace+" as the provider's identity, and exit.")
	flag.StringVar(&o.allowed, "allowed-bridges", "", "The bridges a BridgeNetwork may name, separated by commas: the node agents'. Required.")
	flag.StringVar(&o.leaderElectionNamespace, "leader-election-namespace", runtimev1alpha1.ProviderNamespace, "Namespace of the leader-election Lease.")
	flag.StringVar(&o.providerLeaseNamespace, "provider-lease-namespace", runtimev1alpha1.DefaultProviderLeaseNamespace, "Namespace of the provider Lease: the core controller manager's --provider-lease-namespace.")
	flag.Parse()
	ctrl.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := ctrl.GetConfig()
	if err == nil && *register != "" {
		err = runRegister(ctx, cfg, *register)
	} else if err == nil {
		err = run(ctx, cfg, o)
	}
	if err != nil {
		slog.Error("running the bridge controller", "error", err)
		os.Exit(1)
	}
}

func scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(networkingv1alpha1.AddToScheme(s))
	utilruntime.Must(bridgev1alpha1.AddToScheme(s))
	return s
}

func runRegister(ctx context.Context, cfg *rest.Config, serviceAccount string) error {
	c, err := client.New(cfg, client.Options{Scheme: scheme()})
	if err != nil {
		return err
	}
	if err := controller.RegisterPlugin(ctx, c, serviceAccount); err != nil {
		return err
	}
	slog.Info("registered the provider", "plugin", bridge.Name, "serviceAccount", serviceAccount)
	return nil
}

// run serves the NetworkRuntime on a socket of its own and runs the
// networkprovider against it, until ctx ends or either stops.
func run(ctx context.Context, cfg *rest.Config, o options) error {
	allowed, err := bridge.ParseAllowed(strings.FieldsFunc(o.allowed, func(r rune) bool { return r == ',' }))
	if err != nil {
		return fmt.Errorf("--allowed-bridges: %w", err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme()})
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "bridge-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	endpoint := "unix://" + filepath.Join(dir, "runtime.sock")
	lis, err := socket.Listen(endpoint)
	if err != nil {
		return err
	}
	conn, err := socket.Dial(endpoint)
	if err != nil {
		return errors.Join(err, lis.Close())
	}
	defer func() { _ = conn.Close() }()
	s := grpc.NewServer()
	controller.NewRuntime().Register(s)
	defer s.Stop()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() { cancel(s.Serve(lis)) }()
	err = networkprovider.Run(ctx, networkprovider.Options{
		Plugin: bridge.Name, Hooks: &controller.Hooks{Reader: c, Allowed: allowed}, Config: cfg, NetworkRuntime: conn,
		LeaderElectionNamespace: o.leaderElectionNamespace, ProviderLeaseNamespace: o.providerLeaseNamespace,
	})
	if cause := context.Cause(ctx); err == nil && cause != nil && !errors.Is(cause, context.Canceled) {
		err = fmt.Errorf("serving the NetworkRuntime: %w", cause)
	}
	return err
}
