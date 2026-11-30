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
	// FilePrefix is the prefix we prepend to any file path so that if the
	// local.VarDir API is used elsewhere, it doesn't conflict with what
	// we're doing here.
	FilePrefix = "embedded/file/"

	// FileFuncName is the name this function is registered as.
	FileFuncName = "file"

	// arg names...
	fileArgNameModule   = "module"
	fileArgNameFilename = "filename"
)

func init() {
	funcs.ModuleRegister(ModuleName, FileFuncName, func() interfaces.Func { return &FileFunc{} }) // must register the func and name
}

// FileFunc is a function that copies one file out of an embedded module, which
// is named the same as its import, eg:
// `embedded.file("embedded/provisioner", "/files/repo.tmpl")`. It puts it into
// a private directory and returns its path, which is an absolute file path. The
// contents are in our binary, so this is static. It's useful for a file that a
// resource wants on disk.
//
// XXX: This function leaves leftover files from previous binaries, so be
// cautious at least until there is a better cleanup story here.
type FileFunc struct {
	interfaces.Textarea

	init *interfaces.Init
}

// String returns a simple name for this function. This is needed so this struct
// can satisfy the pgraph.Vertex interface.
func (obj *FileFunc) String() string {
	return FileFuncName
}

// ArgGen returns the Nth arg name for this function.
func (obj *FileFunc) ArgGen(index int) (string, error) {
	seq := []string{fileArgNameModule, fileArgNameFilename}
	if l := len(seq); index >= l {
		return "", fmt.Errorf("index %d exceeds arg length of %d", index, l)
	}
	return seq[index], nil
}

// Validate makes sure we've built our struct properly. It is usually unused for
// normal functions that users can use directly.
func (obj *FileFunc) Validate() error {
	return nil
}

// Info returns some static info about itself.
func (obj *FileFunc) Info() *interfaces.Info {
	return &interfaces.Info{
		Pure: false, // it writes to our local disk
		Memo: false,
		Fast: false,
		Spec: false,
		Sig:  types.NewType(fmt.Sprintf("func(%s str, %s str) str", fileArgNameModule, fileArgNameFilename)),
	}
}

// Init runs some startup code for this function.
func (obj *FileFunc) Init(init *interfaces.Init) error {
	obj.init = init
	return nil
}

// Call this function with the input args and return the value if it is possible
// to do so at this time.
func (obj *FileFunc) Call(ctx context.Context, args []types.Value) (types.Value, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("not enough args")
	}
	module := args[0].Str()
	filename := args[1].Str()

	if !strings.HasPrefix(filename, "/") {
		return nil, fmt.Errorf("filename was not absolute, got: `%s`", filename)
	}
	if strings.HasSuffix(filename, "/") {
		return nil, fmt.Errorf("filename must not be a dir")
	}
	fs, err := lookupModule(module)
	if err != nil {
		return nil, err
	}

	if obj.init == nil {
		return nil, funcs.ErrCantSpeculate
	}

	// We clean it first, the same as the embedded fs does, so that the copy
	// is where the file comes from, and a .. can't leave our prefix.
	p := path.Clean(filename)
	if p == "/" { // eg: /..
		return nil, fmt.Errorf("filename must not be a dir")
	}
	dir, base := path.Split(p)
	prefix := fmt.Sprintf("%s/", path.Join(FilePrefix, module, dir))

	result, err := obj.init.Local.VarDir(ctx, prefix)
	if err != nil {
		return nil, err
	}

	info, err := fs.Stat(p)
	if err != nil {
		return nil, errwrap.Wrapf(err, "can't stat file `%s` in module `%s`", filename, module)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("file `%s` in module `%s` is a dir", filename, module)
	}
	if err := util.SyncFileToDisk(fs, p, result+base, info.Mode()); err != nil {
		return nil, errwrap.Wrapf(err, "can't sync file `%s` from module `%s`", filename, module)
	}

	return &types.StrValue{
		V: result + base,
	}, nil
}
