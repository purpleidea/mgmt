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

//go:build !root

package dhcp

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/local"
	engineUtil "github.com/purpleidea/mgmt/engine/util"
)

// testRecorder returns a Recorder with its own Local API, and a clock that only
// moves when the test moves it.
func testRecorder(t *testing.T, ttl time.Duration, store *engineUtil.JSONStore) (*Recorder, *time.Time) {
	t.Helper()
	init := &engine.Init{
		Local: (&local.API{
			Prefix: t.TempDir(),
			Logf:   func(format string, v ...interface{}) { t.Logf("local: "+format, v...) },
		}).Init(),
		Logf: t.Logf,
	}
	obj := NewRecorder(init, ttl, store)
	clock := time.Unix(1700000000, 0)
	obj.now = func() time.Time { return clock }
	return obj, &clock
}

// testSeen returns what's stored in the Local value.
func testSeen(t *testing.T, obj *Recorder) map[string]*Seen {
	t.Helper()
	return testStore(t, obj, obj.local)
}

// testStore returns what's stored in a store.
func testStore(t *testing.T, obj *Recorder, store *engineUtil.JSONStore) map[string]*Seen {
	t.Helper()
	value, err := store.Get(context.Background(), obj.init)
	if err != nil {
		t.Fatalf("func Get: %v", err)
	}
	doc := make(map[string]*Seen)
	if value == nil {
		return doc
	}
	if err := json.Unmarshal([]byte(*value), &doc); err != nil {
		t.Fatalf("func Unmarshal: %v", err)
	}
	return doc
}

// TestRecorder checks what gets stored, and when, and what gets forgotten.
func TestRecorder(t *testing.T) {
	obj, clock := testRecorder(t, time.Hour, nil)
	ctx := context.Background()
	start := clock.Unix()
	yes, no := true, false
	mac := "52:54:00:aa:bb:01"
	discover := func() *Note {
		return &Note{MAC: mac, Discover: true, Arch: "x86_64", Answered: &no}
	}

	obj.Note(discover())
	obj.write(ctx)
	exp := Seen{First: start, Last: start, Arch: "x86_64"}
	if x := testSeen(t, obj)[mac]; x == nil || *x != exp {
		t.Fatalf("a new client got: %+v", x)
	}

	// It's only newer, and not by enough, so nothing is stored.
	*clock = clock.Add(SeenRefresh - time.Second)
	obj.Note(discover())
	obj.write(ctx)
	if x := testSeen(t, obj)[mac]; *x != exp {
		t.Fatalf("a client that only got newer got: %+v", x)
	}

	// Once it's old enough, it's stored again.
	*clock = clock.Add(time.Second)
	obj.Note(discover())
	obj.write(ctx)
	exp.Last = clock.Unix()
	if x := testSeen(t, obj)[mac]; *x != exp {
		t.Fatalf("a client that's old enough got: %+v", x)
	}

	// A boot request tells us more, which is stored right away, and keeps
	// what the DISCOVER told us.
	*clock = clock.Add(time.Second)
	obj.Note(&Note{MAC: mac, Answered: &yes, IP: "192.0.2.5"})
	obj.write(ctx)
	exp.Last, exp.Answered, exp.IP = clock.Unix(), true, "192.0.2.5"
	if x := testSeen(t, obj)[mac]; *x != exp {
		t.Fatalf("a boot request got: %+v", x)
	}

	// Two notes before a write are merged, and the newer one wins.
	*clock = clock.Add(time.Second)
	obj.Note(&Note{MAC: mac, Answered: &no})
	*clock = clock.Add(time.Second)
	obj.Note(&Note{MAC: mac, Discover: true, Arch: "aarch64"})
	obj.write(ctx)
	exp.Last, exp.Answered, exp.Arch = clock.Unix(), false, "aarch64"
	if x := testSeen(t, obj)[mac]; *x != exp {
		t.Fatalf("two notes got: %+v", x)
	}

	// It's forgotten once it's older than the ttl, without any notes.
	*clock = clock.Add(time.Hour)
	obj.write(ctx)
	if x := testSeen(t, obj)[mac]; x == nil {
		t.Fatalf("a client was forgotten at the ttl")
	}
	*clock = clock.Add(time.Second)
	obj.write(ctx)
	if doc := testSeen(t, obj); len(doc) != 0 {
		t.Fatalf("a client wasn't forgotten after the ttl: %+v", doc)
	}

	// While the writer is behind, only SeenMax clients are kept.
	for i := 0; i < SeenMax+10; i++ {
		obj.Note(&Note{MAC: fmt.Sprintf("52:54:00:00:%02x:%02x", i/256, i%256)})
	}
	if n := len(obj.pending); n != SeenMax {
		t.Fatalf("got %d notes", n)
	}
	obj.write(ctx)

	// The ones that we saw the longest ago are forgotten first.
	for i := 0; i < 10; i++ {
		*clock = clock.Add(time.Second)
		obj.Note(&Note{MAC: fmt.Sprintf("52:54:00:ff:00:%02x", i)})
	}
	obj.write(ctx)
	doc := testSeen(t, obj)
	if len(doc) != SeenMax {
		t.Fatalf("got %d clients", len(doc))
	}
	for i := 0; i < 10; i++ {
		if _, exists := doc[fmt.Sprintf("52:54:00:ff:00:%02x", i)]; !exists {
			t.Errorf("a newer client was forgotten")
		}
	}
}

