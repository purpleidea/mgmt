// Mgmt
// Copyright (C) James Shubin and the project contributors
// Written by James Shubin <james@shubin.ca> and the project contributors
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// Additional permission under GNU GPL version 3 section 7
//
// If you modify this program, or any covered work, by linking or combining it
// with embedded mcl code and modules (and that the embedded mcl code and
// modules which link with this program, contain a copy of their source code in
// the authoritative form) containing parts covered by the terms of any other
// license, the licensors of this program grant you additional permission to
// convey the resulting work. Furthermore, the licensors of this program grant
// the original author, James Shubin, additional permission to update this
// additional permission if he deems it necessary to achieve the goals of this
// additional permission.

// Package dhcp has what the dhcp resources share with the rest of mgmt, eg: the
// pxe clients that a dhcp:server remembers, which the res/dhcp functions read.
package dhcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/purpleidea/mgmt/engine"
	engineUtil "github.com/purpleidea/mgmt/engine/util"
	"github.com/purpleidea/mgmt/util/errwrap"
)

const (
	// SeenKey is the key of the Local value where each dhcp:server on this
	// host remembers the pxe clients that it has seen. It's a string with a
	// JSON object of Seen in it, by mac address, so it's also what a
	// local:///dhcp-seen JSONStore has in it.
	SeenKey = "dhcp-seen"

	// DefaultSeenTTL is how many seconds a dhcp:server remembers a pxe
	// client for after it last saw it, unless its SeenTTL is set.
	DefaultSeenTTL = 24 * 60 * 60 // a day

	// SeenRefresh is how old the last time that we stored for a client can
	// get before we store it again, while it keeps on asking. It's also how
	// often we look for the clients that we should forget.
	SeenRefresh = time.Minute

	// SeenMax is the most pxe clients that we remember. Anyone on the
	// network can send us a DISCOVER with any mac, so this bounds what that
	// costs us. The ones that we saw the longest ago are forgotten first.
	SeenMax = 256
)

// Seen is a pxe client that a dhcp:server has seen, which is stored under its
// mac address. Its times are in unix seconds.
type Seen struct {
	// First is when we first saw it.
	First int64 `json:"first"`

	// Last is when we last saw it. It's only stored again once it's
	// SeenRefresh old, so it can be up to that much older than the last
	// packet.
	Last int64 `json:"last"`

	// Arch is the architecture that it boots, with the names that we use
	// for each distro, eg: x86_64 or aarch64, or empty if it's unknown. A
	// bios client is always x86_64.
	Arch string `json:"arch"`

	// BIOS is true if it's a legacy bios client, instead of a uefi one.
	BIOS bool `json:"bios"`

	// IPXE is true if it's running iPXE.
	IPXE bool `json:"ipxe"`

	// Answered is true if we sent it what it needs to boot from us. With
	// proxy dhcp, a uefi client only gets that once it asks us for its
	// network boot program, so that's when this is decided.
	Answered bool `json:"answered"`

	// IP is its ip, if we know it. On our own network, it's the ip that we
	// offered it. With proxy dhcp, we only learn it when it asks us for its
	// network boot program, so we never know the ip of a client that we
	// didn't answer.
	IP string `json:"ip"`
}

// Note is what we learned about a pxe client from one packet.
type Note struct {
	// MAC is the mac address of the client.
	MAC string

	// Discover is true if this is from a DISCOVER, which is what has the
	// Arch, BIOS and IPXE fields. Otherwise it's from a pxe boot request.
	Discover bool
	Arch     string
	BIOS     bool
	IPXE     bool

	// Answered is nil if this packet didn't decide it.
	Answered *bool

	// IP is empty if this packet didn't tell us what it is.
	IP string

	time time.Time // when we got it
}

// merge returns one note with what these two notes say about the same client,
// where the newer one wins.
func (obj *Note) merge(other *Note) *Note {
	newer, older := obj, other
	if newer.time.Before(older.time) {
		newer, older = older, newer
	}
	x := *newer // copy
	if !x.Discover && older.Discover {
		x.Discover, x.Arch, x.BIOS, x.IPXE = true, older.Arch, older.BIOS, older.IPXE
	}
	if x.Answered == nil {
		x.Answered = older.Answered
	}
	if x.IP == "" {
		x.IP = older.IP
	}
	return &x
}

// update returns what we know about this client once this note is added to what
// we knew before, which is nil if it's new.
func (obj *Note) update(before *Seen) *Seen {
	t := obj.time.Unix()
	x := &Seen{
		First: t,
		Last:  t,
	}
	if before != nil {
		*x = *before // copy
		x.Last = max(x.Last, t)
	}
	if obj.Discover {
		x.Arch, x.BIOS, x.IPXE = obj.Arch, obj.BIOS, obj.IPXE
	}
	if obj.Answered != nil {
		x.Answered = *obj.Answered
	}
	if obj.IP != "" {
		x.IP = obj.IP
	}
	return x
}

