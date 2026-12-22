// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package bridge

import (
	"context"
	"crypto/rand"
	"log/slog"
	"maps"

	"google.golang.org/grpc"

	identityv1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/identity/v1alpha1"
)

// Name is the plugin's name: what every endpoint reports as its provider,
// hosts advertise, and network classes select.
const Name = "bridge.ectobase.dev"

// Version is the build's version, set at link time.
var Version = "dev"

// Identity is the ERI Identity service of one endpoint.
type Identity struct {
	identityv1alpha1.UnimplementedIdentityServer
	service      string
	capabilities map[string]string
	ready        func() error
	instance     string
}

// NewIdentity returns the Identity of this process's endpoint of service;
// ready decides Probe.
func NewIdentity(service string, capabilities map[string]string, ready func() error) *Identity {
	return &Identity{service: service, capabilities: capabilities, ready: ready, instance: rand.Text()}
}

// Register installs i on s.
func (i *Identity) Register(s *grpc.Server) { identityv1alpha1.RegisterIdentityServer(s, i) }

func (i *Identity) GetInfo(context.Context, *identityv1alpha1.GetInfoRequest) (*identityv1alpha1.GetInfoResponse, error) {
	return &identityv1alpha1.GetInfoResponse{
		Provider: Name, Version: Version, ContractVersion: "v1alpha1", InstanceId: i.instance,
		Services: []string{i.service}, Capabilities: maps.Clone(i.capabilities),
	}, nil
}

func (i *Identity) Probe(context.Context, *identityv1alpha1.ProbeRequest) (*identityv1alpha1.ProbeResponse, error) {
	err := i.ready()
	if err != nil {
		slog.Warn("not ready", "error", err)
	}
	return &identityv1alpha1.ProbeResponse{Ready: err == nil, InstanceId: i.instance}, nil
}
