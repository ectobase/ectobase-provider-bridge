// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// BridgeNetworkSpec names a Linux bridge that the operator prepared on the
// hosts. It is immutable: another bridge is another BridgeNetwork.
//
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
type BridgeNetworkSpec struct {
	// Bridge is the name of the bridge on the host. It must be one of the
	// provider's allowedBridges; the provider never creates it.
	// +kubebuilder:validation:MaxLength=15
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9]([a-zA-Z0-9_.-]*[a-zA-Z0-9])?$`
	Bridge string `json:"bridge"`
	// MTU is the MTU the guest's device gets, at most the bridge's on the
	// host. Unset, it is the bridge's.
	// +optional
	// +kubebuilder:validation:Minimum=576
	// +kubebuilder:validation:Maximum=65535
	MTU int32 `json:"mtu,omitempty"`
}

// BridgeNetwork is an existing Linux bridge that Machines of its namespace
// attach interfaces to.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="Bridge",type=string,JSONPath=`.spec.bridge`
// +kubebuilder:printcolumn:name="MTU",type=integer,JSONPath=`.spec.mtu`
type BridgeNetwork struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec BridgeNetworkSpec `json:"spec"`
}

// BridgeNetworkList is a list of BridgeNetworks.
//
// +kubebuilder:object:root=true
type BridgeNetworkList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []BridgeNetwork `json:"items"`
}
