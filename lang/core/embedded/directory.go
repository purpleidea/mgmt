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

package coreembedded

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
	"github.com/purpleidea/mgmt/util"
	"github.com/purpleidea/mgmt/util/errwrap"
)

const (
	// DirectoryPrefix is the prefix we prepend to any directory path so
	// that if the local.VarDir API is used elsewhere, it doesn't conflict
	// with what we're doing here.
	DirectoryPrefix = "embedded/directory/"

	// DirectoryFuncName is the name this function is registered as.
	DirectoryFuncName = "directory"

	// arg names...
	directoryArgNameModule    = "module"
	directoryArgNameDirectory = "directory"
)

func init() {
	funcs.ModuleRegister(ModuleName, DirectoryFuncName, func() interfaces.Func { return &DirectoryFunc{} }) // must register the func and name
}

// DirectoryFunc is a function that copies the full contents of a directory out
// of an embedded module, which is named the same as its import, eg:
// `embedded.directory("embedded/provisioner", "/files/")`. It puts them into a
// private directory and returns that path, which is an absolute directory path.
// The contents are in our binary, so this is static. It's like
// deploy.directory, but it can read from any embedded module, which is useful
// for some files that a resource wants on disk, eg: a website.
//
// XXX: This function leaves leftover files from previous binaries, so be
// cautious at least until there is a better cleanup story here.
type DirectoryFunc struct {
	interfaces.Textarea

	init *interfaces.Init
}

// String returns a simple name for this function. This is needed so this struct
// can satisfy the pgraph.Vertex interface.
func (obj *DirectoryFunc) String() string {
	return DirectoryFuncName
}

// ArgGen returns the Nth arg name for this function.
func (obj *DirectoryFunc) ArgGen(index int) (string, error) {
	seq := []string{directoryArgNameModule, directoryArgNameDirectory}
	if l := len(seq); index >= l {
		return "", fmt.Errorf("index %d exceeds arg length of %d", index, l)
	}
	return seq[index], nil
}

// Validate makes sure we've built our struct properly. It is usually unused for
// normal functions that users can use directly.
func (obj *DirectoryFunc) Validate() error {
	return nil
}

// Info returns some static info about itself.
func (obj *DirectoryFunc) Info() *interfaces.Info {
	return &interfaces.Info{
		Pure: false, // it writes to our local disk
		Memo: false,
		Fast: false,
		Spec: false,
		Sig:  types.NewType(fmt.Sprintf("func(%s str, %s str) str", directoryArgNameModule, directoryArgNameDirectory)),
	}
}

// Init runs some startup code for this function.
func (obj *DirectoryFunc) Init(init *interfaces.Init) error {
	obj.init = init
	return nil
}

// Call this function with the input args and return the value if it is possible
// to do so at this time.
func (obj *DirectoryFunc) Call(ctx context.Context, args []types.Value) (types.Value, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("not enough args")
	}
	module := args[0].Str()
	directory := args[1].Str()

	if !strings.HasPrefix(directory, "/") {
		return nil, fmt.Errorf("directory was not absolute, got: `%s`", directory)
	}
	if !strings.HasSuffix(directory, "/") {
		return nil, fmt.Errorf("directory path must be a dir")
	}
	fs, err := lookupModule(module)
	if err != nil {
		return nil, err
	}

	if obj.init == nil {
		return nil, funcs.ErrCantSpeculate
	}

	// We clean it first, the same as the embedded fs does, so that the copy
	// is where the files come from, and a .. can't leave our prefix.
	p := path.Clean(directory)
	prefix := fmt.Sprintf("%s/", path.Join(DirectoryPrefix, module, p))

	result, err := obj.init.Local.VarDir(ctx, prefix)
	if err != nil {
		return nil, err
	}

	// Sync the dir contents into our local var dir, `rsync --delete` style.
	if err := util.SyncDirToDisk(fs, p, result); err != nil {
		return nil, errwrap.Wrapf(err, "can't sync dir `%s` from module `%s`", directory, module)
	}

	return &types.StrValue{
		V: result,
	}, nil
}
