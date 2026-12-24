// Copyright ectobase contributors
// SPDX-License-Identifier: Apache-2.0

package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ectobase/ectobase/eri/subject"
)

const (
	stateFile    = "node.json"
	stateVersion = 1
)

// attachment is one attachment the agent holds. Its tap derives from its id
// and its subject.
type attachment struct {
	Subject string `json:"subject"`
	// Context is the Attach request's, which tells a repeated Attach from a
	// changed one.
	Context []byte `json:"context"`
	Bridge  string `json:"bridge"`
	// MTU is the guest's, as the first Attach answered it.
	MTU uint32 `json:"mtu"`
}

// state is node.json: the attachments, by id, and each subject's epochs and
// tombstones. A subject's stay until the host is rebooted, as a detached id is
// never attached again (safe retry): some hundred bytes for each interface.
type state struct {
	Version int `json:"version"`
	// Boot is the boot of the host that the rest is of (sinceBoot). Empty in a
	// file of a version that did not record it.
	Boot        string                          `json:"boot,omitempty"`
	Attachments map[string]attachment           `json:"attachments"`
	Subjects    map[string]subject.SubjectState `json:"subjects"`
}

func newState() *state {
	return &state{Version: stateVersion, Attachments: map[string]attachment{}, Subjects: map[string]subject.SubjectState{}}
}

func parseState(b []byte) (*state, error) {
	st := newState()
	if len(b) > 0 {
		if err := json.Unmarshal(b, st); err != nil {
			return nil, fmt.Errorf("%s: %w", stateFile, err)
		}
	}
	if st.Version != stateVersion {
		return nil, fmt.Errorf("%s: version %d, want %d", stateFile, st.Version, stateVersion)
	}
	return st, nil
}

// loadState reads the state in dir; a missing file is an empty state.
func loadState(dir string) (*state, error) {
	b, err := os.ReadFile(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return parseState(nil)
	}
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, fmt.Errorf("%s is empty", stateFile)
	}
	return parseState(b)
}

// tracker returns a tracker with st's subjects.
func (st *state) tracker() (*subject.Tracker, error) {
	t := subject.NewTracker(subject.NodeTier)
	for k, s := range st.Subjects {
		if err := t.Restore(k, s); err != nil {
			return nil, fmt.Errorf("%s: %w", stateFile, err)
		}
	}
	return t, nil
}

// update returns the state after fn, saved in dir before update returns. An
// error of fn, or of saving, leaves st as it is.
func (st *state) update(dir string, fn func(*state, *subject.Tracker) error) (*state, error) {
	before, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	next, err := parseState(before)
	if err != nil {
		return nil, err
	}
	t, err := next.tracker()
	if err != nil {
		return nil, err
	}
	if err := fn(next, t); err != nil {
		return nil, err
	}
	for _, k := range t.SubjectIDs() {
		next.Subjects[k], _ = t.Snapshot(k)
	}
	after, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(before, after) {
		if err := save(dir, after); err != nil {
			return nil, fmt.Errorf("saving %s: %w", stateFile, err)
		}
	}
	return next, nil
}

// bootID is the kernel's id of the host's present boot. A container reads the
// host's: the file is of no namespace.
func bootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b)), err
}

// save replaces the state file in dir atomically and durably.
func save(dir string, b []byte) error {
	tmp := filepath.Join(dir, "."+stateFile+".tmp") // one agent, one writer
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, stateFile)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
