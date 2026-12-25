// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ectobase/ectobase/eri/capability"
	"github.com/ectobase/ectobase/eri/conformance"
	"github.com/ectobase/ectobase/eri/eristatus"
	corev1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/core/v1alpha1"
	identityv1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/identity/v1alpha1"
	networkpluginv1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/networkplugin/v1alpha1"
	"github.com/ectobase/ectobase/eri/socket"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

// memLinks is a host's interfaces in memory. The real ones are tested in a
// VM (kernel_test.go).
type memLinks struct {
	mu      sync.Mutex
	bridges map[string]uint32 // name to MTU
	taps    map[string]Tap    // by name
	foreign map[string]bool   // interfaces of somebody else, by name
	fail    error             // what every change returns, if set
}

func newMemLinks() *memLinks {
	return &memLinks{bridges: map[string]uint32{"br0": 1500, "br1": 9000, "docker0": 1500}, taps: map[string]Tap{}, foreign: map[string]bool{}}
}

func (l *memLinks) BridgeMTU(name string) (uint32, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	mtu, ok := l.bridges[name]
	if !ok {
		return 0, fmt.Errorf("bridge %s: not found", name)
	}
	return mtu, nil
}

func (l *memLinks) EnsureTap(t Tap) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		return l.fail
	}
	if l.foreign[t.Name] {
		return fmt.Errorf("%s: %w", t.Name, ErrForeign)
	}
	if _, ok := l.bridges[t.Bridge]; !ok {
		return fmt.Errorf("bridge %s: not found", t.Bridge)
	}
	l.taps[t.Name] = t
	return nil
}

func (l *memLinks) DeleteTap(t Tap) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		return l.fail
	}
	if l.foreign[t.Name] {
		return fmt.Errorf("%s: %w", t.Name, ErrForeign)
	}
	delete(l.taps, t.Name)
	return nil
}

func (l *memLinks) Taps() ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Sorted(maps.Keys(l.taps)), l.fail
}

func (l *memLinks) set(f func(*memLinks)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f(l)
}

func (l *memLinks) held() map[string]Tap {
	l.mu.Lock()
	defer l.mu.Unlock()
	return maps.Clone(l.taps)
}

// agent is a Node served on a socket, as the computelet reaches it.
type agent struct {
	cfg  Config
	path string
	stop func()
	kept sync.Map // attachment id to *keptAttach
}

func startAgent(t *testing.T, links Links, allowed ...string) *agent {
	t.Helper()
	t.Chdir(t.TempDir()) // a short socket path
	a := &agent{cfg: Config{Allowed: allowed, StateDir: filepath.Join(t.TempDir(), "state"), Links: links}, path: "node.sock", stop: func() {}}
	a.start(t)
	t.Cleanup(func() { a.stop() })
	return a
}

