// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

// Package controller is the bridge provider's central side: the hooks core's
// networkprovider library calls, the NetworkRuntime it drives, and the
// plugin's registration.
package controller

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	runtimev1alpha1 "github.com/ectobase/ectobase/api/runtime/v1alpha1"
	"github.com/ectobase/ectobase/pkg/computelet"
	"github.com/ectobase/ectobase/pkg/networkprovider"

	bridgev1alpha1 "github.com/ectobase/ectobase-provider-bridge/api/v1alpha1"
	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

// Hooks are the provider's networkprovider.Hooks. They allocate nothing: a
// grant's context is its BridgeNetwork.
type Hooks struct {
	// Reader reads the BridgeNetworks, past any cache.
	Reader  client.Reader
	Allowed bridge.Allowed
}

var _ networkprovider.Hooks = &Hooks{}

// Constrain: a cell labelled with the bridge, and no live migration: the
// bridge is the host's own, and nothing cuts the source off.
func (h *Hooks) Constrain(ctx context.Context, g *runtimev1alpha1.NetworkAttachment) ([]metav1.LabelSelector, bool, error) {
	n, err := h.network(ctx, g)
	if err != nil {
		return nil, false, err
	}
	return []metav1.LabelSelector{{MatchExpressions: []metav1.LabelSelectorRequirement{
		{Key: bridge.CellLabelPrefix + n.Spec.Bridge, Operator: metav1.LabelSelectorOpExists},
	}}}, false, nil
}

// Prepare writes the grant's BridgeNetwork, with its UID, into the context.
// The spec is immutable, so a repeated Prepare answers the same bytes while
// the BridgeNetwork stands.
func (h *Hooks) Prepare(ctx context.Context, g *runtimev1alpha1.NetworkAttachment) ([]byte, error) {
	n, err := h.network(ctx, g)
	if err != nil {
		return nil, err
	}
	return bridge.Context{Bridge: n.Spec.Bridge, MTU: uint32(n.Spec.MTU), Network: string(n.UID)}.Encode()
}

// Release has nothing to free.
func (h *Hooks) Release(context.Context, *runtimev1alpha1.NetworkAttachment) error { return nil }

// network reads the BridgeNetwork that g's interface names, in g's own
// namespace. A reference to anything else, or a bridge that is not allowed,
// holds the grant (Ready=False/Invalid, with the reason); a missing
// BridgeNetwork is retried, as it may be created after the Machine.
func (h *Hooks) network(ctx context.Context, g *runtimev1alpha1.NetworkAttachment) (*bridgev1alpha1.BridgeNetwork, error) {
	ref := g.Spec.BackendRef
	if ref == nil || ref.APIGroup != bridgev1alpha1.Group || ref.Kind != bridgev1alpha1.KindBridgeNetwork || ref.Name == "" {
		return nil, fmt.Errorf("%w: the interface's attachment must reference a %s.%s", computelet.ErrInvalid, bridgev1alpha1.KindBridgeNetwork, bridgev1alpha1.Group)
	}
	n := &bridgev1alpha1.BridgeNetwork{}
	if err := h.Reader.Get(ctx, client.ObjectKey{Namespace: g.Namespace, Name: ref.Name}, n); err != nil {
		return nil, fmt.Errorf("reading the BridgeNetwork %s: %w", ref.Name, err)
	}
	if err := h.Allowed.Check(n.Spec.Bridge); err != nil {
		return nil, fmt.Errorf("%w: BridgeNetwork %s: %w", computelet.ErrInvalid, n.Name, err)
	}
	return n, nil
}
