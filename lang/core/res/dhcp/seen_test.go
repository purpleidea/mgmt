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

package coreresdhcp

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/purpleidea/mgmt/engine/local"
	"github.com/purpleidea/mgmt/engine/resources/dhcp"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
)

// testSeenInit returns an Init with its own Local API, which sends each event
// on the channel.
func testSeenInit(t *testing.T) (*interfaces.Init, <-chan struct{}) {
	t.Helper()
	events := make(chan struct{}, 10)
	return &interfaces.Init{
		Event: func(ctx context.Context) error {
			select {
			case events <- struct{}{}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Local: (&local.API{
			Prefix: t.TempDir(),
			Logf:   func(format string, v ...interface{}) { t.Logf("local: "+format, v...) },
		}).Init(),
		Logf: t.Logf,
	}, events
}

// TestSeenType checks that the type that we return has every field of
// dhcp.Seen, by its JSON name, so that they can't drift apart.
func TestSeenType(t *testing.T) {
	kinds := map[reflect.Kind]types.Kind{
		reflect.Int64:  types.KindInt,
		reflect.String: types.KindStr,
		reflect.Bool:   types.KindBool,
	}
	st := reflect.TypeOf(dhcp.Seen{})
	if n := len(seenType.Val.Ord); n != st.NumField() {
		t.Errorf("the type has %d fields, but dhcp.Seen has %d", n, st.NumField())
	}
	for i := 0; i < st.NumField(); i++ {
		field := st.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		typ, exists := seenType.Val.Map[name]
		if !exists {
			t.Errorf("the type doesn't have the %s field", name)
			continue
		}
		if kind, ok := kinds[field.Type.Kind()]; !ok || typ.Kind != kind {
			t.Errorf("the %s field has the wrong type: %s", name, typ)
		}
	}
}

// TestSeenCall checks that each client that's stored is returned.
func TestSeenCall(t *testing.T) {
	init, _ := testSeenInit(t)
	obj := &SeenFunc{}
	if err := obj.Init(init); err != nil {
		t.Fatalf("func Init: %v", err)
	}
	ctx := context.Background()

	value, err := obj.Call(ctx, nil)
	if err != nil {
		t.Fatalf("func Call: %v", err)
	}
	if n := value.(*types.MapValue).Len(); n != 0 {
		t.Fatalf("got %d clients before any were seen", n)
	}

	mac := "52:54:00:aa:bb:01"
	b, err := json.Marshal(map[string]*dhcp.Seen{
		mac: {First: 1, Last: 2, Arch: "aarch64", IPXE: true, Answered: true, IP: "192.0.2.5"},
	})
	if err != nil {
		t.Fatalf("func Marshal: %v", err)
	}
	if err := init.Local.ValueSet(ctx, dhcp.SeenKey, string(b)); err != nil {
		t.Fatalf("func ValueSet: %v", err)
	}

	value, err = obj.Call(ctx, nil)
	if err != nil {
		t.Fatalf("func Call: %v", err)
	}
	exp := `{"52:54:00:aa:bb:01": struct{first: 1; last: 2; arch: "aarch64"; bios: false; ipxe: true; answered: true; ip: "192.0.2.5"}}`
	if s := value.String(); s != exp {
		t.Errorf("got: %s", s)
	}
}

// TestSeenStream checks that there's an event at startup, and whenever the
// clients change, and that it returns once it's cancelled.
func TestSeenStream(t *testing.T) {
	init, events := testSeenInit(t)
	obj := &SeenFunc{}
	if err := obj.Init(init); err != nil {
		t.Fatalf("func Init: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- obj.Stream(ctx)
	}()

	wait := func(what string) {
		t.Helper()
		select {
		case <-events:
		case <-time.After(5 * time.Second):
			t.Fatalf("no event %s", what)
		}
	}
	wait("at startup")
	if err := init.Local.ValueSet(context.Background(), dhcp.SeenKey, "{}\n"); err != nil {
		t.Fatalf("func ValueSet: %v", err)
	}
	wait("after a change")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("func Stream: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("func Stream didn't return")
	}
}
