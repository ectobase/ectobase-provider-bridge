// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

// Package v1alpha1 is the bridge provider's own API, bridge.ectobase.dev:
// one kind, BridgeNetwork. Core never reads it.
//
// +kubebuilder:object:generate=true
// +groupName=bridge.ectobase.dev
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// Group is the API group.
	Group = "bridge.ectobase.dev"
	// KindBridgeNetwork is the kind a Machine interface's attachment.ref names.
	KindBridgeNetwork = "BridgeNetwork"
)

// GroupVersion is the API's group and version.
var GroupVersion = schema.GroupVersion{Group: Group, Version: "v1alpha1"}

// AddToScheme adds the API's types to s.
func AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &BridgeNetwork{}, &BridgeNetworkList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
