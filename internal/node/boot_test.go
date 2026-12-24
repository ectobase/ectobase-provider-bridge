// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

//go:build !vmtest

package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
	networkpluginv1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/networkplugin/v1alpha1"
)

const (
	// envAgent makes the test binary an agent process on the state directory it
	// names (agentProcess).
	envAgent = "ECTOBASE_BRIDGE_TEST_AGENT"
	// envInNamespace is set in the namespace that inNamespace made.
	envInNamespace = "ECTOBASE_BRIDGE_IN_NAMESPACE"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv(envAgent); dir != "" {
		os.Exit(agentProcess(dir))
	}
	os.Exit(m.Run())
}

// inNamespace runs the calling test again in a user and network namespace of its
// own, where it can make interfaces without root and none of the host's is seen.
// It reports whether this is that run.
func inNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv(envInNamespace) != "" {
		return true
	}
	if out, err := exec.Command("unshare", "-rn", "true").CombinedOutput(); err != nil {
		t.Skipf("no user and network namespace here: %v: %s", err, out)
	}
	cmd := exec.Command("unshare", "-rn", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), envInNamespace+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	return false
}

// agentProcess is an agent that attaches and detaches without end, so that a
// kill hits it in a write of node.json.
func agentProcess(dir string) int {
	n, err := New(Config{Allowed: bridge.Allowed{"br0"}, StateDir: dir, Links: Kernel{}})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	c, err := bridge.Context{Bridge: "br0", Network: "uid-1"}.Encode()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("ready")
	for i := 0; ; i++ {
		id := fmt.Sprintf("p%d-%d", os.Getpid(), i)
		req := attachRequest(id, id, 1, c)
		if _, err := n.Attach(context.Background(), req); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if _, err := n.Detach(context.Background(), &networkpluginv1alpha1.DetachRequest{AttachmentId: id, Subject: req.Subject}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func makeBridge(t *testing.T) {
	t.Helper()
	must(t, netlink.LinkAdd(&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: "br0", MTU: 1500}}))
	l, err := netlink.LinkByName("br0")
	must(t, err)
	must(t, netlink.LinkSetUp(l))
}

func startNode(t *testing.T, dir string, links Links, boot func() (string, error)) *Node {
	t.Helper()
	n, err := New(Config{Allowed: bridge.Allowed{"br0"}, StateDir: dir, Links: links, BootID: boot})
	must(t, err)
	return n
}

func attachTo(t *testing.T, n *Node, id, machine string) error {
	t.Helper()
	_, err := n.Attach(t.Context(), attachRequest(id, machine, 1, grantContext(t, "br0", 0)))
	return err
}

func detachFrom(t *testing.T, n *Node, id, machine string) {
	t.Helper()
	_, err := n.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: id, Subject: attachRequest(id, machine, 1, nil).Subject})
	must(t, err)
}

func recorded(t *testing.T, dir string) *state {
	t.Helper()
	st, err := loadState(dir)
	must(t, err)
	return st
}

// vms are two VMs that hold their taps open, one sending the other a numbered
// frame each millisecond.
type vms struct {
	taps      []string
	links     string
	sent, got atomic.Uint64
	stop      func()
}

const (
	vnetHdr   = 10     // before each frame of a tap with IFF_VNET_HDR
	etherType = 0x88b5 // for local experiments
)

func startVMs(t *testing.T, n *Node) *vms {
	t.Helper()
	v := &vms{}
	var files []*os.File
	for _, id := range []string{"a", "b"} {
		must(t, attachTo(t, n, id, "m-"+id))
		name := tapOf(id, "", nil).Name
		fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		must(t, err)
		ifr, err := unix.NewIfreq(name)
		must(t, err)
		ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI | unix.IFF_VNET_HDR)
		must(t, unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr))
		f := os.NewFile(uintptr(fd), name)
		t.Cleanup(func() { _ = f.Close() })
		v.taps, files = append(v.taps, name), append(files, f)
	}
	v.links = describe(t, v.taps...)
	from, to := bridge.MAC("m-a/eth0"), bridge.MAC("m-b/eth0")
	frame := binary.BigEndian.AppendUint16(slices.Concat(make([]byte, vnetHdr), []byte(to), []byte(from)), etherType)
	frame = append(frame, make([]byte, 46)...)
	receive := func(wait time.Duration) bool {
		b := make([]byte, 4096)
		_ = files[1].SetReadDeadline(time.Now().Add(wait))
		for {
			n, err := files[1].Read(b)
			if err != nil {
				return false
			}
			if n > vnetHdr+14 && binary.BigEndian.Uint16(b[vnetHdr+12:]) == etherType && net.HardwareAddr(b[vnetHdr+6:vnetHdr+12]).String() == from.String() {
				return true
			}
		}
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		_, err := files[0].Write(frame)
		must(t, err)
		if receive(50 * time.Millisecond) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the VMs cannot reach each other")
		}
	}
	for receive(50 * time.Millisecond) { // what is still on its way
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			if receive(200 * time.Millisecond) {
				v.got.Add(1)
				continue
			}
			select {
			case <-done:
				return
			default:
			}
		}
	})
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
			if _, err := files[0].Write(frame); err != nil {
				t.Errorf("sending: %v", err)
				return
			}
			v.sent.Add(1)
		}
	})
	v.stop = sync.OnceFunc(func() { close(done); wg.Wait() })
	t.Cleanup(v.stop)
	return v
}