// NewRecorder returns a Recorder that forgets a client once it's this old, or
// never, if it's zero. If the store isn't nil, then it also keeps the clients
// in it.
func NewRecorder(init *engine.Init, ttl time.Duration, store *engineUtil.JSONStore) *Recorder {
	return &Recorder{
		init: init,
		local: &engineUtil.JSONStore{
			Scheme:   engineUtil.JSONStoreSchemeLocal,
			Location: SeenKey,
		},
		store: store,
		ttl:   ttl,
		now:   time.Now,

		mutex:   &sync.Mutex{},
		pending: make(map[string]*Note),
		wake:    make(chan struct{}, 1),
	}
}

// Recorder remembers the pxe clients that a dhcp:server sees, in the Local
// value at SeenKey. The packet handlers only Note what they learn, which never
// blocks, and Run stores it, which runs for as long as the Watch of the
// dhcp:server does. A client is only stored again once it changes, or once its
// last time is SeenRefresh old, and the ones that are older than the ttl are
// forgotten.
//
// It can also keep them in another store, eg: in etcd, so that the rest of the
// cluster can see them. It puts every client that it has into it whenever they
// change, and once when it starts, so the store catches up with what it missed.
// Other dhcp servers can share that store, since a client there is never
// replaced by an older one of ours, and the same ones are forgotten there too.
// When the ttl is enabled, it also checks the shared store for expired clients
// periodically, even if its own clients haven't changed.
type Recorder struct {
	init  *engine.Init
	local *engineUtil.JSONStore
	store *engineUtil.JSONStore // the other store, or nil
	ttl   time.Duration         // zero means we never forget a client
	now   func() time.Time

	mutex   *sync.Mutex
	pending map[string]*Note // by mac, waiting for Run
	wake    chan struct{}    // has room for one

	// These are only used by Run.
	cache      map[string]*Seen // what's in the Local value, or nil
	sharedSync time.Time        // last shared check, or zero if changes are pending
	retry      time.Time        // when we can write after an error
}

// Note adds what a packet told us about a client, for Run to store. It never
// blocks. If Run is behind, it only keeps a note for SeenMax clients, and drops
// the rest, since anyone can send us any mac. It does nothing on a nil
// Recorder, which is for when we're not remembering anything.
func (obj *Recorder) Note(n *Note) {
	if obj == nil {
		return
	}
	n.time = obj.now()

	obj.mutex.Lock()
	if older, exists := obj.pending[n.MAC]; exists {
		n = n.merge(older)
	} else if len(obj.pending) >= SeenMax {
		obj.mutex.Unlock()
		return
	}
	obj.pending[n.MAC] = n
	obj.mutex.Unlock()

	select {
	case obj.wake <- struct{}{}:
	default: // Run is already awake
	}
}

// requeue puts notes that we couldn't store back, unless newer ones came in.
func (obj *Recorder) requeue(notes map[string]*Note) {
	obj.mutex.Lock()
	defer obj.mutex.Unlock()
	for mac, n := range notes {
		if newer, exists := obj.pending[mac]; exists {
			obj.pending[mac] = newer.merge(n)
			continue
		}
		if len(obj.pending) >= SeenMax {
			continue
		}
		obj.pending[mac] = n
	}
}

