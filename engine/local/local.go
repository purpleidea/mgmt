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

// Package local contains functions and interfaces that are shared between
// functions and resources. It's similar to the "world" functionality, except
// that it only involves local operations that stay within a single machine or
// local mgmt instance.
package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/purpleidea/mgmt/util"
)

// errValueDecode is in the error from valueRead when the file of a value is
// there, but we can't decode it, eg: if it's corrupt.
const errValueDecode = util.Error("could not decode value")

// API implements the base handle for all the methods in this package. If we
// were going to have more than one implementation for all of these, then this
// would be an interface instead, and different packages would implement it.
// Since this is not the expectation for the local API, it's all self-contained.
type API struct {
	// Remote is the information that a remote resource passed to us if we
	// were started by one. It's nil otherwise.
	Remote *Remote

	Cancel context.CancelCauseFunc

	Prefix string
	Debug  bool
	Logf   func(format string, v ...interface{})

	// Each piece of the API can take a handle here.
	*Value // TODO: Rename to ValueImpl?

	// VarDirImpl is the implementation for the VarDir API's. The API's are
	// the collection of public methods that exist on this struct.
	*VarDirImpl

	// PoolImpl is the implementation for the Pool API's. The API's are the
	// collection of public methods that exist on this struct.
	*PoolImpl

	// CancelImpl is the implementation for the Cancel API. The API is the
	// collection of public methods that exist on this struct.
	*CancelImpl

	// HTTPPool is the implementation for the HTTP API's. It is the bridge
	// that lets http client resources publish their response status and
	// output file location for http.response functions to consume.
	*HTTPPool

	// BridgeImpl is the implementation for the Bridge API's. It is a
	// generic, in-memory, watchable registry that lets resources publish
	// runtime data for functions to consume.
	*BridgeImpl

	// FileEditImpl is the implementation for the FileEdit API's. It edits
	// whole files atomically, and serializes the edits to each path.
	// TODO: One day we could use this for all our resource file edits too!
	*FileEditImpl
}

// Init initializes the API before first use. It returns itself so it can be
// chained for API aesthetical purposes.
func (obj *API) Init() *API {
	obj.Value = &Value{}
	obj.Value.Init(&ValueInit{
		Prefix: obj.Prefix,
		Debug:  obj.Debug,
		Logf:   obj.Logf,
	})

	obj.VarDirImpl = &VarDirImpl{}
	obj.VarDirImpl.Init(&VarDirInit{
		Prefix: obj.Prefix,
		Debug:  obj.Debug,
		Logf:   obj.Logf,
	})

	obj.PoolImpl = &PoolImpl{}
	obj.PoolImpl.Init(&PoolInit{
		Prefix: obj.Prefix,
		Debug:  obj.Debug,
		Logf:   obj.Logf,
	})

	obj.CancelImpl = &CancelImpl{}
	obj.CancelImpl.Init(&CancelInit{
		Cancel: obj.Cancel,
		//Prefix: obj.Prefix,
		//Debug:  obj.Debug,
		//Logf:   obj.Logf,
	})

	obj.HTTPPool = &HTTPPool{}
	obj.HTTPPool.Init(&HTTPPoolInit{
		Debug: obj.Debug,
		Logf:  obj.Logf,
	})

	obj.BridgeImpl = &BridgeImpl{}
	obj.BridgeImpl.Init(&BridgeInit{
		Debug: obj.Debug,
		Logf:  obj.Logf,
	})

	obj.FileEditImpl = &FileEditImpl{}
	obj.FileEditImpl.Init(&FileEditInit{
		Debug: obj.Debug,
		Logf:  obj.Logf,
	})

	return obj
}

// ValueInit are the init values that the Value API needs to work correctly.
type ValueInit struct {
	Prefix string
	Debug  bool
	Logf   func(format string, v ...interface{})
}

// Value is the API for getting, setting, and watching local values. Each key is
// the name of the file of its value, so it can't be empty, contain a slash, or
// be . or ..
type Value struct {
	init         *ValueInit
	mutex        *sync.Mutex
	prefix       string
	prefixExists bool // is it okay to use the prefix?
	needsSync    bool // a visible change to the prefix has yet to be synced
	values       map[string]interface{}
	notify       map[chan struct{}]string // one chan (unique ptr) for each watch
	skipread     map[string]struct{}
}

