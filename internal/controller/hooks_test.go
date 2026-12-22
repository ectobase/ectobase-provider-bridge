// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	runtimev1alpha1 "github.com/ectobase/ectobase/api/runtime/v1alpha1"
	"github.com/ectobase/ectobase/pkg/computelet"

	bridgev1alpha1 "github.com/ectobase/ectobase-provider-bridge/api/v1alpha1"
	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

func hooks(t *testing.T) *Hooks {
	t.Helper()
	s := runtime.NewScheme()
	if err := bridgev1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	network := func(ns, name, uid, br string, mtu int32) *bridgev1alpha1.BridgeNetwork {
		return &bridgev1alpha1.BridgeNetwork{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(uid)},
			Spec: bridgev1alpha1.BridgeNetworkSpec{Bridge: br, MTU: mtu}}
	}
	return &Hooks{Allowed: bridge.Allowed{"br0", "br1"}, Reader: fake.NewClientBuilder().WithScheme(s).WithObjects(
		network("tenant-a", "lan", "uid-1", "br0", 1400), network("tenant-a", "mgmt", "uid-2", "docker0", 0), network("tenant-b", "theirs", "uid-3", "br1", 0)).Build()}
}

func grant(ref *runtimev1alpha1.TypedObjectReference) *runtimev1alpha1.NetworkAttachment {
	return &runtimev1alpha1.NetworkAttachment{ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: "web.e1.eth0"},
		Spec: runtimev1alpha1.NetworkAttachmentSpec{Interface: "eth0", Epoch: 1, BackendRef: ref}}
}

func ref(name string) *runtimev1alpha1.TypedObjectReference {
	return &runtimev1alpha1.TypedObjectReference{APIGroup: bridgev1alpha1.Group, Kind: bridgev1alpha1.KindBridgeNetwork, Name: name}
}

func TestConstrainAndPrepare(t *testing.T) {
	h, g := hooks(t), grant(ref("lan"))
	selectors, live, err := h.Constrain(t.Context(), g)
	want := []metav1.LabelSelector{{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "bridge.ectobase.dev/br0", Operator: metav1.LabelSelectorOpExists}}}}
	if err != nil || live || !reflect.DeepEqual(selectors, want) {
		t.Errorf("Constrain: %+v, live migration %v, %v", selectors, live, err)
	}
	first, err := h.Prepare(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := bridge.DecodeContext(first); err != nil || c != (bridge.Context{Bridge: "br0", MTU: 1400, Network: "uid-1"}) {
		t.Errorf("context %+v, %v", c, err)
	}
	if again, err := h.Prepare(t.Context(), g); err != nil || string(again) != string(first) {
		t.Errorf("Prepare again: %s, %v; first %s", again, err, first)
	}
	if err := h.Release(t.Context(), g); err != nil {
		t.Error(err)
	}
}

// TestRefusals: what no retry can mend is ErrInvalid, which core reports on
// the grant; a BridgeNetwork that is not there (another namespace's is not)
// is retried.
func TestRefusals(t *testing.T) {
	h := hooks(t)
	for name, tc := range map[string]struct {
		ref     *runtimev1alpha1.TypedObjectReference
		invalid bool
		says    string
	}{
		"no reference":         {nil, true, "BridgeNetwork"},
		"another provider's":   {&runtimev1alpha1.TypedObjectReference{APIGroup: "evpn.ectobase.dev", Kind: "Network", Name: "lan"}, true, "BridgeNetwork"},
		"a bridge not allowed": {ref("mgmt"), true, "docker0"},
		"missing":              {ref("nope"), false, "nope"},
		"in another namespace": {ref("theirs"), false, "theirs"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, cerr := h.Constrain(t.Context(), grant(tc.ref))
			_, perr := h.Prepare(t.Context(), grant(tc.ref))
			for call, err := range map[string]error{"Constrain": cerr, "Prepare": perr} {
				if err == nil || errors.Is(err, computelet.ErrInvalid) != tc.invalid || !strings.Contains(err.Error(), tc.says) {
					t.Errorf("%s: %v, want invalid=%v and %q", call, err, tc.invalid, tc.says)
				}
			}
		})
	}
}
