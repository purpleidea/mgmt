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

package coreresdhcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/purpleidea/mgmt/engine/resources/dhcp"
	coreres "github.com/purpleidea/mgmt/lang/core/res"
	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
	"github.com/purpleidea/mgmt/util/errwrap"
)

const (
	// SeenFuncName is the name this function is registered as.
	SeenFuncName = "seen"
)

// seenType is what the seen function returns. Its fields are the same as the
// ones of dhcp.Seen.
var seenType = types.NewType("map{str: struct{first int; last int; arch str; bios bool; ipxe bool; answered bool; ip str}}")

func init() {
	funcs.ModuleRegister(coreres.ModuleName+"/"+ModuleName, SeenFuncName, func() interfaces.Func { return &SeenFunc{} })
}

var _ interfaces.StreamableFunc = &SeenFunc{}

// SeenFunc returns the pxe clients that the dhcp:server resources on this host
// have seen, by mac address, and it changes whenever they do. Each one has when
// it was first and last seen, in unix seconds, which arch it boots, eg: x86_64
// or aarch64, whether it's a bios client, and whether it's running iPXE, and
// whether we answered it, and its ip, if we know it. See dhcp.Seen for the
// details. A client is forgotten once it hasn't been seen for the seen_ttl of
// the dhcp:server.
type SeenFunc struct {
	interfaces.Textarea

	init *interfaces.Init
}

// String returns a simple name for this function. This is needed so this struct
// can satisfy the pgraph.Vertex interface.
func (obj *SeenFunc) String() string {
	return SeenFuncName
}

// Validate makes sure we've built our struct properly.
func (obj *SeenFunc) Validate() error {
	return nil
}

// Info returns some static info about itself.
func (obj *SeenFunc) Info() *interfaces.Info {
	return &interfaces.Info{
		Pure: false, // depends on what the dhcp servers see
		Memo: false,
		Fast: false,
		Spec: false,
		Sig:  types.NewType(fmt.Sprintf("func() %s", seenType)),
		Err:  obj.Validate(),
	}
}

// Init runs some startup code for this function.
func (obj *SeenFunc) Init(init *interfaces.Init) error {
	obj.init = init
	return nil
}

// Stream returns the changing values that this func has over time. It watches
// the Local value that the dhcp servers keep them in.
func (obj *SeenFunc) Stream(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops the watch when we return

	events, err := obj.init.Local.ValueWatch(ctx, dhcp.SeenKey)
	if err != nil {
		return errwrap.Wrapf(err, "can't watch the pxe clients that we've seen")
	}

	// The watch sends its first event at startup, which is our startup
	// event.
	for {
		select {
		case _, ok := <-events:
			if !ok {
				if ctx.Err() != nil {
					return nil // we're shutting down
				}
				return fmt.Errorf("the watch of the pxe clients closed")
			}

		case <-ctx.Done():
			return nil
		}

		if err := obj.init.Event(ctx); err != nil {
			return err
		}
	}
}

// Call this function with the input args and return the value if it is possible
// to do so at this time.
func (obj *SeenFunc) Call(ctx context.Context, args []types.Value) (types.Value, error) {
	if obj.init == nil {
		return nil, funcs.ErrCantSpeculate
	}

	val, err := obj.init.Local.ValueGet(ctx, dhcp.SeenKey)
	if err != nil {
		return nil, errwrap.Wrapf(err, "can't read the pxe clients that we've seen")
	}
	doc := make(map[string]*dhcp.Seen)
	if val != nil { // nothing has been seen yet
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("the pxe clients that we've seen aren't a string")
		}
		if err := json.Unmarshal([]byte(s), &doc); err != nil {
			return nil, errwrap.Wrapf(err, "can't decode the pxe clients that we've seen")
		}
	}

	result := types.NewMap(seenType)
	for mac, x := range doc {
		if x == nil {
			continue
		}
		st := types.NewStruct(seenType.Val)
		for k, v := range map[string]types.Value{
			"first":    &types.IntValue{V: x.First},
			"last":     &types.IntValue{V: x.Last},
			"arch":     &types.StrValue{V: x.Arch},
			"bios":     &types.BoolValue{V: x.BIOS},
			"ipxe":     &types.BoolValue{V: x.IPXE},
			"answered": &types.BoolValue{V: x.Answered},
			"ip":       &types.StrValue{V: x.IP},
		} {
			if err := st.Set(k, v); err != nil {
				return nil, errwrap.Wrapf(err, "invalid field %s", k) // programming error
			}
		}
		if err := result.Set(&types.StrValue{V: mac}, st); err != nil {
			return nil, errwrap.Wrapf(err, "invalid mac %s", mac) // programming error
		}
	}
	return result, nil
}