// Init runs some initialization code for the Value API.
func (obj *Value) Init(init *ValueInit) {
	obj.init = init
	obj.mutex = &sync.Mutex{}
	obj.prefix = fmt.Sprintf("%s/", path.Join(obj.init.Prefix, "value"))
	obj.needsSync = false
	obj.values = make(map[string]interface{})
	obj.notify = make(map[chan struct{}]string)
	obj.skipread = make(map[string]struct{})

	// We don't need to, or want to, load any of the keys from disk
	// initially, because (1) this would consume memory for keys we never
	// use, and (2) we can load them on first read instead.
	// TODO: build in some sort of expiry system that deletes keys older
	// than X weeks to prevent infinite growth of the on-disk database.
}

// ValueGet pulls a value out of a local in-memory, key-value store that is
// backed by on-disk storage. While each value is intended to have an underlying
// type, we use the `any` or empty `interface{}` value to represent each value
// instead of a `types.Value` because it's more generic, and not limited to
// being used with the language type system. If the value doesn't exist, we
// return a nil value and no error.
func (obj *Value) ValueGet(ctx context.Context, key string) (interface{}, error) {
	if err := valueCheckKey(key); err != nil {
		return nil, err
	}
	prefix, err := obj.getPrefix()
	if err != nil {
		return nil, err
	}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	return obj.get(ctx, prefix, key)
}

// get is the helper version of ValueGet where the caller must hold the mutex.
// The first time that it sees a key, it loads it from disk into memory, and
// after that it only uses the memory, since everything that changes it goes
// through here.
func (obj *Value) get(ctx context.Context, prefix, key string) (interface{}, error) {
	if _, skip := obj.skipread[key]; !skip {
		val, err := valueRead(ctx, prefix, key) // must return val == nil if missing
		if err != nil {
			// We had an actual read issue. Report this and stop
			// because it means we might not be allowing our
			// cold-cache warming if we ignored it.
			return nil, err
		}
		// File not found errors are masked in the valueRead function

		// Anything in memory, will override whatever we might have
		// read, otherwise we keep what we read so the cache is warm.
		if _, exists := obj.values[key]; !exists && val != nil {
			obj.values[key] = val
		}
		// disable future disk reads since the cache is now warm!
		obj.skipread[key] = struct{}{}
	}

	return obj.values[key], nil // if it's nil, we didn't find it
}

// ValueSet sets a value to our in-memory, key-value store that is backed by
// on-disk storage. If you provide a nil value, this is the equivalent of
// removing or deleting the value. A directory sync error is returned after the
// change becomes visible. A later set can retry the sync.
func (obj *Value) ValueSet(ctx context.Context, key string, value interface{}) error {
	if err := valueCheckKey(key); err != nil {
		return err
	}
	prefix, err := obj.getPrefix()
	if err != nil {
		return err
	}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	return obj.set(ctx, prefix, key, value)
}

// set is the helper version of ValueSet where the caller must hold the mutex.
func (obj *Value) set(ctx context.Context, prefix, key string, value interface{}) error {
	// Compare with what's on disk too, if we haven't loaded it yet, or we
	// wouldn't remove a value which was only on disk. If what's on disk
	// can't be decoded, then we replace it, since nothing else can.
	v, err := obj.get(ctx, prefix, key)
	if err != nil && !errors.Is(err, errValueDecode) {
		return err
	}
	if err != nil {
		obj.init.Logf("replacing the value of key %s: %v", key, err)
	}

	// If we're already in the correct state, then return early and *don't*
	// send any events at the very end... We can't use == since it panics on
	// a list or a map. What we couldn't decode is never the correct state,
	// even if we're removing it.
	if err == nil && reflect.DeepEqual(v, value) {
		return obj.syncPrefix(prefix) // retry any outstanding directory sync
	}

	// Mutate the disk first. Once the change is visible, we must also
	// publish it in memory, even if syncing the directory later fails.
	if value == nil { // remove/delete
		if err := valueRemove(ctx, prefix, key); err != nil {
			return err
		}
	} else {
		if err := valueWrite(ctx, prefix, key, value); err != nil {
			return err
		}
	}

	if value == nil { // remove/delete
		delete(obj.values, key)
	} else {
		obj.values[key] = value // store to in-memory map
	}
	obj.skipread[key] = struct{}{} // memory is correct, even if get failed
	obj.needsSync = true

	// We still notify on remove/delete!
	for ch, k := range obj.notify { // send notifications to any watchers...
		if k != key { // there might be more than one watcher per key
			continue
		}
		select {
		case ch <- struct{}{}: // must be async and not block forever
			// send

		default:
			// The notify chan is buffered (1) so if it's full then
			// a notification is already pending and dropping this
			// one coalesces them, which is exactly what we want.
		}
	}

	return obj.syncPrefix(prefix)
}

