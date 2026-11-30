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
	"fmt"
	iofs "io/fs"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/lang/embedded"
)

const (
	// ModuleName is the prefix given to all the functions in this module.
	ModuleName = "embedded"
)

// lookupModule returns the fs of the named embedded module. The name is the
// same one that it's imported with, eg: `embedded/provisioner`. It's part of a
// vardir path, so it must be a valid relative path, without any empty or dot
// dir elements, so that it can't leave the prefix.
// XXX: A nested module, eg: `embedded/a/b`, would share its dir with the `/b/`
// dir of `embedded/a`, but no module is nested like that yet.
func lookupModule(module string) (engine.Fs, error) {
	if !iofs.ValidPath(module) || module == "." {
		return nil, fmt.Errorf("invalid module name: `%s`", module)
	}
	return embedded.Lookup(module)
}
