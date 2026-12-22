// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"net"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ectobase/ectobase/eri/capability"
	"github.com/ectobase/ectobase/eri/conformance"
	"github.com/ectobase/ectobase/eri/eristatus"
	corev1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/core/v1alpha1"
	identityv1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/identity/v1alpha1"
	networkruntimev1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/networkruntime/v1alpha1"
	"github.com/ectobase/ectobase/eri/socket"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

// serve serves a new Runtime on a socket and returns a dialer of it.
func serve(t *testing.T) func(t *testing.T) *grpc.ClientConn {
	t.Helper()
	// Relative to the test's directory: a unix socket's path is short.
	t.Chdir(t.TempDir())
	lis, err := net.Listen("unix", "rt.sock")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	NewRuntime().Register(s)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	path, err := filepath.Abs("rt.sock")
	if err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T) *grpc.ClientConn {
		t.Helper()
		conn, err := socket.Dial("unix://" + path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
}

func TestNetworkRuntimeConformance(t *testing.T) {
	dial := serve(t)
	conformance.NetworkRuntime(t, conformance.NetworkRuntimeFixture{
		Dial: func(t *testing.T) grpc.ClientConnInterface { return dial(t) },
		NewContext: func(t *testing.T, _ *corev1alpha1.NetworkSubject) []byte {
			b, err := bridge.Context{Bridge: "br0", Network: "uid-1"}.Encode()
			if err != nil {
				t.Fatal(err)
			}
			return b
		},
	})
}

// TestNoExclusionIsClaimed: neither the capabilities nor an assessment
// claims exclusion, and a Fence that asks for a host to be cut off fails
// rather than answer that it was. A Fence of a subject alone is recorded.
func TestNoExclusionIsClaimed(t *testing.T) {
	conn := serve(t)(t)
	info, err := identityv1alpha1.NewIdentityClient(conn).GetInfo(t.Context(), &identityv1alpha1.GetInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{capability.AddressFencing, capability.ExclusionGuarantee} {
		if v, ok := info.GetCapabilities()[c]; ok {
			t.Errorf("the runtime advertises %s=%s", c, v)
		}
	}
	rt := networkruntimev1alpha1.NewNetworkRuntimeClient(conn)
	host := &corev1alpha1.HostIncarnation{Name: "host-a", Uid: "u-1"}
	resp, err := rt.AssessHosts(t.Context(), &networkruntimev1alpha1.AssessHostsRequest{Hosts: []*corev1alpha1.HostTarget{{Host: host}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetHosts()) != 1 || resp.GetHosts()[0].GetHost().GetUid() != "u-1" || !resp.GetHosts()[0].GetReady() || resp.GetHosts()[0].GetExclusionGuarantee() {
		t.Errorf("assessed %v: want the host ready, without an exclusion guarantee", resp.GetHosts())
	}

	subject := &corev1alpha1.NetworkSubject{MachineId: "m-1", Interface: "eth0"}
	commit := func(id string) error {
		_, err := rt.Commit(t.Context(), &networkruntimev1alpha1.CommitRequest{AttachmentId: id, Subject: subject, Epoch: 1, Mode: corev1alpha1.GrantMode_GRANT_MODE_ACTIVE})
		return err
	}
	_, err = rt.Fence(t.Context(), &networkruntimev1alpha1.FenceRequest{Subject: subject, UpToEpoch: 1, HostAddresses: []string{"192.0.2.1"}})
	if eristatus.Reason(err) != eristatus.ReasonUnsupported {
		t.Fatalf("a Fence of a host's address: %v, want UNSUPPORTED", err)
	}
	if err := commit("a-1"); err != nil {
		t.Fatalf("the refused Fence was recorded: %v", err)
	}
	if _, err := rt.Fence(t.Context(), &networkruntimev1alpha1.FenceRequest{Subject: subject, UpToEpoch: 1}); err != nil {
		t.Fatal(err)
	}
	if err := commit("a-2"); eristatus.Reason(err) != eristatus.ReasonFenced {
		t.Fatalf("a Commit at the fenced epoch: %v, want FENCED", err)
	}
	if _, err := rt.Fence(t.Context(), &networkruntimev1alpha1.FenceRequest{UpToEpoch: 1}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("a Fence of no subject: %v", err)
	}
}