// describe is what must not change of the links: one made again has another index.
func describe(t *testing.T, names ...string) string {
	t.Helper()
	var s []string
	for _, name := range names {
		l, err := netlink.LinkByName(name)
		must(t, err)
		a := l.Attrs()
		s = append(s, fmt.Sprintf("%s index=%d master=%d mac=%s mtu=%d alias=%s up=%v", a.Name, a.Index, a.MasterIndex, a.HardwareAddr, a.MTU, a.Alias, a.Flags&net.FlagUp != 0))
	}
	return strings.Join(s, "\n")
}

func (v *vms) expect(t *testing.T, when string) {
	t.Helper()
	if got := describe(t, v.taps...); got != v.links {
		t.Fatalf("%s the taps are\n%s\nwant\n%s", when, got, v.links)
	}
}

func (v *vms) expectNoGap(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); v.sent.Load() < 100 && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
	}
	v.stop()
	if sent, got := v.sent.Load(), v.got.Load(); sent < 100 || got != sent {
		t.Fatalf("%d of %d frames between the VMs arrived", got, sent)
	}
}

// TestAnAgentRestartKeepsRunningVMs: the agent is started again within one boot,
// in order, and after kills while it writes node.json. The taps that VMs have
// open stay, and no frame between them is lost.
func TestAnAgentRestartKeepsRunningVMs(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	makeBridge(t)
	dir := t.TempDir()
	v := startVMs(t, startNode(t, dir, Kernel{}, nil))
	startNode(t, dir, Kernel{}, nil)
	v.expect(t, "after an orderly restart")
	for i := range 10 {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), envAgent+"="+dir)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.StdoutPipe()
		must(t, err)
		must(t, cmd.Start())
		line, _ := bufio.NewReader(out).ReadString('\n')
		time.Sleep(time.Duration(5+7*i) * time.Millisecond)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if line != "ready\n" || stderr.Len() > 0 {
			t.Fatalf("agent process %d: %q, %s", i, line, stderr.String())
		}
		v.expect(t, fmt.Sprintf("after kill %d", i))
	}
	// A write that was cut off.
	must(t, os.WriteFile(filepath.Join(dir, "."+stateFile+".tmp"), []byte(`{"version":1,"att`), 0o600))
	n := startNode(t, dir, Kernel{}, nil)
	v.expect(t, "after the last restart")
	for _, id := range []string{"a", "b"} {
		must(t, attachTo(t, n, id, "m-"+id))
	}
	v.expect(t, "after the repeated Attach")
	v.expectNoGap(t)
}

// TestAnUpdateKeepsRunningVMs: a node.json without a boot id, of an earlier
// version, is kept, and has the boot id from then on.
func TestAnUpdateKeepsRunningVMs(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	makeBridge(t)
	dir := t.TempDir()
	n := startNode(t, dir, Kernel{}, nil)
	v := startVMs(t, n)
	detachFrom(t, n, "gone", "m-gone")
	path := filepath.Join(dir, stateFile)
	b, err := os.ReadFile(path)
	must(t, err)
	var file map[string]any
	must(t, json.Unmarshal(b, &file))
	delete(file, "boot")
	b, err = json.Marshal(file)
	must(t, err)
	must(t, os.WriteFile(path, b, 0o600))

	n = startNode(t, dir, Kernel{}, nil)
	v.expect(t, "after the update")
	want, err := bootID()
	must(t, err)
	if st := recorded(t, dir); st.Boot != want || want == "" || len(st.Attachments) != 2 {
		t.Fatalf("after the update node.json has %+v, want boot %q and two attachments", st, want)
	}
	if err := attachTo(t, n, "gone", "m-gone"); err == nil {
		t.Error("the update forgot what was detached")
	}
	startNode(t, dir, Kernel{}, nil)
	v.expect(t, "after another restart")
	v.expectNoGap(t)
}

