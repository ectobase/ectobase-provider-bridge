// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package bridge

import (
	"slices"
	"strings"
	"testing"

	"github.com/ectobase/ectobase/eri/capability"
)

func TestParseAllowed(t *testing.T) {
	got, err := ParseAllowed([]string{"vmbr1", "br-lan.10", "vmbr1"})
	if err != nil || !slices.Equal(got, Allowed{"br-lan.10", "vmbr1"}) {
		t.Fatalf("got %v, %v: want the names sorted, each once", got, err)
	}
	if err := got.Check("vmbr1"); err != nil {
		t.Error(err)
	}
	if err := got.Check("vmbr"); err == nil {
		t.Error("vmbr is allowed; only vmbr1 is")
	}
	if err := Allowed(nil).Check("vmbr1"); err == nil {
		t.Error("the empty list allows a bridge")
	}
	for name, bad := range map[string][]string{
		"none":          nil,
		"empty name":    {""},
		"too long":      {"abcdefghijklmnop"},
		"a path":        {"../br0"},
		"no label name": {"br0-"},
		"a comma":       {"br0,br1"},
		"longer than an attribute value": {"bridge-number-1", "bridge-number-2", "bridge-number-3",
			"bridge-number-4", "bridge-number-5"},
	} {
		if got, err := ParseAllowed(bad); err == nil {
			t.Errorf("%s: %v is accepted as %v", name, bad, got)
		}
	}
	if capability.ValidKey(AttributeBridges) != nil {
		t.Errorf("%s is no attribute key", AttributeBridges)
	}
}

// TestContext: the same context encodes to the same bytes and comes back;
// anything else is refused.
func TestContext(t *testing.T) {
	c := Context{Bridge: "br0", MTU: 1400, Network: "uid-1"}
	b, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := c.Encode(); string(again) != string(b) {
		t.Errorf("%s, then %s", b, again)
	}
	if got, err := DecodeContext(b); err != nil || got != c {
		t.Errorf("decoded %+v, %v", got, err)
	}
	for _, bad := range []string{"", "{}", `{"bridge":"br0"}`, `{"network":"u"}`, `{"bridge":"br0","network":"u","vni":7}`, "evpn"} {
		if got, err := DecodeContext([]byte(bad)); err == nil {
			t.Errorf("%q decodes to %+v", bad, got)
		}
	}
}

// TestMAC: stable for a subject, different between subjects, unicast and
// locally administered.
func TestMAC(t *testing.T) {
	a, b := MAC("m-1/eth0"), MAC("m-1/eth1")
	if a.String() != MAC("m-1/eth0").String() || a.String() == b.String() || len(a) != 6 || !strings.HasPrefix(a.String(), "02:") {
		t.Errorf("eth0 %s, eth1 %s", a, b)
	}
}