// syncPrefix makes visible changes to the value directory durable. The caller
// must hold the mutex.
func (obj *Value) syncPrefix(prefix string) error {
	if !obj.needsSync {
		return nil
	}
	if err := syncDir(prefix); err != nil {
		return err
	}
	obj.needsSync = false
	return nil
}

// ValueEdit atomically edits a value in our in-memory, key-value store that is
// backed by on-disk storage. The function gets the current value, or nil if it
// doesn't exist, and returns the new one, or nil to remove it, the same as with
// ValueSet. If the callback returns an error, nothing is changed, and we return
// that error. Directory sync errors have the same semantics as in ValueSet.
// This lets more than one writer share a key without losing each other's
// writes. The function runs once, while we hold the lock for every key, so it
// must be fast, and it must not call this API, which would deadlock. It must
// not modify the value it gets, since that's the one we've stored.
func (obj *Value) ValueEdit(ctx context.Context, key string, fn func(interface{}) (interface{}, error)) error {
	if err := valueCheckKey(key); err != nil {
		return err
	}
	prefix, err := obj.getPrefix()
	if err != nil {
		return err
	}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	v, err := obj.get(ctx, prefix, key)
	if err != nil {
		return err
	}
	value, err := fn(v)
	if err != nil {
		return err
	}
	return obj.set(ctx, prefix, key, value)
}

// ValueWatch watches a value from our in-memory, key-value store that is backed
// by on-disk storage. Conveniently, it never has to watch the on-disk storage,
// because after the initial startup which always sends a single startup event,
// it suffices to watch the in-memory store for events!
func (obj *Value) ValueWatch(ctx context.Context, key string) (chan struct{}, error) {
	if err := valueCheckKey(key); err != nil {
		return nil, err
	}
	// No need to look at the prefix on disk, because we can do all our
	// watches from memory!
	//prefix, err := obj.getPrefix()
	//if err != nil {
	//	return nil, err
	//}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	notifyCh := make(chan struct{}, 1) // so we can async send
	obj.notify[notifyCh] = key         // add (while within the mutex)
	notifyCh <- struct{}{}             // startup signal, send one!
	ch := make(chan struct{})
	go func() {
		defer func() { // cleanup
			obj.mutex.Lock()
			defer obj.mutex.Unlock()
			delete(obj.notify, notifyCh) // free memory (in mutex)
		}()
		for {
			select {
			case _, ok := <-notifyCh:
				if !ok {
					// programming error
					panic("unexpected channel closure")
				}
				// recv

			case <-ctx.Done():
				return // we exit
			}

			select {
			case ch <- struct{}{}:
				// send

			case <-ctx.Done():
				return // we exit
			}
		}
	}()

	return ch, nil
}

// getPrefix gets the prefix dir to use, or errors if it can't make one. It
// makes it on first use, and returns quickly from any future calls to it.
func (obj *Value) getPrefix() (string, error) {
	// NOTE: Moving this mutex to just below the first early return, would
	// be a benign race, but as it turns out, it's possible that a compiler
	// would see this behaviour as "undefined" and things might not work as
	// intended. It could perhaps be replaced with a sync/atomic primitive
	// if we wanted better performance here.
	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	if obj.prefixExists { // former race read
		return obj.prefix, nil
	}

	// MkdirAll instead of Mkdir because we have no idea if the parent
	// local/ directory was already made yet or not. (If at all.) If path is
	// already a directory, MkdirAll does nothing and returns nil. (Good!)
	// TODO: I hope MkdirAll is thread-safe on path creation in case another
	// future local API tries to make the base (parent) directory too!
	if err := mkdirAllSync(obj.prefix, 0750); err != nil { // so values last
		return "", err
	}
	obj.prefixExists = true // former race write

	return obj.prefix, nil
}

