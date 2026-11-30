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
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/purpleidea/mgmt/engine/local"
	"github.com/purpleidea/mgmt/lang/embedded"
	"github.com/purpleidea/mgmt/lang/funcs"
	"github.com/purpleidea/mgmt/lang/interfaces"
	"github.com/purpleidea/mgmt/lang/types"
)

// testModule is an embedded module that only these tests register.
const testModule = "embedded/coreembeddedtest"

func init() {
	// Like an embedded fs, each file is 0444 and each implicit dir is 0555.
	embedded.ModuleRegister(testModule, fstest.MapFS{
		"top":            &fstest.MapFile{Data: []byte("top"), Mode: 0444},
		"web/index.html": &fstest.MapFile{Data: []byte("html"), Mode: 0444},
		"web/sub/x":      &fstest.MapFile{Data: []byte("x"), Mode: 0444},
	})
}

// testInit returns an Init with a Local API in a new temporary prefix, and the
// vardir in it.
func testInit(t *testing.T) (*interfaces.Init, string) {
	t.Helper()
	prefix := t.TempDir()
	init := &interfaces.Init{
		Local: (&local.API{
			Prefix: prefix,
			Logf: func(format string, v ...interface{}) {
				t.Logf("local: "+format, v...)
			},
		}).Init(),
	}
	return init, filepath.Join(prefix, "vardir") + "/"
}

// testCall calls the function with a module and a path.
func testCall(f interfaces.Func, module, p string) (string, error) {
	args := []types.Value{
		&types.StrValue{V: module},
		&types.StrValue{V: p},
	}
	v, err := f.Call(context.Background(), args)
	if err != nil {
		return "", err
	}
	return v.Str(), nil
}

// testReadFile returns the contents of a file, or fails the test.
func testReadFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	return string(b)
}

func TestDirectoryFunc(t *testing.T) {
	init, vardir := testInit(t)
	f := &DirectoryFunc{}
	if err := f.Init(init); err != nil {
		t.Fatalf("func Init: %v", err)
	}

	result, err := testCall(f, testModule, "/web/")
	if err != nil {
		t.Fatalf("func Call: %v", err)
	}
	if expected := vardir + DirectoryPrefix + testModule + "/web/"; result != expected {
		t.Errorf("got %s, expected %s", result, expected)
	}
	files := map[string]string{
		"index.html": "html",
		"sub/x":      "x",
	}
	for k, v := range files {
		if s := testReadFile(t, result+k); s != v {
			t.Errorf("file %s: got %s, expected %s", k, s, v)
		}
	}

	// It's cleaned, so it's the same copy.
	again, err := testCall(f, testModule, "/web/../web/")
	if err != nil {
		t.Fatalf("func Call again: %v", err)
	}
	if again != result {
		t.Errorf("got %s, expected %s", again, result)
	}

	// A .. can't leave our prefix.
	root, err := testCall(f, testModule, "/../")
	if err != nil {
		t.Fatalf("func Call root: %v", err)
	}
	if expected := vardir + DirectoryPrefix + testModule + "/"; root != expected {
		t.Errorf("got %s, expected %s", root, expected)
	}
	if s := testReadFile(t, root+"top"); s != "top" {
		t.Errorf("file top: got %s, expected top", s)
	}

	bad := []struct {
		module    string
		directory string
	}{
		{"", "/web/"},
		{".", "/web/"},
		{"..", "/web/"},
		{"coreembeddedtest", "/web/"},
		{"/" + testModule, "/web/"},
		{testModule + "/", "/web/"},
		{"embedded/../" + testModule, "/web/"},
		{"embedded/nope", "/web/"},
		{testModule, "web/"},
		{testModule, "/web"},
		{testModule, "/nope/"},
	}
	for _, x := range bad {
		if _, err := testCall(f, x.module, x.directory); err == nil {
			t.Errorf("module `%s` and directory `%s`: expected an error", x.module, x.directory)
		}
	}
}

func TestFileFunc(t *testing.T) {
	init, vardir := testInit(t)
	f := &FileFunc{}
	if err := f.Init(init); err != nil {
		t.Fatalf("func Init: %v", err)
	}

	result, err := testCall(f, testModule, "/web/index.html")
	if err != nil {
		t.Fatalf("func Call: %v", err)
	}
	if expected := vardir + FilePrefix + testModule + "/web/index.html"; result != expected {
		t.Errorf("got %s, expected %s", result, expected)
	}
	if s := testReadFile(t, result); s != "html" {
		t.Errorf("got %s, expected html", s)
	}
	info, err := os.Stat(result)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm()&0200 == 0 {
		t.Errorf("file isn't writable by its owner: %s", info.Mode())
	}

	// It's cleaned, so a .. can't leave our prefix.
	top, err := testCall(f, testModule, "/../web/../top")
	if err != nil {
		t.Fatalf("func Call top: %v", err)
	}
	if expected := vardir + FilePrefix + testModule + "/top"; top != expected {
		t.Errorf("got %s, expected %s", top, expected)
	}
	if s := testReadFile(t, top); s != "top" {
		t.Errorf("file top: got %s, expected top", s)
	}

	bad := []struct {
		module   string
		filename string
	}{
		{"", "/top"},
		{".", "/top"},
		{"..", "/top"},
		{"coreembeddedtest", "/top"},
		{"/" + testModule, "/top"},
		{testModule + "/", "/top"},
		{"embedded/../" + testModule, "/top"},
		{"embedded/nope", "/top"},
		{testModule, "top"},
		{testModule, "/web/"},
		{testModule, "/web"},
		{testModule, "/.."},
		{testModule, "/nope"},
	}
	for _, x := range bad {
		if _, err := testCall(f, x.module, x.filename); err == nil {
			t.Errorf("module `%s` and filename `%s`: expected an error", x.module, x.filename)
		}
	}
}

// TestSpeculate checks that each function can't be speculated without an Init,
// but that it still errors on bad args.
func TestSpeculate(t *testing.T) {
	for _, x := range []struct {
		f interfaces.Func
		p string
	}{
		{&DirectoryFunc{}, "/web/"},
		{&FileFunc{}, "/top"},
	} {
		if _, err := testCall(x.f, testModule, x.p); err != funcs.ErrCantSpeculate {
			t.Errorf("func %s: got %v, expected %v", x.f, err, funcs.ErrCantSpeculate)
		}
		if _, err := testCall(x.f, "nope", x.p); err == nil || err == funcs.ErrCantSpeculate {
			t.Errorf("func %s: got %v, expected a module error", x.f, err)
		}
	}
}
