// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ectobase/ectobase/eri/eristatus"
	corev1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/core/v1alpha1"
	networkruntimev1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/networkruntime/v1alpha1"
	"github.com/ectobase/ectobase/eri/subject"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

// Runtime is the provider's NetworkRuntime. A bridge has no backend to
// program, so it only records who holds which subject, by ERI's epoch rules.
//
// It gives no exclusion. A Fence makes it refuse the fenced epochs from then
// on, and stops no frame of a host that still runs one. It therefore
// declares neither eri.ectobase.dev/address-fencing nor an exclusion
// guarantee, and refuses a Fence that asks for either (see Fence).
//
// The record is in memory, as nothing depends on it: central's grants and
// Fences are the durable one. After a restart the networkprovider commits
// every live grant again, and never one that a Fence covers. A real backend
// must persist it (package subject).
type Runtime struct {
	networkruntimev1alpha1.UnimplementedNetworkRuntimeServer
	tracker *subject.Tracker
}

// NewRuntime returns a Runtime that holds nothing.
func NewRuntime() *Runtime { return &Runtime{tracker: subject.NewTracker(subject.BackendTier)} }

// Register installs r and its Identity on s.
func (r *Runtime) Register(s *grpc.Server) {
	bridge.NewIdentity(networkruntimev1alpha1.NetworkRuntime_ServiceDesc.ServiceName, nil, func() error { return nil }).Register(s)
	networkruntimev1alpha1.RegisterNetworkRuntimeServer(s, r)
}

// Commit records the holder. The binding is the node agent's, empty, and
// not looked at.
func (r *Runtime) Commit(_ context.Context, req *networkruntimev1alpha1.CommitRequest) (*networkruntimev1alpha1.CommitResponse, error) {
	if req.GetAttachmentId() == "" {
		return nil, status.Error(codes.InvalidArgument, "Commit needs an attachment_id")
	}
	key, err := bridge.SubjectKey(req.GetSubject())
	if err != nil {
		return nil, err
	}
	mode, err := bridge.Mode(req.GetMode())
	if err != nil {
		return nil, err
	}
	if err := r.tracker.Acquire(key, req.GetAttachmentId(), req.GetEpoch(), mode); err != nil {
		return nil, err
	}
	return &networkruntimev1alpha1.CommitResponse{}, nil
}

// Withdraw records the release. It never fails.
func (r *Runtime) Withdraw(_ context.Context, req *networkruntimev1alpha1.WithdrawRequest) (*networkruntimev1alpha1.WithdrawResponse, error) {
	if key, err := bridge.SubjectKey(req.GetSubject()); err == nil {
		r.tracker.Release(key, req.GetAttachmentId())
	}
	return &networkruntimev1alpha1.WithdrawResponse{}, nil
}

// Promote follows the epoch rules, as the contract asks of every provider.
// Core never calls it: Constrain allows no live migration.
func (r *Runtime) Promote(_ context.Context, req *networkruntimev1alpha1.PromoteRequest) (*networkruntimev1alpha1.PromoteResponse, error) {
	key, err := bridge.SubjectKey(req.GetSubject())
	if err != nil {
		return nil, err
	}
	if err := r.tracker.Promote(key, req.GetEpoch()); err != nil {
		return nil, err
	}
	return &networkruntimev1alpha1.PromoteResponse{}, nil
}

// Fence records the subject's watermark. A Fence with host addresses asks
// for a lost host to be cut off, which this provider cannot do: it fails,
// so that nobody takes the answer for that exclusion.
func (r *Runtime) Fence(_ context.Context, req *networkruntimev1alpha1.FenceRequest) (*networkruntimev1alpha1.FenceResponse, error) {
	key, err := bridge.SubjectKey(req.GetSubject())
	if err != nil {
		return nil, err
	}
	if len(req.GetHostAddresses()) > 0 {
		return nil, eristatus.Unsupported("the bridge provider cannot cut off a host: exclude it by other means")
	}
	if err := r.tracker.Fence(key, req.GetUpToEpoch()); err != nil {
		return nil, err
	}
	return &networkruntimev1alpha1.FenceResponse{}, nil
}

// Unfence has nothing to lift: the subject's watermark never lowers, and the
// provider cuts off nothing else.
func (r *Runtime) Unfence(_ context.Context, req *networkruntimev1alpha1.UnfenceRequest) (*networkruntimev1alpha1.UnfenceResponse, error) {
	if _, err := bridge.SubjectKey(req.GetSubject()); err != nil {
		return nil, err
	}
	return &networkruntimev1alpha1.UnfenceResponse{}, nil
}

// AssessHosts: ready for every host, as there is no backend to lose, and no
// exclusion guarantee for any. Whether a host has its bridges is its node
// agent's answer (Probe), which the cell places by.
func (r *Runtime) AssessHosts(_ context.Context, req *networkruntimev1alpha1.AssessHostsRequest) (*networkruntimev1alpha1.AssessHostsResponse, error) {
	resp := &networkruntimev1alpha1.AssessHostsResponse{}
	for _, h := range req.GetHosts() {
		resp.Hosts = append(resp.Hosts, &corev1alpha1.HostReadiness{Host: h.GetHost(), Ready: true, ExclusionGuarantee: false,
			Message: "no exclusion: a Fence does not cut off a host that still runs"})
	}
	return resp, nil
}