// valueCheckKey errors if a key isn't a file name in the value dir, eg: if it's
// ../foo, which would be a file outside of it.
func valueCheckKey(key string) error {
	if key == "" {
		return fmt.Errorf("key is empty")
	}
	if strings.Contains(key, "/") {
		return fmt.Errorf("key contains slash")
	}
	if key == "." || key == ".." {
		return fmt.Errorf("key is %s", key)
	}
	return nil
}

func valueRead(ctx context.Context, prefix, key string) (interface{}, error) {
	// TODO: implement ctx cancellation
	// TODO: replace with my path library
	if !strings.HasSuffix(prefix, "/") {
		return nil, fmt.Errorf("prefix is not a dir")
	}
	if !strings.HasPrefix(prefix, "/") {
		return nil, fmt.Errorf("prefix is not absolute")
	}
	p := fmt.Sprintf("%s%s", prefix, key)

	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil // not found
	}
	if err != nil {
		return nil, err
	}
	// file exists!
	s := string(b)
	s = strings.TrimSpace(s) // get rid of any newline

	value, err := util.B64ToValue(s)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errValueDecode, err)
	}
	return value, nil
}

func valueWrite(ctx context.Context, prefix, key string, value interface{}) error {
	// TODO: implement ctx cancellation
	// TODO: replace with my path library
	if !strings.HasSuffix(prefix, "/") {
		return fmt.Errorf("prefix is not a dir")
	}
	if !strings.HasPrefix(prefix, "/") {
		return fmt.Errorf("prefix is not absolute")
	}
	p := fmt.Sprintf("%s%s", prefix, key)

	s, err := util.ValueToB64(value)
	if err != nil {
		return err
	}
	s += "\n" // files end with a newline

	// We write a temporary file, and rename it into place, so that a crash
	// can't leave a partial value behind, which we couldn't decode.
	// TODO: Clean up any temporary file which a crash before the rename
	// left behind.
	return replaceFileAtomic(ctx, p, nil, []byte(s)) // made with 0600
}

func valueRemove(ctx context.Context, prefix, key string) error {
	// TODO: implement ctx cancellation
	// TODO: replace with my path library
	if !strings.HasSuffix(prefix, "/") {
		return fmt.Errorf("prefix is not a dir")
	}
	if !strings.HasPrefix(prefix, "/") {
		return fmt.Errorf("prefix is not absolute")
	}
	p := fmt.Sprintf("%s%s", prefix, key)

	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil // ignore not found errors
}

// VarDirInit are the init values that the VarDir API needs to work correctly.
type VarDirInit struct {
	Prefix string
	Debug  bool
	Logf   func(format string, v ...interface{})
}

// VarDirImpl is the implementation for the VarDir API's. The API's are the
// collection of public methods that exist on this struct.
type VarDirImpl struct {
	init         *VarDirInit
	mutex        *sync.Mutex
	prefix       string
	prefixExists bool // is it okay to use the prefix?
}

// Init runs some initialization code for the VarDir API.
func (obj *VarDirImpl) Init(init *VarDirInit) {
	obj.init = init
	obj.mutex = &sync.Mutex{}
	obj.prefix = fmt.Sprintf("%s/", path.Join(obj.init.Prefix, "vardir"))
}

// VarDir returns a directory rooted at the internal prefix. It must be inside
// of it, so eg: ../foo/ is an error.
func (obj *VarDirImpl) VarDir(ctx context.Context, reldir string) (string, error) {
	if strings.HasPrefix(reldir, "/") {
		return "", fmt.Errorf("path must be relative")
	}
	if !strings.HasSuffix(reldir, "/") {
		return "", fmt.Errorf("path must be a dir")
	}
	// NOTE: The above checks ensure we don't get either "" or "/" as input!

	prefix, err := obj.getPrefix()
	if err != nil {
		return "", err
	}

	result := fmt.Sprintf("%s/", path.Join(prefix, reldir))
	if !strings.HasPrefix(result, prefix) { // the join removed each ..
		return "", fmt.Errorf("path is outside of the prefix")
	}

	// TODO: Should we mkdir this?
	obj.mutex.Lock()
	defer obj.mutex.Unlock()
	if err := os.MkdirAll(result, 0750); err != nil {
		return "", err
	}

	return result, nil
}

