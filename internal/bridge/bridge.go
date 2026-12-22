// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

// Package bridge holds what the central controller and the node agent agree
// on: the provider's identity, the bridges it may use, and the context a
// grant carries from one to the other.
package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ectobase/ectobase/eri/capability"
	corev1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/core/v1alpha1"
	"github.com/ectobase/ectobase/eri/subject"
)

const (
	// CellLabelPrefix and a bridge's name make the label of the
	// ComputeCells whose hosts have that bridge; its value does not matter.
	CellLabelPrefix = Name + "/"
	// AttributeBridges is the node plugin's attribute: the allowed bridges,
	// sorted and separated by commas.
	AttributeBridges = Name + "/bridges"
)

// bridgeName is what BridgeNetwork.spec.bridge accepts too: an interface
// name that is also a label's name.
var bridgeName = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9_.-]{0,13}[a-zA-Z0-9])?$`)

// Allowed are the bridges the provider may attach to (allowedBridges).
type Allowed []string

// ParseAllowed checks the configured bridge names: at least one, each valid,
// and together short enough for one attribute value.
func ParseAllowed(names []string) (Allowed, error) {
	if len(names) == 0 {
		return nil, errors.New("no bridge is allowed: name at least one")
	}
	a := slices.Clone(names)
	slices.Sort(a)
	a = slices.Compact(a)
	for _, n := range a {
		if !bridgeName.MatchString(n) {
			return nil, fmt.Errorf("%q is not a bridge name: at most 15 letters, digits, '-', '_' and '.', starting and ending with a letter or digit", n)
		}
	}
	if s := Allowed(a).String(); len(s) > capability.MaxValueLength {
		return nil, fmt.Errorf("the allowed bridges %q take %d characters, more than the %d of the attribute that lists them", s, len(s), capability.MaxValueLength)
	}
	return a, nil
}

func (a Allowed) String() string { return strings.Join(a, ",") }

// Check refuses a bridge that is not allowed.
func (a Allowed) Check(name string) error {
	if !slices.Contains(a, name) {
		return fmt.Errorf("bridge %q is not one of the allowed bridges (%s)", name, a)
	}
	return nil
}

// Context is a grant's opaque context: the BridgeNetwork as Prepare read it.
type Context struct {
	Bridge string `json:"bridge"`
	// MTU of the guest's device; 0 is the bridge's.
	MTU uint32 `json:"mtu,omitempty"`
	// Network is the UID of the BridgeNetwork: one created again under the
	// name is another network.
	Network string `json:"network"`
}

// Encode is c's bytes, the same for the same c.
func (c Context) Encode() ([]byte, error) { return json.Marshal(c) }

// DecodeContext reads a context that Encode wrote.
func DecodeContext(b []byte) (Context, error) {
	var c Context
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return Context{}, fmt.Errorf("the context is not a bridge grant's: %w", err)
	}
	if c.Bridge == "" || c.Network == "" {
		return Context{}, errors.New("the context names no bridge or no network")
	}
	return c, nil
}

// MAC is the guest's MAC address on a subject's interface: locally
// administered, and the same at every epoch and on every host, so a
// recovered guest keeps its device and its DHCP lease.
func MAC(subjectKey string) net.HardwareAddr {
	h := sha256.Sum256([]byte(subjectKey))
	return append(net.HardwareAddr{0x02}, h[:5]...)
}

// SubjectKey names a network subject in a tracker.
func SubjectKey(s *corev1alpha1.NetworkSubject) (string, error) {
	if s.GetMachineId() == "" || s.GetInterface() == "" {
		return "", status.Error(codes.InvalidArgument, "the subject needs a machine_id and an interface")
	}
	return s.GetMachineId() + "/" + s.GetInterface(), nil
}

// Mode is an ERI grant mode as a tracker takes it.
func Mode(m corev1alpha1.GrantMode) (subject.Mode, error) {
	switch m {
	case corev1alpha1.GrantMode_GRANT_MODE_ACTIVE:
		return subject.Active, nil
	case corev1alpha1.GrantMode_GRANT_MODE_MIGRATION_TARGET:
		return subject.MigrationTarget, nil
	}
	return 0, status.Errorf(codes.InvalidArgument, "unknown grant mode %v", m)
}