// TestRecorderRun checks that Run stores what's noted, and returns once it's
// cancelled.
func TestRecorderRun(t *testing.T) {
	obj, _ := testRecorder(t, 0, nil)
	obj.now = time.Now

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		obj.Run(ctx)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("func Run didn't return")
		}
	}()

	mac := "52:54:00:aa:bb:02"
	obj.Note(&Note{MAC: mac, Discover: true, BIOS: true})
	timeout := time.After(5 * time.Second)
	for {
		if x := testSeen(t, obj)[mac]; x != nil && x.BIOS {
			return
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-timeout:
			t.Fatalf("the note was never stored")
		}
	}
}

// TestRecorderStore checks that the other store gets every client when we
// start, and whenever they change, without replacing one that another server
// saw more recently, and that the same ones are forgotten there.
func TestRecorderStore(t *testing.T) {
	store, err := engineUtil.ParseJSONStore("file://" + t.TempDir() + "/seen.json")
	if err != nil {
		t.Fatalf("func ParseJSONStore: %v", err)
	}
	obj, clock := testRecorder(t, time.Hour, store)
	ctx := context.Background()
	start := clock.Unix()
	macA, macB := "52:54:00:aa:bb:0a", "52:54:00:aa:bb:0b"
	put := func(s *engineUtil.JSONStore, doc map[string]*Seen) {
		t.Helper()
		if err := s.Edit(ctx, obj.init, func(*string) (*string, error) {
			return seenEncode(doc)
		}); err != nil {
			t.Fatalf("func Edit: %v", err)
		}
	}

	// We saw A before we started, and another server saw both.
	ours := Seen{First: start, Last: start, Arch: "x86_64"}
	theirs := Seen{First: start + 100, Last: start + 100, Arch: "aarch64"}
	old := Seen{First: start - 5, Last: start - 5}
	put(obj.local, map[string]*Seen{macA: &ours})
	put(store, map[string]*Seen{macA: &old, macB: &theirs})

	// Even without any notes, we start by putting ours into the store.
	obj.write(ctx)
	doc := testStore(t, obj, store)
	if x := doc[macA]; x == nil || *x != ours {
		t.Errorf("the store got A: %+v", x)
	}
	if x := doc[macB]; x == nil || *x != theirs {
		t.Errorf("the store got B: %+v", x)
	}

	// We see B, but the other server saw it more recently.
	obj.Note(&Note{MAC: macB, Discover: true, Arch: "x86_64"})
	obj.write(ctx)
	if x := testSeen(t, obj)[macB]; x == nil || x.Arch != "x86_64" {
		t.Errorf("we got B: %+v", x)
	}
	if x := testStore(t, obj, store)[macB]; x == nil || *x != theirs {
		t.Errorf("the store replaced B with ours: %+v", x)
	}

	// They're all forgotten in both, once they're too old.
	*clock = time.Unix(start+100, 0).Add(time.Hour + time.Second)
	obj.write(ctx)
	if doc := testSeen(t, obj); len(doc) != 0 {
		t.Errorf("we didn't forget: %+v", doc)
	}
	if doc := testStore(t, obj, store); len(doc) != 0 {
		t.Errorf("the store didn't forget: %+v", doc)
	}
}

// TestRecorderExpiresSharedClients checks expiry while our local cache is idle.
func TestRecorderExpiresSharedClients(t *testing.T) {
	store, err := engineUtil.ParseJSONStore("local:///shared-seen")
	if err != nil {
		t.Fatal(err)
	}
	const ttl = 2 * SeenRefresh
	obj, clock := testRecorder(t, ttl, store)
	ctx := context.Background()
	const expired, recent = "52:54:00:aa:bb:0a", "52:54:00:aa:bb:0b"
	if err := store.Edit(ctx, obj.init, func(*string) (*string, error) {
		return seenEncode(map[string]*Seen{
			expired: {Last: clock.Add(-ttl).Unix()},
			recent:  {Last: clock.Unix()},
		})
	}); err != nil {
		t.Fatal(err)
	}

	obj.write(ctx)
	if doc := testStore(t, obj, store); len(doc) != 2 {
		t.Fatalf("startup should keep both shared clients: %+v", doc)
	}
	*clock = clock.Add(SeenRefresh)
	obj.write(ctx)
	if doc := testStore(t, obj, store); len(doc) != 1 || doc[recent] == nil {
		t.Errorf("only the recent shared client should remain: %+v", doc)
	}
}