// getPrefix gets the prefix dir to use, or errors if it can't make one. It
// makes it on first use, and returns quickly from any future calls to it.
func (obj *VarDirImpl) getPrefix() (string, error) {
	// NOTE: Moving this mutex to just below the first early return, would
	// be a benign race, but as it turns out, it's possible that a compiler
	// would see this behaviour as "undefined" and things might not work as
	// intended. It could perhaps be replaced with a sync/atomic primitive
	// if we wanted better performance here.
	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	if obj.prefixExists { // former race read
		return obj.prefix, nil
	}

	// MkdirAll instead of Mkdir because we have no idea if the parent
	// local/ directory was already made yet or not. (If at all.) If path is
	// already a directory, MkdirAll does nothing and returns nil. (Good!)
	// TODO: I hope MkdirAll is thread-safe on path creation in case another
	// future local API tries to make the base (parent) directory too!
	if err := os.MkdirAll(obj.prefix, 0750); err != nil {
		return "", err
	}
	obj.prefixExists = true // former race write

	return obj.prefix, nil
}

// PoolInit are the init values that the Pool API needs to work correctly.
type PoolInit struct {
	Prefix string
	Debug  bool
	Logf   func(format string, v ...interface{})
}

// PoolConfig configures how the Pool operates.
// XXX: These are not implemented yet.
type PoolConfig struct {
	// Expiry specifies that we expire old values that have not been read
	// for this many seconds. Zero disables this and they never expire.
	Expiry int64 // TODO: or time.Time ?

	// Random lets you allocate a random integer instead of sequential ones.
	Random bool

	// Max specifies the maximum integer to allocate.
	Max int
}

// PoolImpl is the implementation for the Pool API's. The API's are the
// collection of public methods that exist on this struct.
type PoolImpl struct {
	init         *PoolInit
	mutex        *sync.Mutex
	prefix       string
	prefixExists bool // is it okay to use the prefix?
}

// Init runs some initialization code for the Pool API.
func (obj *PoolImpl) Init(init *PoolInit) {
	obj.init = init
	obj.mutex = &sync.Mutex{}
	obj.prefix = fmt.Sprintf("%s/", path.Join(obj.init.Prefix, "pool"))
}

// Pool returns a unique integer from a pool of numbers. Within a given
// namespace, it returns the same integer for a given name. It is a simple
// mechanism to allocate numbers to different inputs when we don't have a
// hashing alternative. It does not allocate zero.
func (obj *PoolImpl) Pool(ctx context.Context, namespace, uid string, config *PoolConfig) (int, error) {
	if namespace == "" {
		return 0, fmt.Errorf("namespace is empty")
	}
	if strings.Contains(namespace, "/") {
		return 0, fmt.Errorf("namespace contains slash")
	}
	if namespace == "." || namespace == ".." { // or it's not a dir in prefix
		return 0, fmt.Errorf("namespace is %s", namespace)
	}
	if uid == "" {
		return 0, fmt.Errorf("uid is empty")
	}
	if strings.Contains(uid, "/") {
		return 0, fmt.Errorf("uid contains slash")
	}
	if uid == "." || uid == ".." { // or its file isn't in the namespace dir
		return 0, fmt.Errorf("uid is %s", uid)
	}

	prefix, err := obj.getPrefix()
	if err != nil {
		return 0, err
	}

	dir := fmt.Sprintf("%s/", path.Join(prefix, namespace))
	file := fmt.Sprintf("%s.uid", path.Join(dir, uid)) // file

	// TODO: Run clean up funcs here to get rid of any stale/expired values.
	// TODO: This will happen based on the future config options we build...

	obj.mutex.Lock()
	defer obj.mutex.Unlock()
	if err := mkdirAllSync(dir, 0750); err != nil { // so a new namespace lasts
		return 0, err
	}

	fn := func(p string) (int, error) {
		b, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			return 0, err // real error
		}
		if err != nil {
			return 0, nil // absent!
		}

		// File exists!
		d, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			// Someone put corrupt data in a uid file.
			return 0, err // real error
		}
		return d, nil // value already allocated!
	}

	d, err := fn(file)
	if err != nil {
		return 0, err // real error
	}
	if d != 0 {
		return d, nil // Value already allocated! We're done early.
	}

	// Not found, so find the max. (0 without error means not found!)

	files, err := os.ReadDir(dir) // ([]os.DirEntry, error)
	if err != nil {
		return 0, err // real error
	}

	m := 0
	for _, f := range files {
		if f.IsDir() {
			continue // unexpected!
		}
		// Skip anything else, eg: a temporary file which a crash left
		// behind while we wrote a uid file.
		if !strings.HasSuffix(f.Name(), ".uid") {
			continue
		}
		d, err := fn(path.Join(dir, f.Name()))
		if err != nil {
			return 0, err // real error
		}
		if d == 0 {
			// Must be someone deleting files without our mutex!
			return 0, fmt.Errorf("unexpected missing file")
		}

		m = max(m, d)
	}

	m++                                    // increment
	data := []byte(fmt.Sprintf("%d\n", m)) // it's polite to end with \n

	// We write a temporary file, and rename it into place, so that a crash
	// can't leave a partial uid file behind, which we couldn't read.
	// TODO: Clean up any temporary file which a crash before the rename
	// left behind.
	if err := writeFileAtomic(ctx, file, nil, data); err != nil { // 0600
		return 0, err
	}

	return m, nil
}

