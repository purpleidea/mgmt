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

package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestWrite(t *testing.T) {
	tmpdir := fmt.Sprintf("%s/", t.TempDir()) // gets cleaned up at end, new dir for each call
	key := "test1"
	value := 42
	if err := valueWrite(context.Background(), tmpdir, key, value); err != nil {
		t.Errorf("error: %+v", err)
		return
	}

	if val, err := valueRead(context.Background(), tmpdir, key); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if !reflect.DeepEqual(value, val) {
		t.Errorf("error: not equal: %+v != %+v", val, value)
		//return
	}

	if err := valueRemove(context.Background(), tmpdir, key); err != nil {
		t.Errorf("error: %+v", err)
		//return
	}
}

// TestValueSetList checks that changing a list value doesn't panic, which it
// did when we compared the values with ==.
func TestValueSetList(t *testing.T) {
	ctx := context.Background()
	value := &Value{}
	value.Init(&ValueInit{
		Prefix: t.TempDir(),
		Logf:   t.Logf,
	})
	for _, val := range [][]string{{"a"}, {"b"}} {
		if err := value.ValueSet(ctx, "key", val); err != nil {
			t.Fatalf("func ValueSet: %v", err)
		}
	}
	if val, err := value.ValueGet(ctx, "key"); err != nil {
		t.Fatalf("func ValueGet: %v", err)
	} else if !reflect.DeepEqual(val, []string{"b"}) {
		t.Fatalf("got: %#v, expected: %#v", val, []string{"b"})
	}
}

// TestValueRestart checks that a value which is on disk from before a restart
// can be read more than once, and can be removed. It used to read back as nil
// after the first read, and removing it did nothing. A value which we can't
// decode must still be replaceable, since nothing else can fix it.
func TestValueRestart(t *testing.T) {
	ctx := context.Background()
	prefix := t.TempDir()
	restart := func() *Value {
		value := &Value{}
		value.Init(&ValueInit{
			Prefix: prefix,
			Logf:   t.Logf,
		})
		return value
	}

	if err := restart().ValueSet(ctx, "key", "stored"); err != nil {
		t.Fatalf("func ValueSet: %v", err)
	}

	value := restart()
	for i := 0; i < 2; i++ {
		if val, err := value.ValueGet(ctx, "key"); err != nil {
			t.Fatalf("func ValueGet: %v", err)
		} else if val != "stored" {
			t.Fatalf("read %d got: %#v, expected: stored", i, val)
		}
	}

	if err := restart().ValueSet(ctx, "key", nil); err != nil {
		t.Fatalf("func ValueSet: %v", err)
	}
	if val, err := restart().ValueGet(ctx, "key"); err != nil {
		t.Fatalf("func ValueGet: %v", err)
	} else if val != nil {
		t.Fatalf("got: %#v, expected: nil", val)
	}

	// A value which we can't decode can still be replaced, or removed.
	file := filepath.Join(prefix, "value", "key")
	for _, val := range []interface{}{"fixed", nil} {
		if err := os.WriteFile(file, []byte("corrupt\n"), 0600); err != nil {
			t.Fatalf("func WriteFile: %v", err)
		}
		if err := restart().ValueSet(ctx, "key", val); err != nil {
			t.Fatalf("func ValueSet: %v", err)
		}
		if v, err := restart().ValueGet(ctx, "key"); err != nil {
			t.Fatalf("func ValueGet: %v", err)
		} else if v != val {
			t.Fatalf("got: %#v, expected: %#v", v, val)
		}
	}
}