// Run stores once when it starts, which forgets the clients that got too old
// while we weren't running, and then whenever there are notes, and once every
// SeenRefresh, to forget the clients that get too old. It returns when the
// context is done.
func (obj *Recorder) Run(ctx context.Context) {
	ticker := time.NewTicker(SeenRefresh)
	defer ticker.Stop()
	for {
		obj.write(ctx)

		select {
		case <-obj.wake:
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// write stores the notes, and forgets the clients that are too old, but only if
// that changes anything. After an error, it waits for SeenRefresh before it
// tries again, and keeps the notes until then.
func (obj *Recorder) write(ctx context.Context) {
	now := obj.now()
	if now.Before(obj.retry) {
		return
	}
	if obj.cache == nil {
		value, err := obj.local.Get(ctx, obj.init)
		if err != nil {
			obj.fail(now, errwrap.Wrapf(err, "could not read the pxe clients that we've seen"))
			return
		}
		obj.cache = obj.decode(value)
	}

	obj.mutex.Lock()
	notes := obj.pending
	obj.pending = make(map[string]*Note)
	obj.mutex.Unlock()

	if !seenEqual(seenApply(obj.cache, notes, now, obj.ttl), obj.cache) {
		var result map[string]*Seen
		if err := obj.local.Edit(ctx, obj.init, func(value *string) (*string, error) {
			result = seenApply(obj.decode(value), notes, now, obj.ttl)
			return seenEncode(result)
		}); err != nil {
			obj.requeue(notes)
			obj.fail(now, errwrap.Wrapf(err, "could not store the pxe clients that we've seen"))
			return
		}
		obj.cache = result
		obj.sharedSync = time.Time{}
	}

	if obj.store == nil {
		return
	}
	if !obj.sharedSync.IsZero() && (obj.ttl <= 0 || now.Before(obj.sharedSync.Add(SeenRefresh))) {
		return
	}
	if err := obj.store.Edit(ctx, obj.init, func(value *string) (*string, error) {
		return seenEncode(seenMerge(obj.decode(value), obj.cache, now, obj.ttl))
	}); err != nil {
		obj.fail(now, errwrap.Wrapf(err, "could not store the pxe clients that we've seen in %s", obj.store))
		return
	}
	obj.sharedSync = now
}

// fail logs an error, and waits for SeenRefresh before the next write. The
// cache is read again then, since we don't know what got stored, and so the
// other store gets it all again.
func (obj *Recorder) fail(now time.Time, err error) {
	if errors.Is(err, context.Canceled) {
		return // we're shutting down
	}
	obj.init.Logf("%v", err)
	obj.retry = now.Add(SeenRefresh)
	obj.cache = nil
	obj.sharedSync = time.Time{}
}

// decode returns the clients in a stored document. One that's missing is empty,
// and so is one that's broken, which we log, since it's ours to replace.
func (obj *Recorder) decode(value *string) map[string]*Seen {
	doc := make(map[string]*Seen)
	if value == nil {
		return doc
	}
	if err := json.Unmarshal([]byte(*value), &doc); err != nil {
		obj.init.Logf("replacing the broken pxe clients that we've seen: %v", err)
		return make(map[string]*Seen)
	}
	return doc
}

// seenApply returns the clients once these notes are added to them, and the
// ones that are older than the ttl are forgotten, and then the oldest ones
// while there are too many. A note doesn't change a client unless it tells us
// more, or its last time is SeenRefresh old. The clients that it's given aren't
// changed.
func seenApply(doc map[string]*Seen, notes map[string]*Note, now time.Time, ttl time.Duration) map[string]*Seen {
	result := make(map[string]*Seen)
	for mac, x := range doc {
		if x != nil {
			result[mac] = x
		}
	}

	for mac, n := range notes {
		before := result[mac]
		x := n.update(before)
		if before != nil && before.Last+int64(SeenRefresh.Seconds()) > x.Last {
			same := *x // copy
			same.Last = before.Last
			if same == *before {
				continue // it's only newer, and not by enough
			}
		}
		result[mac] = x
	}

	return seenTidy(result, now, ttl)
}

// seenMerge returns the clients in another store once ours are added to them,
// and the ones that are too old, or too many, are forgotten, the same way that
// seenApply does. A client in that store is only replaced by ours if we saw it
// more recently, since another dhcp server might share that store. The clients
// that it's given aren't changed.
func seenMerge(doc, ours map[string]*Seen, now time.Time, ttl time.Duration) map[string]*Seen {
	result := make(map[string]*Seen)
	for mac, x := range doc {
		if x != nil {
			result[mac] = x
		}
	}
	for mac, x := range ours {
		if y, exists := result[mac]; exists && y.Last > x.Last {
			continue // another server saw it after we did
		}
		result[mac] = x
	}
	return seenTidy(result, now, ttl)
}

// seenTidy forgets the clients that are older than the ttl, and then the oldest
// ones while there are too many. It changes the map that it's given, and
// returns it.
func seenTidy(result map[string]*Seen, now time.Time, ttl time.Duration) map[string]*Seen {
	if ttl > 0 {
		oldest := now.Add(-ttl).Unix()
		for mac, x := range result {
			if x.Last < oldest {
				delete(result, mac)
			}
		}
	}

	if len(result) > SeenMax {
		macs := []string{}
		for mac := range result {
			macs = append(macs, mac)
		}
		sort.Slice(macs, func(i, j int) bool {
			a, b := result[macs[i]], result[macs[j]]
			if a.Last != b.Last {
				return a.Last < b.Last
			}
			return macs[i] < macs[j]
		})
		for _, mac := range macs[:len(macs)-SeenMax] {
			delete(result, mac)
		}
	}

	return result
}

// seenEqual returns true if these have the same clients.
func seenEqual(a, b map[string]*Seen) bool {
	if len(a) != len(b) {
		return false
	}
	for mac, x := range a {
		y, exists := b[mac]
		if !exists || *x != *y {
			return false
		}
	}
	return true
}

// seenEncode returns the document of these clients, the same way that a
// JSONStore keeps a document.
func seenEncode(doc map[string]*Seen) (*string, error) {
	b, err := json.MarshalIndent(doc, "", "\t")
	if err != nil {
		return nil, errwrap.Wrapf(err, "could not encode the pxe clients")
	}
	s := fmt.Sprintf("%s\n", b)
	return &s, nil
}