// getPrefix gets the prefix dir to use, or errors if it can't make one. It
// makes it on first use, and returns quickly from any future calls to it.
func (obj *PoolImpl) getPrefix() (string, error) {
	// NOTE: Moving this mutex to just below the first early return, would
	// be a benign race, but as it turns out, it's possible that a compiler
	// would see this behaviour as "undefined" and things might not work as
	// intended. It could perhaps be replaced with a sync/atomic primitive
	// if we wanted better performance here.
	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	if obj.prefixExists { // former race read
		return obj.prefix, nil
	}

	// MkdirAll instead of Mkdir because we have no idea if the parent
	// local/ directory was already made yet or not. (If at all.) If path is
	// already a directory, MkdirAll does nothing and returns nil. (Good!)
	// TODO: I hope MkdirAll is thread-safe on path creation in case another
	// future local API tries to make the base (parent) directory too!
	if err := mkdirAllSync(obj.prefix, 0750); err != nil { // so pools last
		return "", err
	}
	obj.prefixExists = true // former race write

	return obj.prefix, nil
}

// CancelInit are the init values that the Cancel API needs to work correctly.
type CancelInit struct {
	Cancel context.CancelCauseFunc
	//Prefix string
	//Debug  bool
	//Logf   func(format string, v ...interface{})
}

// CancelImpl is the implementation for the Cancel API. The API is the
// collection of public methods that exist on this struct.
type CancelImpl struct {
	init *CancelInit
}

// Init runs some initialization code for the Cancel API.
func (obj *CancelImpl) Init(init *CancelInit) {
	obj.init = init
}

// Exit causes a shutdown. Returns an error if something went wrong.
func (obj *CancelImpl) Exit(code int) error {
	// XXX: Do we need a mutex?
	//obj.mutex.Lock()
	//defer obj.mutex.Unlock()

	if code == 0 {
		obj.init.Cancel(nil)
		return nil
	}

	err := util.ExitCodeError{Code: code} // magic error!
	obj.init.Cancel(err)
	return nil
}

// HTTPPoolInit are the init values that the HTTP API needs to work correctly.
type HTTPPoolInit struct {
	Debug bool
	Logf  func(format string, v ...interface{})
}

// HTTPResponse is the response state that an http client resource publishes for
// a given uid, so that a corresponding http.response function can read it back.
type HTTPResponse struct {
	// Status is the most recent HTTP status code (eg: 200) for the named
	// resource. It is zero if nothing is known yet, and -1 if an
	// engine-level error happened (eg: a transport, disk, or validation
	// failure) rather than getting an HTTP status code.
	Status int

	// Path is the absolute path to the file holding the downloaded body. It
	// is empty if no valid body is currently available.
	Path string
}

