// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

// Package node is the bridge provider's host agent: the NetworkPlugin that
// core's computelet attaches interfaces through. An attachment is a tap that
// is a port of an existing bridge.
//
// It touches the bridges it is allowed (Config.Allowed) and the taps it made
// itself, which their name and their alias prove (Tap). It never creates,
// deletes or configures a bridge, and leaves every other interface alone.
package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ectobase/ectobase/eri/capability"
	"github.com/ectobase/ectobase/eri/eristatus"
	corev1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/core/v1alpha1"
	networkpluginv1alpha1 "github.com/ectobase/ectobase/eri/gen/ectobase/eri/networkplugin/v1alpha1"
	"github.com/ectobase/ectobase/eri/subject"

	"github.com/ectobase/ectobase-provider-bridge/internal/bridge"
)

// maxAttachmentID bounds an attachment id, which the tap's alias (at most
// 255 bytes) carries. Core's are UIDs.
const maxAttachmentID = 128

// Config configures a Node; every field but BootID is required.
type Config struct {
	Allowed  bridge.Allowed
	StateDir string
	Links    Links
	// BootID names the host's present boot. Default the kernel's.
	BootID func() (string, error)
}

// Node is the NetworkPlugin server.
type Node struct {
	networkpluginv1alpha1.UnimplementedNetworkPluginServer
	cfg Config

	mu    sync.Mutex
	state *state
}