func (a *agent) start(t *testing.T) {
	t.Helper()
	n, err := New(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(a.path)
	lis, err := net.Listen("unix", a.path)
	if err != nil {
		t.Fatal(err)
	}
	lis.(*net.UnixListener).SetUnlinkOnClose(false) // one that ends late would remove the socket of the next
	s := grpc.NewServer()
	n.Register(s)
	go func() { _ = s.Serve(lis) }()
	a.stop = s.Stop
}

func (a *agent) restart(t *testing.T) {
	t.Helper()
	a.stop()
	a.start(t)
}

func (a *agent) dial(t *testing.T) grpc.ClientConnInterface {
	t.Helper()
	path, err := filepath.Abs(a.path)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := socket.Dial("unix://"+path, grpc.WithChainUnaryInterceptor(a.keep))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func (a *agent) client(t *testing.T) networkpluginv1alpha1.NetworkPluginClient {
	return networkpluginv1alpha1.NewNetworkPluginClient(a.dial(t))
}

// keptAttach is an Attach under way to the agent.
type keptAttach struct {
	arrived, release chan struct{}
	dial             func() grpc.ClientConnInterface
}

// HoldAttach is the conformance fixture's: it keeps the next Attach of attachment id
// between the computelet and the agent, so that it is as old as what the agent was
// told since, a restart or a reboot included.
func (a *agent) HoldAttach(t *testing.T, id string) (<-chan struct{}, func()) {
	k := &keptAttach{make(chan struct{}), make(chan struct{}), func() grpc.ClientConnInterface { return a.dial(t) }}
	a.kept.Store(id, k)
	return k.arrived, sync.OnceFunc(func() { close(k.release) })
}

// keep holds the Attach that HoldAttach named, and then gives it to the agent that
// serves by then.
func (a *agent) keep(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	attach, _ := req.(*networkpluginv1alpha1.AttachRequest)
	k, ok := a.kept.LoadAndDelete(attach.GetAttachmentId())
	if !ok {
		return invoke(ctx, method, req, reply, cc, opts...)
	}
	close(k.(*keptAttach).arrived)
	<-k.(*keptAttach).release
	return k.(*keptAttach).dial().Invoke(ctx, method, req, reply, opts...)
}

// LoseRecords is the conformance fixture's: a restart without node.json, and back is
// one with the file as it was.
func (a *agent) LoseRecords(t *testing.T) (back func()) {
	t.Helper()
	file := filepath.Join(a.cfg.StateDir, stateFile)
	was, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	a.restart(t)
	return func() {
		if err := os.WriteFile(file, was, 0o600); err != nil {
			t.Fatal(err)
		}
		a.restart(t)
	}
}

func grantContext(t *testing.T, br string, mtu uint32) []byte {
	t.Helper()
	b, err := bridge.Context{Bridge: br, MTU: mtu, Network: "uid-1"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func attachRequest(id, machine string, epoch int64, context []byte) *networkpluginv1alpha1.AttachRequest {
	return &networkpluginv1alpha1.AttachRequest{
		AttachmentId: id, Subject: &corev1alpha1.NetworkSubject{MachineId: machine, Interface: "eth0"}, Epoch: epoch,
		Mode: corev1alpha1.GrantMode_GRANT_MODE_ACTIVE, Context: context,
		AcceptedDeviceKinds: []corev1alpha1.DeviceKind{corev1alpha1.DeviceKind_DEVICE_KIND_TAP},
	}
}

// runConformance runs the NetworkPlugin suite against an agent on links, restarts
// and reboots included. unplug removes the taps of the agent, as a reboot does.
func runConformance(t *testing.T, links Links, br string, unplug func()) {
	a, boot := startAgent(t, links, br), "boot-0"
	a.cfg.BootID = func() (string, error) { return boot, nil }
	a.restart(t)
	conformance.NetworkPlugin(t, conformance.NetworkPluginFixture{
		Dial:                  a.dial,
		NewContext:            func(t *testing.T, _ *corev1alpha1.NetworkSubject) []byte { return grantContext(t, br, 0) },
		UnsupportedDeviceKind: corev1alpha1.DeviceKind_DEVICE_KIND_VHOST_USER,
		Restart:               a.restart,
		Reboot: func(t *testing.T) {
			a.stop()
			unplug()
			boot += "+"
			a.start(t)
		},
		LoseRecords: a.LoseRecords,
		HoldAttach:  a.HoldAttach,
		DeviceLeft: func(t *testing.T, id string) bool {
			taps, err := links.Taps()
			if err != nil {
				t.Fatal(err)
			}
			return slices.Contains(taps, tapOf(id, "", nil).Name)
		},
	})
}

func TestNetworkPluginConformance(t *testing.T) {
	links := newMemLinks()
	runConformance(t, links, "br0", func() { links.set(func(l *memLinks) { clear(l.taps) }) })
}

// TestAdvertises: the device kind, Attach's safe retry, and the allowed
// bridges as a valid attribute; ready while every one of them is there.
func TestAdvertises(t *testing.T) {
	links := newMemLinks()
	id := identityv1alpha1.NewIdentityClient(startAgent(t, links, "br0", "br1").dial(t))
	info, err := id.GetInfo(t.Context(), &identityv1alpha1.GetInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := capability.ParsePlugin(info)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "bridge.ectobase.dev" || len(p.DeviceKinds) != 1 || len(p.Attributes) != 1 || !capability.SafeRetries(info.GetCapabilities(), capability.SafeRetryAttach) {
		t.Errorf("the plugin %+v", p)
	}
	if got := info.GetCapabilities()["bridge.ectobase.dev/bridges"]; got != "br0,br1" {
		t.Errorf("the bridges attribute is %q", got)
	}
	ready := func() bool {
		r, err := id.Probe(t.Context(), &identityv1alpha1.ProbeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return r.GetReady()
	}
	if !ready() {
		t.Error("not ready with both bridges")
	}
	links.set(func(l *memLinks) { delete(l.bridges, "br1") })
	if ready() {
		t.Error("ready without br1")
	}
}

func TestAttach(t *testing.T) {
	links := newMemLinks()
	a := startAgent(t, links, "br0", "br1")
	c := a.client(t)
	got, err := c.Attach(t.Context(), attachRequest("a-1", "m-1", 1, grantContext(t, "br1", 1400)))
	if err != nil {
		t.Fatal(err)
	}
	name := got.GetDevice().GetTap().GetName()
	tap := links.held()[name]
	if len(name) != 15 || tap.Bridge != "br1" || tap.Mark != "bridge.ectobase.dev/attachment=a-1" || got.GetMac() != bridge.MAC("m-1/eth0").String() || got.GetMtu() != 1400 || len(got.GetBinding()) != 0 {
		t.Errorf("answered %v, the tap is %+v", got, tap)
	}
	// Without an MTU in the network, the guest's is the bridge's.
	if got, err := c.Attach(t.Context(), attachRequest("a-2", "m-2", 1, grantContext(t, "br1", 0))); err != nil || got.GetMtu() != 9000 {
		t.Errorf("answered %v, %v: want MTU 9000", got, err)
	}
	// The same machine on another host, at the next epoch: the same MAC.
	other := startAgent(t, newMemLinks(), "br1")
	if moved, err := other.client(t).Attach(t.Context(), attachRequest("a-3", "m-1", 2, grantContext(t, "br1", 0))); err != nil || moved.GetMac() != got.GetMac() {
		t.Errorf("answered %v, %v: want the MAC %s", moved, err, got.GetMac())
	}
}

// TestAttachRefusals: nothing is attached, recorded or made, and the same
// attachment succeeds with a valid request afterwards.
func TestAttachRefusals(t *testing.T) {
	links := newMemLinks()
	a := startAgent(t, links, "br0", "br9")
	c := a.client(t)
	good := func() *networkpluginv1alpha1.AttachRequest {
		return attachRequest("a-1", "m-1", 1, grantContext(t, "br0", 0))
	}
	for name, tc := range map[string]struct {
		change func(*networkpluginv1alpha1.AttachRequest)
		code   codes.Code
		reason string
	}{
		"a bridge that is not allowed":     {func(r *networkpluginv1alpha1.AttachRequest) { r.Context = grantContext(t, "docker0", 0) }, codes.FailedPrecondition, eristatus.ReasonUnsupported},
		"an allowed bridge the host lacks": {func(r *networkpluginv1alpha1.AttachRequest) { r.Context = grantContext(t, "br9", 0) }, codes.Unavailable, ""},
		"an MTU above the bridge's":        {func(r *networkpluginv1alpha1.AttachRequest) { r.Context = grantContext(t, "br0", 1501) }, codes.FailedPrecondition, eristatus.ReasonUnsupported},
		"another provider's context":       {func(r *networkpluginv1alpha1.AttachRequest) { r.Context = []byte(`{"vni":7}`) }, codes.InvalidArgument, ""},
		"no subject":                       {func(r *networkpluginv1alpha1.AttachRequest) { r.Subject = nil }, codes.InvalidArgument, ""},
		"no mode":                          {func(r *networkpluginv1alpha1.AttachRequest) { r.Mode = 0 }, codes.InvalidArgument, ""},
		"an id the mark cannot hold":       {func(r *networkpluginv1alpha1.AttachRequest) { r.AttachmentId = string(make([]byte, 129)) }, codes.InvalidArgument, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := good()
			tc.change(r)
			_, err := c.Attach(t.Context(), r)
			if status.Code(err) != tc.code || eristatus.Reason(err) != tc.reason {
				t.Errorf("answered %v (%s), want %v %s", err, eristatus.Reason(err), tc.code, tc.reason)
			}
			if taps := links.held(); len(taps) != 0 {
				t.Errorf("made %v", taps)
			}
		})
	}
	if _, err := c.Attach(t.Context(), good()); err != nil {
		t.Errorf("the valid request: %v", err)
	}
	r := good()
	r.Context = grantContext(t, "br0", 1300)
	if _, err := c.Attach(t.Context(), r); eristatus.Reason(err) != eristatus.ReasonConflict {
		t.Errorf("the attachment again with another context: %v, want CONFLICT", err)
	}
}

// TestForeignDevice: an interface that has the attachment's tap name but
// not its mark is refused by Attach, and neither touched nor waited for by
// Detach.
func TestForeignDevice(t *testing.T) {
	links := newMemLinks()
	c := startAgent(t, links, "br0").client(t)
	name := tapOf("a-1", "", nil).Name
	links.set(func(l *memLinks) { l.foreign[name] = true })
	req := attachRequest("a-1", "m-1", 1, grantContext(t, "br0", 0))
	if _, err := c.Attach(t.Context(), req); eristatus.Reason(err) != eristatus.ReasonConflict {
		t.Errorf("Attach: %v, want CONFLICT", err)
	}
	if _, err := c.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: "a-1", Subject: req.Subject}); err != nil {
		t.Errorf("Detach: %v", err)
	}
}

// TestRestart: a new agent adopts the attachments, makes a tap again that
// is gone, completes one it had recorded only, and keeps what was detached
// detached. It starts with an attachment it cannot restore.
func TestRestart(t *testing.T) {
	links := newMemLinks()
	a := startAgent(t, links, "br0", "br1")
	c := a.client(t)
	attach := func(id, machine, br string) *networkpluginv1alpha1.AttachRequest {
		r := attachRequest(id, machine, 1, grantContext(t, br, 0))
		if _, err := c.Attach(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	attach("a-1", "m-1", "br0")
	gone := attach("a-2", "m-2", "br0")
	if _, err := c.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: "a-2", Subject: gone.Subject}); err != nil {
		t.Fatal(err)
	}
	// Recorded, and its tap not made: what a crash in between leaves.
	links.set(func(l *memLinks) { l.fail = errors.New("no memory") })
	half := attachRequest("a-3", "m-3", 1, grantContext(t, "br0", 0))
	if _, err := c.Attach(t.Context(), half); status.Code(err) != codes.Unavailable {
		t.Fatalf("Attach while the kernel fails: %v", err)
	}
	links.set(func(l *memLinks) { l.fail = nil })
	attach("a-4", "m-4", "br1")
	want := links.held()
	want[tapOf("a-3", "", nil).Name] = tapOf("a-3", "br0", bridge.MAC("m-3/eth0"))
	delete(want, tapOf("a-4", "", nil).Name)

	// The taps are gone, and so is br1.
	links.set(func(l *memLinks) { clear(l.taps); delete(l.bridges, "br1") })
	a.restart(t)
	if got := links.held(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("after the restart the taps are %v, want %v", got, want)
	}
	c = a.client(t)
	if _, err := c.Attach(t.Context(), gone); err == nil {
		t.Error("the detached attachment is attached again")
	}
	if _, err := c.Attach(t.Context(), attachRequest("a-0", "m-1", 0, grantContext(t, "br0", 0))); err == nil {
		t.Error("an attachment of an older epoch is attached")
	}
	if _, err := c.Attach(t.Context(), half); err != nil {
		t.Errorf("the attachment recorded only: %v", err)
	}
}

// TestRemovedFromAllowed: an attachment of a bridge that is no longer
// allowed is not plugged again, and can still be detached.
func TestRemovedFromAllowed(t *testing.T) {
	links := newMemLinks()
	a := startAgent(t, links, "br0")
	req := attachRequest("a-1", "m-1", 1, grantContext(t, "br0", 0))
	if _, err := a.client(t).Attach(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	links.set(func(l *memLinks) { clear(l.taps) })
	a.cfg.Allowed = bridge.Allowed{"br1"}
	a.restart(t)
	if taps := links.held(); len(taps) != 0 {
		t.Errorf("plugged %v into a bridge that is not allowed", taps)
	}
	c := a.client(t)
	if _, err := c.Attach(t.Context(), req); eristatus.Reason(err) != eristatus.ReasonUnsupported {
		t.Errorf("Attach: %v, want UNSUPPORTED", err)
	}
	if _, err := c.Detach(t.Context(), &networkpluginv1alpha1.DetachRequest{AttachmentId: "a-1", Subject: req.Subject}); err != nil {
		t.Errorf("Detach: %v", err)
	}
}

// TestDetachFailsUntilTheTapIsGone: an attachment whose tap could not be
// deleted is still held, and a repeated Detach deletes it.
func TestDetachFailsUntilTheTapIsGone(t *testing.T) {
	links := newMemLinks()
	a := startAgent(t, links, "br0")
	c := a.client(t)
	req := attachRequest("a-1", "m-1", 1, grantContext(t, "br0", 0))
	if _, err := c.Attach(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	detach := &networkpluginv1alpha1.DetachRequest{AttachmentId: "a-1", Subject: req.Subject}
	links.set(func(l *memLinks) { l.fail = errors.New("busy") })
	if _, err := c.Detach(t.Context(), detach); status.Code(err) != codes.Unavailable {
		t.Fatalf("Detach while the kernel fails: %v", err)
	}
	links.set(func(l *memLinks) { l.fail = nil })
	a.restart(t)
	if len(links.held()) != 1 {
		t.Fatal("the attachment was forgotten")
	}
	if _, err := a.client(t).Detach(t.Context(), detach); err != nil || len(links.held()) != 0 {
		t.Errorf("Detach again: %v, taps %v", err, links.held())
	}
}

// TestStateMustBeReadable: an agent that cannot read its state does not
// start, as it would attach what was detached.
func TestStateMustBeReadable(t *testing.T) {
	for name, content := range map[string]string{
		"empty": "", "truncated": `{"version":1,"attach`, "a later version": `{"version":2}`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(Config{Allowed: bridge.Allowed{"br0"}, StateDir: dir, Links: newMemLinks()}); err == nil {
			t.Errorf("%s: the agent starts", name)
		}
	}
	// A state that cannot be saved attaches nothing.
	links := newMemLinks()
	a := startAgent(t, links, "br0")
	if err := os.RemoveAll(a.cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	if _, err := a.client(t).Attach(t.Context(), attachRequest("a-1", "m-1", 1, grantContext(t, "br0", 0))); status.Code(err) != codes.Unavailable || len(links.held()) != 0 {
		t.Errorf("Attach without a state directory: %v, taps %v", err, links.held())
	}
}