// HTTPPool is the implementation for the HTTP API's. It is an in-memory,
// watchable registry that bridges http client resources (which publish their
// response status and output file locations) and http.response functions (which
// read and watch that data). It is intentionally not backed by disk, since the
// response state is only meaningful while the engine is running. The function
// engine starts before resources do, so an unknown uid simply reads back as the
// zero value, which is exactly the desired "nothing has happened yet" state.
type HTTPPool struct {
	init   *HTTPPoolInit
	mutex  *sync.Mutex
	values map[string]*HTTPResponse
	notify map[chan struct{}]string // one chan (unique ptr) for each watch
}

// Init runs some initialization code for the HTTP API.
func (obj *HTTPPool) Init(init *HTTPPoolInit) {
	obj.init = init
	obj.mutex = &sync.Mutex{}
	obj.values = make(map[string]*HTTPResponse)
	obj.notify = make(map[chan struct{}]string)
}

// HTTPSet publishes the response state for a given uid and notifies any
// watchers if it changed. It is called by the http:client resource. Passing the
// same values as already stored is a no-op that does not notify.
func (obj *HTTPPool) HTTPSet(ctx context.Context, uid string, status int, path string) error {
	if uid == "" {
		return fmt.Errorf("uid is empty")
	}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	// If we're already in the correct state, then return early and *don't*
	// send any events at the very end...
	if v, exists := obj.values[uid]; exists && v.Status == status && v.Path == path {
		return nil // already in the correct state
	}
	obj.values[uid] = &HTTPResponse{
		Status: status,
		Path:   path,
	}

	for ch, k := range obj.notify { // send notifications to any watchers...
		if k != uid { // there might be more than one watcher per uid
			continue
		}
		select {
		case ch <- struct{}{}: // must be async and not block forever
			// send

		default:
			// The notify chan is buffered (1) so if it's full then
			// a notification is already pending and dropping this
			// one coalesces them, which is exactly what we want.
		}
	}

	return nil
}

// HTTPGet reads the response state for a given uid. If nothing has been
// published yet, it returns an empty (zero-value) response and no error, since
// a zero status is exactly the "nothing has happened yet" state that consumers
// want to see. The returned value is a copy that is safe for the caller to use
// without holding our lock.
func (obj *HTTPPool) HTTPGet(ctx context.Context, uid string) (*HTTPResponse, error) {
	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	resp, exists := obj.values[uid]
	if !exists { // nothing published yet
		return &HTTPResponse{ // empty
			Status: 0,
			Path:   "",
		}, nil
	}
	return &HTTPResponse{ // return a copy
		Status: resp.Status,
		Path:   resp.Path,
	}, nil
}

// HTTPWatch watches the response state for a given uid. Like ValueWatch, it
// sends a single startup event and then one event for each subsequent change.
func (obj *HTTPPool) HTTPWatch(ctx context.Context, uid string) (chan struct{}, error) {
	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	notifyCh := make(chan struct{}, 1) // so we can async send
	obj.notify[notifyCh] = uid         // add (while within the mutex)
	notifyCh <- struct{}{}             // startup signal, send one!
	ch := make(chan struct{})
	go func() {
		defer func() { // cleanup
			obj.mutex.Lock()
			defer obj.mutex.Unlock()
			delete(obj.notify, notifyCh) // free memory (in mutex)
		}()
		for {
			select {
			case _, ok := <-notifyCh:
				if !ok {
					// programming error
					panic("unexpected channel closure")
				}
				// recv

			case <-ctx.Done():
				return // we exit
			}

			select {
			case ch <- struct{}{}:
				// send

			case <-ctx.Done():
				return // we exit
			}
		}
	}()

	return ch, nil
}

// BridgeInit are the init values that the Bridge API needs to work correctly.
type BridgeInit struct {
	Debug bool
	Logf  func(format string, v ...interface{})
}

// BridgeImpl is the implementation for the Bridge API's. The API's are the
// collection of public methods that exist on this struct. It is a generic,
// in-memory, watchable registry that bridges resources (which publish runtime
// data such as credentials or connection parameters) and functions (which read
// and watch that data). It is intentionally not backed by disk, both because
// the data is only meaningful while the publishing resource is running, and
// because it may contain secrets which should never be persisted. The function
// engine starts before resources do, so an unknown entry simply reads back as
// nil, which is the "nothing has been published yet" state that consumers
// should turn into their zero value.
//
// Since the uid within a namespace is commonly the user-controlled name of the
// publishing resource, every consumer of this API must pass in its own unique
// namespace to avoid collisions between different users of this bridge. The
// namespace is typically the resource kind that publishes into it, for example:
// "foo:endpoint". The namespace and uid are combined internally, and are never
// mixed up between different namespaces.
type BridgeImpl struct {
	init   *BridgeInit
	mutex  *sync.Mutex
	values map[string]interface{}
	notify map[chan struct{}]string // one chan (unique ptr) for each watch
}

