// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

//go:build vmtest

package node

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
	"google.golang.org/grpc"

	"github.com/ectobase/ectobase/eri/eristatus"
	networkpluginv1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/networkplugin/v1alpha1"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

// The tests of this file create and delete interfaces of the machine they
// run on. make test-vm runs them in a disposable VM; without its marker
// (nix/vmtest) nothing runs.
func TestMain(m *testing.M) {
	if _, err := os.Stat("/etc/ectobase-bridge-disposable-vm"); err != nil {
		fmt.Fprintln(os.Stderr, "this is not the disposable VM of make test-vm")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func ip(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
		t.Fatalf("ip %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// settle waits until udev is done with new interfaces: it may give one
// another MAC address (MACAddressPolicy=persistent).
func settle(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("udevadm", "settle").CombinedOutput(); err != nil {
		t.Fatalf("udevadm settle: %v: %s", err, out)
	}
}

// add makes an interface, as an operator does, until the test ends.
func add(t *testing.T, name string, args ...string) {
	t.Helper()
	ip(t, append([]string{"link", "add", name}, args...)...)
	t.Cleanup(func() { _ = exec.Command("ip", "link", "del", name).Run() })
	settle(t)
}

func addBridge(t *testing.T, name string, mtu int) {
	t.Helper()
	add(t, name, "type", "bridge", "vlan_filtering", "1")
	ip(t, "link", "set", name, "mtu", fmt.Sprint(mtu), "up")
}

func link(t *testing.T, name string) netlink.Link {
	t.Helper()
	l, err := netlink.LinkByName(name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return l
}

// config is an interface's settings, without what traffic and time change.
func config(t *testing.T, name string) string {
	t.Helper()
	l := link(t, name)
	a := l.Attrs()
	s := fmt.Sprintf("%s %s index=%d mtu=%d mac=%s master=%d alias=%q up=%v", l.Type(), a.Name, a.Index, a.MTU, a.HardwareAddr, a.MasterIndex, a.Alias, a.Flags&net.FlagUp != 0)
	if br, ok := l.(*netlink.Bridge); ok {
		s += fmt.Sprintf(" vlan=%v ageing=%d snooping=%v", *br.VlanFiltering, *br.AgeingTime, *br.MulticastSnooping)
	}
	return s
}

func configs(t *testing.T, names ...string) string {
	t.Helper()
	var s []string
	for _, n := range names {
		s = append(s, config(t, n))
	}
	return strings.Join(s, "\n")
}

func linkNames(t *testing.T) []string {
	t.Helper()
	all, err := netlink.LinkList()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range all {
		names = append(names, l.Attrs().Name)
	}
	slices.Sort(names)
	return names
}

// unchanged fails the test unless now is what before was.
func unchanged[T any](t *testing.T, what string, now, before T) {
	t.Helper()
	if fmt.Sprint(now) != fmt.Sprint(before) {
		t.Errorf("%s: now\n%v\nbefore\n%v", what, now, before)
	}
}

// openTap opens the tap name with the flags a VMM uses for one queue.
func openTap(t *testing.T, name string) *os.File {
	t.Helper()
	tap := &netlink.Tuntap{LinkAttrs: netlink.LinkAttrs{Name: name}, Mode: netlink.TUNTAP_MODE_TAP, NonPersist: true,
		Queues: 1, Flags: netlink.TUNTAP_NO_PI | netlink.TUNTAP_VNET_HDR}
	if err := netlink.LinkAdd(tap); err != nil {
		t.Fatalf("opening the tap %s: %v", name, err)
	}
	return tap.Fds[0]
}

func TestKernelConformance(t *testing.T) {
	addBridge(t, "br0", 1500)
	runConformance(t, Kernel{}, "br0", func() {
		taps, err := Kernel{}.Taps()
		if err != nil {
			t.Fatal(err)
		}
		for _, tap := range taps {
			ip(t, "link", "del", tap)
		}
	})
}

// TestKernelAttach: the tap is up, persistent, marked and a port of the
// bridge, a VMM can open it, and it goes with Detach. The bridge and the
// host's own port keep their settings all along, although the bridge has no
// address of its own (it takes the lowest one of its ports) and its MTU is
// above a new tap's.
func TestKernelAttach(t *testing.T) {
	addBridge(t, "br0", 9000)
	add(t, "uplink0", "address", "f2:00:00:00:00:01", "mtu", "9000", "type", "dummy")
	ip(t, "link", "set", "uplink0", "master", "br0", "up")
	if mac := link(t, "br0").Attrs().HardwareAddr.String(); mac != "f2:00:00:00:00:01" {
		t.Fatalf("the bridge has the address %s, not its port's: the test shows nothing", mac)
	}
	hosts, names := configs(t, "br0", "uplink0"), linkNames(t)
	c := startAgent(t, Kernel{}, "br0").client(t)

	req := attachRequest("a-1", "m-1", 1, grantContext(t, "br0", 1400))
	got, err := c.Attach(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	name := got.GetDevice().GetTap().GetName()
	settle(t)
	tap, ok := link(t, name).(*netlink.Tuntap)
	if !ok {
		t.Fatalf("%s is no tap", config(t, name))
	}
	if tap.Mode != netlink.TUNTAP_MODE_TAP || tap.NonPersist || tap.Flags&netlink.TUNTAP_VNET_HDR == 0 || tap.MasterIndex != link(t, "br0").Attrs().Index ||
		tap.MTU != 9000 || tap.Attrs().Flags&net.FlagUp == 0 || tap.Alias != "bridge.ectobase.dev/attachment=a-1" {
		t.Errorf("the tap is %+v", tap)
	}
	if got.GetMtu() != 1400 || tap.HardwareAddr.String() != hostMAC(bridge.MAC("m-1/eth0")).String() || got.GetMac() != bridge.MAC("m-1/eth0").String() {
		t.Errorf("answered %v; the tap's own address is %s", got, tap.HardwareAddr)
	}
	vmm := openTap(t, name)
	unchanged(t, "the bridge and the host's port, with a VMM", configs(t, "br0", "uplink0"), hosts)
	if err := vmm.Close(); err != nil {
		t.Fatal(err)
	}
	if again, err := c.Attach(t.Context(), req); err != nil || again.GetDevice().GetTap().GetName() != name {
		t.Errorf("Attach again, without the VMM: %v, %v", again, err)
	}
	if _, err := c.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: "a-1", Subject: req.Subject}); err != nil {
		t.Fatal(err)
	}
	unchanged(t, "the interfaces after Detach", linkNames(t), names)
	unchanged(t, "the bridge and the host's port after Detach", configs(t, "br0", "uplink0"), hosts)
}

// TestKernelRefusesBridges: one that is not allowed, one that does not
// exist, and an allowed name that is no bridge. None is touched, and no
// interface is made.
func TestKernelRefusesBridges(t *testing.T) {
	addBridge(t, "br0", 1500)
	addBridge(t, "secret0", 1500)
	add(t, "nobridge0", "type", "dummy")
	hosts, names := configs(t, "br0", "secret0", "nobridge0"), linkNames(t)
	c := startAgent(t, Kernel{}, "br0", "missing0", "nobridge0").client(t)
	for br, reason := range map[string]string{"secret0": eristatus.ReasonUnsupported, "missing0": "", "nobridge0": ""} {
		if _, err := c.Attach(t.Context(), attachRequest("a-"+br, "m-"+br, 1, grantContext(t, br, 0))); err == nil || eristatus.Reason(err) != reason {
			t.Errorf("Attach to %s: %v, want the reason %q", br, err, reason)
		}
	}
	unchanged(t, "the interfaces", linkNames(t), names)
	unchanged(t, "the bridges", configs(t, "br0", "secret0", "nobridge0"), hosts)
}

// TestKernelLeavesForeignDevicesAlone: interfaces that have the name of an
// attachment's tap and are not it (another kind of device with its mark, a
// tap without a mark, a tap with another attachment's) keep their settings
// through Attach, Detach and a restart. So does a tap with our prefix and an
// attachment's mark, but not the name.
func TestKernelLeavesForeignDevicesAlone(t *testing.T) {
	addBridge(t, "br0", 1500)
	name := func(id string) string { return tapOf(id, "", nil).Name }
	mark := func(id string) string { return tapOf(id, "", nil).Mark }
	addTap := func(name string) {
		ip(t, "tuntap", "add", name, "mode", "tap")
		t.Cleanup(func() { _ = exec.Command("ip", "link", "del", name).Run() })
		settle(t)
	}
	add(t, name("a-dummy"), "type", "dummy")
	ip(t, "link", "set", name("a-dummy"), "alias", mark("a-dummy"))
	addTap(name("a-tap"))
	addTap(name("a-other"))
	ip(t, "link", "set", name("a-other"), "alias", mark("a-else"))
	addTap("ebtunrelated")
	ip(t, "link", "set", "ebtunrelated", "alias", mark("a-gone"))
	foreign := []string{name("a-dummy"), name("a-tap"), name("a-other"), "ebtunrelated", "br0"}
	before := configs(t, foreign...)

	a := startAgent(t, Kernel{}, "br0")
	c := a.client(t)
	for _, id := range []string{"a-dummy", "a-tap", "a-other"} {
		if _, err := c.Attach(t.Context(), attachRequest(id, "m-"+id, 1, grantContext(t, "br0", 0))); eristatus.Reason(err) != eristatus.ReasonConflict {
			t.Errorf("Attach %s: %v, want CONFLICT", id, err)
		}
	}
	a.restart(t)
	c = a.client(t)
	for _, id := range []string{"a-dummy", "a-tap", "a-other", "a-gone"} {
		req := attachRequest(id, "m-"+id, 1, nil)
		if _, err := c.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: id, Subject: req.Subject}); err != nil {
			t.Errorf("Detach %s: %v", id, err)
		}
	}
	unchanged(t, "the foreign interfaces", configs(t, foreign...), before)
}

// TestKernelUnfinishedTapGoes: a tap that could not be plugged is gone, not
// left behind.
func TestKernelUnfinishedTapGoes(t *testing.T) {
	addBridge(t, "br0", 1500)
	names := linkNames(t)
	br := link(t, "br0")
	br.Attrs().Index = 1 << 20 // no such bridge
	if err := create(tapOf("a-1", "br0", bridge.MAC("m-1/eth0")), br); err == nil {
		t.Fatal("plugged into a bridge that is not there")
	}
	unchanged(t, "the interfaces", linkNames(t), names)
}

// TestKernelReadoption runs the agent's binary, kills it, and starts it
// again: the tap is the same device, open in its VMM all along. When the tap
// is gone, the next start makes it again.
func TestKernelReadoption(t *testing.T) {
	addBridge(t, "br0", 1500)
	dir := t.TempDir()
	t.Chdir(dir)
	a := &agent{path: "node.sock"}
	start := func() (kill func()) {
		t.Helper()
		cmd := exec.Command(os.Getenv("ECTOBASE_BRIDGE_NODE"), "--endpoint=unix://"+filepath.Join(dir, a.path), "--state-dir="+filepath.Join(dir, "state"), "--allowed-bridges=br0")
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		kill = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
		t.Cleanup(kill)
		return kill
	}
	req := attachRequest("a-1", "m-1", 1, grantContext(t, "br0", 0))
	name := tapOf("a-1", "", nil).Name
	attach := func() string {
		t.Helper()
		got, err := a.client(t).Attach(t.Context(), req, grpc.WaitForReady(true))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(got.GetDevice().GetTap().GetName(), got.GetMac(), got.GetMtu(), config(t, name))
	}

	kill := start()
	first := attach()
	vmm := openTap(t, name)
	kill()
	kill = start()
	unchanged(t, "Attach after the crash", attach(), first)
	if _, err := vmm.Write(make([]byte, 64)); err != nil {
		t.Errorf("the VMM's tap after the crash: %v", err)
	}
	if err := vmm.Close(); err != nil {
		t.Fatal(err)
	}

	kill()
	ip(t, "link", "del", name)
	start()
	// The start itself makes the tap again: this only waits for it.
	c := a.client(t)
	if _, err := c.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: "nothing"}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	l := link(t, name)
	if err := owned(l, tapOf("a-1", "br0", nil)); err != nil || l.Attrs().MasterIndex != link(t, "br0").Attrs().Index {
		t.Errorf("after the tap was deleted it is %s (%v)", config(t, name), err)
	}
	if _, err := c.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: "a-1", Subject: req.Subject}); err != nil {
		t.Fatal(err)
	}
	if _, err := netlink.LinkByName(name); !errors.As(err, &netlink.LinkNotFoundError{}) {
		t.Errorf("after Detach: %v", err)
	}
}
