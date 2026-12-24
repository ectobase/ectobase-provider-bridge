// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// ErrForeign says that an interface has an attachment's tap name, but is not
// that attachment's tap: this provider did not make it.
var ErrForeign = errors.New("not this attachment's tap")

// Links is what the agent does to a host's interfaces.
type Links interface {
	// BridgeMTU returns the MTU of the bridge name, and an error if there is
	// no such interface or it is no bridge.
	BridgeMTU(name string) (uint32, error)
	// EnsureTap makes t exist, up, as a port of its bridge. It returns an
	// error wrapping ErrForeign if another interface has t's name, which it
	// leaves alone.
	EnsureTap(t Tap) error
	// DeleteTap deletes t if it exists. It returns an error wrapping
	// ErrForeign as EnsureTap does.
	DeleteTap(t Tap) error
	// Taps lists the names of the taps that this provider made.
	Taps() ([]string, error)
}

// Tap is one attachment's tap device. Its name and its mark, which the
// kernel keeps as the interface's alias, both derive from the attachment's
// id: an interface with both is the one this provider made for it.
type Tap struct {
	Name, Mark string
	Bridge     string
	// GuestMAC is the guest's address; the tap itself gets another (hostMAC).
	GuestMAC net.HardwareAddr
}

// markPrefix starts the mark of every tap of this provider.
const markPrefix = "bridge.ectobase.dev/attachment="

// TapPrefix starts the name of every tap of this provider.
const TapPrefix = "ebt"

func tapOf(attachmentID, bridge string, guestMAC net.HardwareAddr) Tap {
	h := sha256.Sum256([]byte(attachmentID))
	return Tap{
		Name: TapPrefix + hex.EncodeToString(h[:6]), // 15 bytes, the most the kernel takes
		Mark: markPrefix + attachmentID, Bridge: bridge, GuestMAC: guestMAC,
	}
}

// hostMAC is the tap's own address: the guest's with a first byte of 0xfe. A
// bridge without a configured address takes the lowest one of its ports, so
// a high one leaves the bridge the address of the host's own port.
func hostMAC(guest net.HardwareAddr) net.HardwareAddr {
	return append(net.HardwareAddr{0xfe}, guest[1:]...)
}

// Kernel is the Links of the network namespace the process runs in.
type Kernel struct{}

func (Kernel) BridgeMTU(name string) (uint32, error) {
	br, err := bridgeLink(name)
	if err != nil {
		return 0, err
	}
	return uint32(br.Attrs().MTU), nil
}

func bridgeLink(name string) (netlink.Link, error) {
	l, err := netlink.LinkByName(name)
	if err != nil {
		return nil, fmt.Errorf("bridge %s: %w", name, err)
	}
	// LinkByName finds an interface by its alternative names too.
	if l.Type() != "bridge" || l.Attrs().Name != name {
		return nil, fmt.Errorf("bridge %s: interface %s is a %s", name, l.Attrs().Name, l.Type())
	}
	return l, nil
}

// owned returns an error wrapping ErrForeign unless l is t.
func owned(l netlink.Link, t Tap) error {
	tap, ok := l.(*netlink.Tuntap)
	if !ok || tap.Mode != netlink.TUNTAP_MODE_TAP || tap.Name != t.Name || tap.Alias != t.Mark {
		return fmt.Errorf("interface %s (%s, alias %q) is %w", l.Attrs().Name, l.Type(), l.Attrs().Alias, ErrForeign)
	}
	return nil
}

func (Kernel) EnsureTap(t Tap) error {
	br, err := bridgeLink(t.Bridge)
	if err != nil {
		return err
	}
	l, err := netlink.LinkByName(t.Name)
	if errors.As(err, &netlink.LinkNotFoundError{}) {
		return create(t, br)
	}
	if err != nil {
		return err
	}
	if err := owned(l, t); err != nil {
		return err
	}
	return plug(l, br)
}

func (Kernel) DeleteTap(t Tap) error {
	l, err := netlink.LinkByName(t.Name)
	if errors.As(err, &netlink.LinkNotFoundError{}) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := owned(l, t); err != nil {
		return err
	}
	return netlink.LinkDel(l)
}

func (Kernel) Taps() ([]string, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range links {
		if _, ok := l.(*netlink.Tuntap); ok && strings.HasPrefix(l.Attrs().Alias, markPrefix) {
			names = append(names, l.Attrs().Name)
		}
	}
	return names, nil
}

// create makes t with the flags a VMM opens a single-queue tap with. The
// device becomes persistent only once it is marked and plugged: until then
// it goes with the file descriptor, so a crash or an error leaves no device
// that nobody could prove to be ours.
func create(t Tap, br netlink.Link) error {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("opening /dev/net/tun: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	ifr, err := unix.NewIfreq(t.Name)
	if err != nil {
		return err
	}
	// IFF_TUN_EXCL: fail rather than open an interface that exists.
	ifr.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI | unix.IFF_VNET_HDR | unix.IFF_TUN_EXCL)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		return fmt.Errorf("creating tap %s: %w", t.Name, err)
	}
	l, err := netlink.LinkByName(t.Name)
	if err != nil {
		return fmt.Errorf("tap %s: %w", t.Name, err)
	}
	if err := netlink.LinkSetAlias(l, t.Mark); err != nil {
		return fmt.Errorf("marking tap %s: %w", t.Name, err)
	}
	if err := netlink.LinkSetHardwareAddr(l, hostMAC(t.GuestMAC)); err != nil {
		return fmt.Errorf("setting the address of tap %s: %w", t.Name, err)
	}
	if err := plug(l, br); err != nil {
		return err
	}
	if err := unix.IoctlSetInt(fd, unix.TUNSETPERSIST, 1); err != nil {
		return fmt.Errorf("keeping tap %s: %w", t.Name, err)
	}
	return nil
}

// plug makes the tap l a port of br, and up. It takes the bridge's MTU
// first: the kernel lowers a bridge's MTU to that of its smallest port.
func plug(l, br netlink.Link) error {
	name, bridge := l.Attrs().Name, br.Attrs()
	if l.Attrs().MasterIndex != bridge.Index {
		if err := netlink.LinkSetMTU(l, bridge.MTU); err != nil {
			return fmt.Errorf("setting the MTU of tap %s: %w", name, err)
		}
		if err := netlink.LinkSetMasterByIndex(l, bridge.Index); err != nil {
			return fmt.Errorf("adding tap %s to bridge %s: %w", name, bridge.Name, err)
		}
	}
	if l.Attrs().Flags&net.FlagUp == 0 {
		if err := netlink.LinkSetUp(l); err != nil {
			return fmt.Errorf("bringing up tap %s: %w", name, err)
		}
	}
	return nil
}