// Init runs some initialization code for the Bridge API.
func (obj *BridgeImpl) Init(init *BridgeInit) {
	obj.init = init
	obj.mutex = &sync.Mutex{}
	obj.values = make(map[string]interface{})
	obj.notify = make(map[chan struct{}]string)
}

// BridgeSet publishes a value under a namespace and uid, and notifies any
// watchers if it changed. Passing a nil value unpublishes the entry, which also
// notifies. Setting the same value as already stored (as compared with
// reflect.DeepEqual) is a no-op that does not notify. Callers must treat a
// published value as immutable, and set a new one instead of modifying it.
func (obj *BridgeImpl) BridgeSet(ctx context.Context, namespace, uid string, value interface{}) error {
	key, err := bridgeKey(namespace, uid)
	if err != nil {
		return err
	}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	// If we're already in the correct state, then return early and *don't*
	// send any events at the very end...
	v, exists := obj.values[key]
	if !exists && value == nil {
		return nil // already in the correct state
	}
	if exists && reflect.DeepEqual(v, value) {
		return nil // already in the correct state
	}

	if value == nil { // remove/delete
		delete(obj.values, key)
	} else {
		obj.values[key] = value // store to in-memory map
	}

	// We still notify on remove/delete!
	for ch, k := range obj.notify { // send notifications to any watchers...
		if k != key { // there might be more than one watcher per key
			continue
		}
		select {
		case ch <- struct{}{}: // must be async and not block forever
			// send

		default:
			// The notify chan is buffered (1) so if it's full then
			// a notification is already pending and dropping this
			// one coalesces them, which is exactly what we want.
		}
	}

	return nil
}

// BridgeGet reads the value stored under a namespace and uid. If nothing has
// been published yet, it returns nil and no error, since that is exactly the
// "nothing has happened yet" state that consumers want to see. The caller must
// treat the returned value as read-only, since it is shared with the publisher
// and any other readers.
func (obj *BridgeImpl) BridgeGet(ctx context.Context, namespace, uid string) (interface{}, error) {
	key, err := bridgeKey(namespace, uid)
	if err != nil {
		return nil, err
	}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	return obj.values[key], nil // nil if it doesn't exist
}

// BridgeWatch watches the value stored under a namespace and uid. Like
// ValueWatch, it sends a single startup event, and then one event for each
// subsequent change, including unpublishing.
func (obj *BridgeImpl) BridgeWatch(ctx context.Context, namespace, uid string) (chan struct{}, error) {
	key, err := bridgeKey(namespace, uid)
	if err != nil {
		return nil, err
	}

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	notifyCh := make(chan struct{}, 1) // so we can async send
	obj.notify[notifyCh] = key         // add (while within the mutex)
	notifyCh <- struct{}{}             // startup signal, send one!
	ch := make(chan struct{})
	go func() {
		defer func() { // cleanup
			obj.mutex.Lock()
			defer obj.mutex.Unlock()
			delete(obj.notify, notifyCh) // free memory (in mutex)
		}()
		for {
			select {
			case _, ok := <-notifyCh:
				if !ok {
					// programming error
					panic("unexpected channel closure")
				}
				// recv

			case <-ctx.Done():
				return // we exit
			}

			select {
			case ch <- struct{}{}:
				// send

			case <-ctx.Done():
				return // we exit
			}
		}
	}()

	return ch, nil
}

// bridgeKey builds the internal key from a namespace and uid, and validates
// both. The separator can't appear in the namespace, so two different
// namespaces can never collide, even with malicious uid values.
func bridgeKey(namespace, uid string) (string, error) {
	if namespace == "" {
		return "", fmt.Errorf("namespace is empty")
	}
	if strings.Contains(namespace, "/") {
		return "", fmt.Errorf("namespace contains slash")
	}
	if uid == "" {
		return "", fmt.Errorf("uid is empty")
	}

	return namespace + "/" + uid, nil
}