// New reads the agent's state and adopts what it holds: it makes each
// attachment's tap again if it is gone. One it cannot make is logged and stops
// nothing: the next Attach tries again. A state it cannot read is an error, as
// it would forget what was detached.
//
// After a reboot of the host it starts with an empty state (sinceBoot): it makes
// a tap only once core asks for it with an Attach.
func New(cfg Config) (*Node, error) {
	if cfg.BootID == nil {
		cfg.BootID = bootID
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	st, err := loadState(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	if _, err := st.tracker(); err != nil {
		return nil, err
	}
	st = sinceBoot(cfg, st)
	n := &Node{cfg: cfg, state: st}
	for _, id := range slices.Sorted(maps.Keys(st.Attachments)) {
		a := st.Attachments[id]
		err := cfg.Allowed.Check(a.Bridge)
		if err == nil {
			err = cfg.Links.EnsureTap(a.tap(id))
		}
		if err != nil {
			slog.Error("adopting an attachment", "attachment", id, "error", err)
		}
	}
	return n, nil
}

// sinceBoot returns the state to start with: st, or an empty one if the host was
// rebooted since st was written. No tap, no VM and no call under way survives a
// reboot, and core names what it lets go of by its id, which Detach takes for
// unknown ids too. So nothing of st is needed any more.
//
// A restart of the agent alone, as for an update, must lose nothing. So st is
// kept in every doubt: the boot id cannot be read, st has none (an earlier
// version wrote it), or the host still has a tap of the agent.
func sinceBoot(cfg Config, st *state) *state {
	boot, err := cfg.BootID()
	if err == nil && boot == "" {
		err = errors.New("it is empty")
	}
	if err != nil {
		slog.Error("reading the host's boot id: keeping what node.json has", "error", err)
		return st
	}
	if st.Boot == boot {
		return st
	}
	log := slog.With("recorded", st.Boot, "present", boot, "attachments", len(st.Attachments))
	next := *st
	if st.Boot != "" {
		if taps, err := cfg.Links.Taps(); err != nil || len(taps) > 0 {
			log.Error("node.json is of another boot of the host, but the agent's taps are not known to be gone, as they are after a reboot: keeping what node.json has; find out why the boot id changed", "taps", taps, "error", err)
		} else {
			log.Info("the host was rebooted: starting without what node.json has of the earlier boot")
			next = *newState()
		}
	}
	next.Boot = boot
	b, err := json.Marshal(next)
	if err == nil {
		err = save(cfg.StateDir, b)
	}
	if err != nil {
		log.Error("saving node.json; the next change saves it", "error", err)
	}
	return &next
}

// Register installs n and its Identity on s.
func (n *Node) Register(s *grpc.Server) {
	bridge.NewIdentity(networkpluginv1alpha1.NetworkPlugin_ServiceDesc.ServiceName, map[string]string{
		capability.DeviceKinds:  corev1alpha1.DeviceKind_DEVICE_KIND_TAP.String(),
		capability.SafeRetry:    capability.SafeRetryAttach,
		bridge.AttributeBridges: n.cfg.Allowed.String(),
	}, n.ready).Register(s)
	networkpluginv1alpha1.RegisterNetworkPluginServer(s, n)
}

// ready: every allowed bridge exists, so an interface placed on the host can
// be attached. Attachments made already do not depend on it.
func (n *Node) ready() error {
	var errs []error
	for _, b := range n.cfg.Allowed {
		_, err := n.cfg.Links.BridgeMTU(b)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (a attachment) tap(id string) Tap { return tapOf(id, a.Bridge, bridge.MAC(a.Subject)) }

// commit replaces the state with what fn makes of it, once that is durable.
// The caller holds mu.
func (n *Node) commit(fn func(*state, *subject.Tracker) error) error {
	next, err := n.state.update(n.cfg.StateDir, fn)
	if err != nil {
		if _, ok := status.FromError(err); ok {
			return err // an answer of the epoch rules, or fn's
		}
		return status.Error(codes.Unavailable, err.Error())
	}
	n.state = next
	return nil
}

// Attach records the attachment, then makes its tap: a crash between the two
// leaves an attachment that New, or the repeated Attach, completes. The
// binding is empty: the NetworkRuntime needs to know nothing of the host.
func (n *Node) Attach(_ context.Context, req *networkpluginv1alpha1.AttachRequest) (*networkpluginv1alpha1.AttachResponse, error) {
	id := req.GetAttachmentId()
	if id == "" || len(id) > maxAttachmentID {
		return nil, status.Errorf(codes.InvalidArgument, "Attach needs an attachment_id of at most %d bytes", maxAttachmentID)
	}
	key, err := bridge.SubjectKey(req.GetSubject())
	if err != nil {
		return nil, err
	}
	mode, err := bridge.Mode(req.GetMode())
	if err != nil {
		return nil, err
	}
	if !slices.Contains(req.GetAcceptedDeviceKinds(), corev1alpha1.DeviceKind_DEVICE_KIND_TAP) {
		return nil, eristatus.Unsupported("the bridge provider makes taps only; accepted kinds are %v", req.GetAcceptedDeviceKinds())
	}
	c, err := bridge.DecodeContext(req.GetContext())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := n.cfg.Allowed.Check(c.Bridge); err != nil {
		return nil, eristatus.Unsupported("%v", err)
	}
	bridgeMTU, err := n.cfg.Links.BridgeMTU(c.Bridge)
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	var a attachment
	if err := n.commit(func(st *state, t *subject.Tracker) error {
		held, ok := st.Attachments[id]
		if ok && held.Subject != key {
			return eristatus.Conflict("attachment %s is of another subject", id)
		}
		if err := t.Acquire(key, id, req.GetEpoch(), mode); err != nil {
			return err
		}
		if ok {
			if !bytes.Equal(held.Context, req.GetContext()) {
				return eristatus.Conflict("attachment %s has another context", id)
			}
			a = held
			return nil
		}
		if c.MTU > bridgeMTU {
			return eristatus.Unsupported("the network's MTU %d is above the %d of bridge %s", c.MTU, bridgeMTU, c.Bridge)
		}
		a = attachment{Subject: key, Context: req.GetContext(), Bridge: c.Bridge, MTU: c.MTU}
		if a.MTU == 0 {
			a.MTU = bridgeMTU
		}
		st.Attachments[id] = a
		return nil
	}); err != nil {
		return nil, err
	}
	tap := a.tap(id)
	if err := n.cfg.Links.EnsureTap(tap); errors.Is(err, ErrForeign) {
		return nil, eristatus.Conflict("%v", err)
	} else if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return &networkpluginv1alpha1.AttachResponse{
		Device: &corev1alpha1.NetworkDevice{Kind: &corev1alpha1.NetworkDevice_Tap{Tap: &corev1alpha1.TapDevice{Name: tap.Name, Queues: 1}}},
		Mac:    tap.GuestMAC.String(),
		Mtu:    a.MTU,
	}, nil
}

// Promote follows the epoch rules, as the contract asks of every provider.
// Core never calls it: the provider allows no live migration.
func (n *Node) Promote(_ context.Context, req *networkpluginv1alpha1.PromoteRequest) (*networkpluginv1alpha1.PromoteResponse, error) {
	key, err := bridge.SubjectKey(req.GetSubject())
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := n.commit(func(_ *state, t *subject.Tracker) error { return t.Promote(key, req.GetEpoch()) }); err != nil {
		return nil, err
	}
	return &networkpluginv1alpha1.PromoteResponse{}, nil
}

// Detach deletes the attachment's tap, then forgets the attachment and
// records that its id is never attached again, an id it never saw included.
// It fails only while the kernel refuses, or the state cannot be saved: the
// caller repeats it.
func (n *Node) Detach(_ context.Context, req *networkpluginv1alpha1.DetachRequest) (*networkpluginv1alpha1.DetachResponse, error) {
	id := req.GetAttachmentId()
	n.mu.Lock()
	defer n.mu.Unlock()
	key, err := bridge.SubjectKey(req.GetSubject())
	if a, ok := n.state.Attachments[id]; ok {
		key, err = a.Subject, nil
	}
	if err != nil || id == "" {
		return &networkpluginv1alpha1.DetachResponse{}, nil // it names nothing
	}
	// An interface of the tap's name that is not ours is not the
	// attachment's: there is nothing to delete.
	if err := n.cfg.Links.DeleteTap(tapOf(id, "", nil)); errors.Is(err, ErrForeign) {
		slog.Warn("leaving an interface alone", "attachment", id, "reason", err)
	} else if err != nil {
		return nil, status.Error(codes.Unavailable, fmt.Sprintf("deleting the tap of attachment %s: %v", id, err))
	}
	if err := n.commit(func(st *state, t *subject.Tracker) error {
		delete(st.Attachments, id)
		t.Tombstone(key, id)
		return nil
	}); err != nil {
		return nil, err
	}
	return &networkpluginv1alpha1.DetachResponse{}, nil
}