// TestValueDirSyncFailure checks that a visible mutation is published even when
// opening the directory to sync it fails.
func TestValueDirSyncFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open a directory without read permission")
	}
	tests := []struct {
		name string
		want interface{}
	}{
		{"replace", "new"},
		{"remove", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				value := &Value{}
				value.Init(&ValueInit{Prefix: t.TempDir(), Logf: t.Logf})
				const key = "key"
				if err := value.ValueSet(ctx, key, "old"); err != nil {
					t.Fatal(err)
				}
				ch, err := value.ValueWatch(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				<-ch // startup event
				// Search and write permit the mutation. Opening
				// the directory for sync still requires read
				// permission.
				if err := os.Chmod(value.prefix, 0300); err != nil { //nolint:gosec // G302: allow writes and search on the test directory
					t.Fatal(err)
				}
				defer os.Chmod(value.prefix, 0750) //nolint:gosec // G302: restore test directory access for cleanup
				if err := value.ValueSet(ctx, key, tc.want); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("set returned %v, want a directory permission error", err)
				}
				if got, err := valueRead(ctx, value.prefix, key); err != nil || got != tc.want {
					t.Fatalf("disk = %v, %v, want %v", got, err, tc.want)
				}
				if got, err := value.ValueGet(ctx, key); err != nil || got != tc.want {
					t.Errorf("cache = %v, %v, want %v", got, err, tc.want)
				}
				synctest.Wait()
				select {
				case <-ch:
				default:
					t.Error("watch did not report the visible change")
				}
				if err := value.ValueSet(ctx, key, tc.want); !errors.Is(err, os.ErrPermission) {
					t.Errorf("retry returned %v before directory access was restored", err)
				}
				if err := os.Chmod(value.prefix, 0750); err != nil { //nolint:gosec // G302: restore test directory access for the retry
					t.Fatal(err)
				}
				if err := value.ValueSet(ctx, key, tc.want); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				select {
				case <-ch:
					t.Error("sync retry reported another change")
				default:
				}
			})
		})
	}
}

// TestValueKeyOutside checks that a key can't reach a file outside of the value
// dir. It used to be able to write, or remove, any file that we could.
func TestValueKeyOutside(t *testing.T) {
	ctx := context.Background()
	prefix := t.TempDir()
	value := &Value{}
	value.Init(&ValueInit{
		Prefix: prefix,
		Logf:   t.Logf,
	})

	file := filepath.Join(prefix, "outside")
	if err := os.WriteFile(file, []byte("data\n"), 0600); err != nil {
		t.Fatalf("func WriteFile: %v", err)
	}
	if err := value.ValueSet(ctx, "../outside", nil); err == nil {
		t.Fatalf("func ValueSet: expected an error")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("func Stat: %v", err)
	}
}