// TestARebootEmptiesTheRecord: after a reboot the agent makes no tap and
// remembers nothing. A Detach of an earlier attachment is OK, and a new Attach
// works.
func TestARebootEmptiesTheRecord(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	makeBridge(t)
	dir := t.TempDir()
	expectTaps := func(when string, ids ...string) {
		t.Helper()
		var want []string
		for _, id := range ids {
			want = append(want, tapOf(id, "", nil).Name)
		}
		if got, err := (Kernel{}).Taps(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: taps %v (%v), want %v", when, got, err, want)
		}
	}
	n := startNode(t, dir, Kernel{}, nil)
	must(t, attachTo(t, n, "old", "m-1"))
	detachFrom(t, n, "released", "m-2")
	expectTaps("before", "old")
	must(t, Kernel{}.DeleteTap(tapOf("old", "", nil))) // what a reboot does

	second := func() (string, error) { return "boot-2", nil }
	n = startNode(t, dir, Kernel{}, second)
	expectTaps("after the reboot")
	if st := recorded(t, dir); len(st.Attachments)+len(st.Subjects) != 0 || st.Boot != "boot-2" {
		t.Fatalf("node.json after the reboot: %+v", st)
	}
	for range 2 {
		detachFrom(t, n, "old", "m-1")
	}
	expectTaps("after the Detach")
	must(t, attachTo(t, n, "new", "m-1"))
	expectTaps("after a new Attach", "new")
	startNode(t, dir, Kernel{}, second)
	expectTaps("after a restart in the new boot", "new")
	if st := recorded(t, dir); len(st.Attachments) != 1 {
		t.Fatalf("node.json after a restart in the new boot: %+v", st)
	}
}

// noList is a Links that cannot list its taps.
type noList struct{ *memLinks }

func (noList) Taps() ([]string, error) { return nil, errors.New("no answer") }

// TestTheRecordIsKeptInDoubt: node.json is kept, and its taps made, unless the
// host was certainly rebooted.
func TestTheRecordIsKeptInDoubt(t *testing.T) {
	boot := func(id string) func() (string, error) { return func() (string, error) { return id, nil } }
	unreadable := func() (string, error) { return "", errors.New("no /proc") }
	fresh := func(*memLinks) Links { return newMemLinks() }
	for name, c := range map[string]struct {
		written, now func() (string, error)
		links        func(attached *memLinks) Links
		boot         string
		loud         bool
	}{
		"the same boot":       {boot("1"), boot("1"), fresh, "1", false},
		"no boot id recorded": {unreadable, boot("2"), fresh, "2", false},
		"an unreadable one":   {boot("1"), unreadable, fresh, "1", true},
		"an empty one":        {boot("1"), boot(""), fresh, "1", true},
		"a tap is left":       {boot("1"), boot("2"), func(l *memLinks) Links { return l }, "2", true},
		"no answer on taps":   {boot("1"), boot("2"), func(*memLinks) Links { return noList{newMemLinks()} }, "2", true},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			before := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(before) })
			dir, links := t.TempDir(), newMemLinks()
			n := startNode(t, dir, links, c.written)
			must(t, attachTo(t, n, "a", "m-1"))
			detachFrom(t, n, "gone", "m-2")
			logs.Reset()
			next := c.links(links)
			n = startNode(t, dir, next, c.now)
			held, ok := next.(*memLinks)
			if !ok {
				held = next.(noList).memLinks
			}
			if len(held.held()) != 1 {
				t.Errorf("taps %v, want the attachment's", held.held())
			}
			if err := attachTo(t, n, "gone", "m-2"); err == nil {
				t.Error("what was detached is forgotten")
			}
			if st := recorded(t, dir); st.Boot != c.boot || len(st.Attachments) != 1 {
				t.Errorf("node.json has %+v, want boot %q and one attachment", st, c.boot)
			}
			if loud := strings.Contains(logs.String(), "keeping what node.json has"); loud != c.loud {
				t.Errorf("said loudly: %v, want %v:\n%s", loud, c.loud, logs.String())
			}
		})
	}
}