// TestValueEdit checks that concurrent edits of one key don't lose any writes.
func TestValueEdit(t *testing.T) {
	ctx := context.Background()
	value := &Value{}
	value.Init(&ValueInit{
		Prefix: t.TempDir(),
		Logf:   t.Logf,
	})

	const count = 50
	wg := &sync.WaitGroup{}
	errs := make(chan error, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- value.ValueEdit(ctx, "key", func(v interface{}) (interface{}, error) {
				n, _ := v.(int) // nil is zero
				return n + 1, nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("func ValueEdit: %v", err)
		}
	}

	if val, err := value.ValueGet(ctx, "key"); err != nil {
		t.Fatalf("func ValueGet: %v", err)
	} else if val != count {
		t.Fatalf("got: %#v, expected: %d", val, count)
	}
}

// TestValueSetWatcherNotReading checks that ValueSet doesn't wait for a watcher
// which isn't reading its events. It used to, while it held the mutex for every
// key, so one slow watcher stalled every other caller. If that watcher was then
// cancelled, its cleanup waited for that same mutex, which was a deadlock.
func TestValueSetWatcherNotReading(t *testing.T) {
	value := &Value{}
	value.Init(&ValueInit{
		Prefix: t.TempDir(),
		Logf: func(format string, v ...interface{}) {
			t.Logf("value: "+format, v...)
		},
	})

	// timeout runs fn, and fails if it doesn't return in time.
	timeout := func(name string, fn func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- fn() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: blocked", name)
		}
	}
	set := func(val interface{}) {
		t.Helper()
		timeout("func ValueSet", func() error {
			return value.ValueSet(context.Background(), "key", val)
		})
	}
	get := func() interface{} {
		t.Helper()
		var val interface{}
		timeout("func ValueGet", func() error {
			var err error
			val, err = value.ValueGet(context.Background(), "key")
			return err
		})
		return val
	}
	recv := func(ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("no watch event")
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := value.ValueWatch(ctx, "key")
	if err != nil {
		t.Fatalf("func ValueWatch: %v", err)
	}

	// Nobody reads ch, so the watcher holds one event, and its buffer holds
	// the next one. The sets after that must coalesce, and not wait.
	for _, val := range []string{"a", "b", "c"} {
		set(val)
	}

	// An event is still pending, and after it we read the newest value.
	recv(ch)
	if val := get(); val != "c" {
		t.Fatalf("got: %v, expected: c", val)
	}

	// Once we've read what's pending, a new change still sends an event.
	for drained := false; !drained; {
		select {
		case <-ch:
		case <-time.After(100 * time.Millisecond):
			drained = true
		}
	}
	set("d")
	recv(ch)

	// Fill the watcher up again, and cancel it while it's stuck sending.
	// Its cleanup must not deadlock with the sets.
	set("e")
	set("f")
	cancel()
	set("g")
	if val := get(); val != "g" {
		t.Fatalf("got: %v, expected: g", val)
	}
}

// TestPoolTempFile checks that a temporary file, which a crash can leave behind
// while we write a uid file, doesn't break the pool.
func TestPoolTempFile(t *testing.T) {
	ctx := context.Background()
	prefix := t.TempDir()
	pool := &PoolImpl{}
	pool.Init(&PoolInit{
		Prefix: prefix,
		Logf:   t.Logf,
	})

	if d, err := pool.Pool(ctx, "ns", "a", nil); err != nil {
		t.Fatalf("func Pool: %v", err)
	} else if d != 1 {
		t.Fatalf("got: %d, expected: 1", d)
	}

	// An empty one, as if we crashed right after we made it.
	tmp := filepath.Join(prefix, "pool", "ns", ".b.uid.123456")
	if err := os.WriteFile(tmp, []byte{}, 0600); err != nil {
		t.Fatalf("func WriteFile: %v", err)
	}

	if d, err := pool.Pool(ctx, "ns", "b", nil); err != nil {
		t.Fatalf("func Pool: %v", err)
	} else if d != 2 {
		t.Fatalf("got: %d, expected: 2", d)
	}
}

func TestHTTPPool(t *testing.T) {
	ctx := context.Background()
	pool := &HTTPPool{}
	pool.Init(&HTTPPoolInit{
		Logf: func(format string, v ...interface{}) { t.Logf("pool: "+format, v...) },
	})

	// An unpublished uid reads back as an empty (zero-value) response. This
	// is what lets a function like http.response("bar") report a 0 status
	// code when only an unrelated http:client "foo" resource exists in the
	// graph.
	if resp, err := pool.HTTPGet(ctx, "bar"); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if resp == nil || resp.Status != 0 || resp.Path != "" {
		t.Errorf("expected empty response for unknown uid, got: %+v", resp)
		return
	}

	// Watch "foo" before anything is published. We should get one startup
	// event, and then one event for each subsequent change.
	ch, err := pool.HTTPWatch(ctx, "foo")
	if err != nil {
		t.Errorf("error: %+v", err)
		return
	}
	recv := func(want bool) {
		t.Helper()
		select {
		case _, ok := <-ch:
			if !ok {
				t.Errorf("watch channel closed unexpectedly")
				return
			}
			if !want {
				t.Errorf("got an unexpected watch event")
			}
		case <-time.After(time.Second):
			if want {
				t.Errorf("timeout waiting for watch event")
			}
		}
	}

	recv(true) // startup event

	// Publish a status and path for "foo" and confirm we can read it back.
	if err := pool.HTTPSet(ctx, "foo", 200, "/tmp/foo"); err != nil {
		t.Errorf("error: %+v", err)
		return
	}
	recv(true) // change event
	if resp, err := pool.HTTPGet(ctx, "foo"); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if resp == nil || resp.Status != 200 || resp.Path != "/tmp/foo" {
		t.Errorf("unexpected response: %+v", resp)
		return
	}

	// "bar" must still be unknown: publishing "foo" doesn't leak across.
	if resp, err := pool.HTTPGet(ctx, "bar"); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if resp == nil || resp.Status != 0 || resp.Path != "" {
		t.Errorf("expected empty response for unknown uid, got: %+v", resp)
		return
	}

	// Setting the same value again is a no-op that must not notify.
	if err := pool.HTTPSet(ctx, "foo", 200, "/tmp/foo"); err != nil {
		t.Errorf("error: %+v", err)
		return
	}
	recv(false) // no event expected
}

func TestBridge(t *testing.T) {
	ctx := context.Background()
	bridge := &BridgeImpl{}
	bridge.Init(&BridgeInit{
		Logf: func(format string, v ...interface{}) { t.Logf("bridge: "+format, v...) },
	})

	// An unpublished entry reads back as nil, which is the "nothing has
	// been published yet" state that consumers turn into a zero value.
	if val, err := bridge.BridgeGet(ctx, "ns", "foo"); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if val != nil {
		t.Errorf("expected nil for unknown entry, got: %+v", val)
		return
	}

	// An empty namespace or uid must error.
	if err := bridge.BridgeSet(ctx, "", "foo", 42); err == nil {
		t.Errorf("expected error for empty namespace")
		return
	}
	if err := bridge.BridgeSet(ctx, "ns", "", 42); err == nil {
		t.Errorf("expected error for empty uid")
		return
	}
	if err := bridge.BridgeSet(ctx, "n/s", "foo", 42); err == nil {
		t.Errorf("expected error for namespace with slash")
		return
	}

	// Watch before anything is published. We should get one startup event,
	// and then one event for each subsequent change.
	ch, err := bridge.BridgeWatch(ctx, "ns", "foo")
	if err != nil {
		t.Errorf("error: %+v", err)
		return
	}
	recv := func(want bool) {
		t.Helper()
		select {
		case _, ok := <-ch:
			if !ok {
				t.Errorf("watch channel closed unexpectedly")
				return
			}
			if !want {
				t.Errorf("got an unexpected watch event")
			}
		case <-time.After(time.Second):
			if want {
				t.Errorf("timeout waiting for watch event")
			}
		}
	}

	recv(true) // startup event

	if err := bridge.BridgeSet(ctx, "ns", "foo", 42); err != nil {
		t.Errorf("error: %+v", err)
		return
	}
	recv(true) // change event
	if val, err := bridge.BridgeGet(ctx, "ns", "foo"); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if !reflect.DeepEqual(val, 42) {
		t.Errorf("unexpected value: %+v", val)
		return
	}

	// The same uid in a different namespace must not collide. This matters
	// because the uid is commonly a user-controlled resource name.
	if val, err := bridge.BridgeGet(ctx, "other", "foo"); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if val != nil {
		t.Errorf("namespaces leaked, got: %+v", val)
		return
	}

	// Setting the same value again is a no-op that must not notify.
	if err := bridge.BridgeSet(ctx, "ns", "foo", 42); err != nil {
		t.Errorf("error: %+v", err)
		return
	}
	recv(false) // no event expected

	// Unpublishing notifies, and reads back as nil again.
	if err := bridge.BridgeSet(ctx, "ns", "foo", nil); err != nil {
		t.Errorf("error: %+v", err)
		return
	}
	recv(true) // change event
	if val, err := bridge.BridgeGet(ctx, "ns", "foo"); err != nil {
		t.Errorf("error: %+v", err)
		return
	} else if val != nil {
		t.Errorf("expected nil after unpublish, got: %+v", val)
		return
	}
}
