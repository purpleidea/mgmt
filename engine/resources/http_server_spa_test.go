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

package resources

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/resources/http_server_spa/api"
	"github.com/purpleidea/mgmt/engine/resources/http_server_spa/client"
	engineUtil "github.com/purpleidea/mgmt/engine/util"
)

// testSPA is an http:server with an http:server:spa in it, which is running.
type testSPA struct {
	addr string       // of the http:server
	url  string       // of the spa
	init *engine.Init // has the Local API of the stores
	stop func()       // stops it, and waits for its Watch to return
}

// newTestSPA starts an http:server at this address, with this spa in it, at
// /app/.
func newTestSPA(t *testing.T, address string, spa engine.GroupableRes) *testSPA {
	t.Helper()
	init := testJSONStoreInit(t)
	events := make(chan struct{}, 1)
	init.Event = func(ctx context.Context) error {
		select {
		case events <- struct{}{}:
		default:
		}
		return nil
	}
	init.Refresh = func() bool { return false }
	init.Send = func(interface{}) error { return nil }
	init.Recv = func() map[string]*engine.Send { return map[string]*engine.Send{} }

	spa.SetKind(httpServerSPAKind)
	spa.SetName("/app/")
	if err := spa.Validate(); err != nil {
		t.Fatalf("func Validate: %v", err)
	}
	server := &HTTPServerRes{
		Address: address,
	}
	server.SetKind(httpServerKind)
	server.SetName("server")
	if err := server.GroupCmp(spa); err != nil {
		t.Fatalf("func GroupCmp: %v", err)
	}
	server.SetGroup([]engine.GroupableRes{spa})
	if err := server.Init(init); err != nil {
		t.Fatalf("func Init: %v", err)
	}
	t.Cleanup(func() { _ = server.Cleanup() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- server.Watch(ctx)
	}()
	stopped := false
	stop := func() {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("func Watch didn't return")
		}
	}
	t.Cleanup(stop)

	select { // the server is listening once it sends its startup event
	case <-events:
	case err := <-done:
		t.Fatalf("func Watch exited before startup: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatalf("func Watch did not report startup")
	}

	addr := server.conn.Addr().String()
	return &testSPA{
		addr: addr,
		url:  fmt.Sprintf("http://%s/app/", addr),
		init: init,
		stop: stop,
	}
}

// testSPAEvent is one event from an events stream.
type testSPAEvent struct {
	name string
	data string
}

// testSPAEvents opens an events stream, and sends its events on the channel,
// which is closed when the stream ends.
func testSPAEvents(t *testing.T, url string) <-chan *testSPAEvent {
	t.Helper()
	resp, err := http.Get(url + "api/events")
	if err != nil {
		t.Fatalf("func Get: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		t.Fatalf("unexpected status: %d", resp.StatusCode)
	}

	ch := make(chan *testSPAEvent)
	quit := make(chan struct{})
	t.Cleanup(func() {
		close(quit)
		_ = resp.Body.Close()
	})
	go func() {
		defer close(ch)
		r := bufio.NewReader(resp.Body)
		event := &testSPAEvent{}
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSuffix(line, "\n")
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event.name = name
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				event.data = data
			}
			if line != "" || event.name == "" {
				continue
			}
			select {
			case ch <- event:
			case <-quit:
				return
			}
			event = &testSPAEvent{}
		}
	}()
	return ch
}

// testSPAWaitDoc reads events until one has this document of this store.
func testSPAWaitDoc(t *testing.T, events <-chan *testSPAEvent, store, doc string) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatalf("the events stream ended")
			}
			if event.name != api.EventDoc {
				continue
			}
			x := &api.Store{}
			if err := json.Unmarshal([]byte(event.data), x); err != nil {
				t.Fatalf("func Unmarshal: %v", err)
			}
			if x.Store == store && string(x.Doc) == doc {
				return
			}
		case <-timeout:
			t.Fatalf("store %s never had doc %s", store, doc)
		}
	}
}

// testSPAPatch sends an edit, and returns the status.
func testSPAPatch(t *testing.T, url, store, body string, header map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPatch, url+"api/stores/"+store, strings.NewReader(body))
	if err != nil {
		t.Fatalf("func NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", api.ContentType)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("func Do: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// TestHTTPServerSPAPatchBody checks that the entire body is validated before
// any edit is stored.
func TestHTTPServerSPAPatchBody(t *testing.T) {
	ts := newTestSPA(t, "127.0.0.1:0", &HTTPServerSPARes{
		Root: t.TempDir() + "/",
		Stores: map[string]string{
			"settings": "local:///settings",
		},
		Writable: []string{"settings"},
	})

	const edit = `{"ops":[{"op":"set","path":["name"],"value":"web"}]}`
	padding := strings.Repeat(" ", httpServerSPAMaxBytes-len(edit))
	tests := []struct {
		name string
		body string
		code int
	}{
		{"trailing data", edit + " invalid", http.StatusBadRequest},
		{"second value", edit + " {}", http.StatusBadRequest},
		{"oversized", edit + padding + " ", http.StatusRequestEntityTooLarge},
		{"oversized with second value", edit + " {}" + padding, http.StatusRequestEntityTooLarge},
		{"at limit", edit + padding, http.StatusOK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if code := testSPAPatch(t, ts.url, "settings", tc.body, nil); code != tc.code {
				t.Errorf("status = %d, want %d", code, tc.code)
			}
			value, err := ts.init.Local.ValueGet(context.Background(), "settings")
			if err != nil {
				t.Fatal(err)
			}
			if tc.code != http.StatusOK && value != nil {
				t.Errorf("rejected patch wrote %v", value)
			}
			if tc.code == http.StatusOK && value == nil {
				t.Error("accepted patch did not write")
			}
		})
	}
}

// TestHTTPServerSPAStores checks the store API from start to end, and that the
// events stream ends at the start of the drain, so it can't hold up the graph
// swap. There's no ShutdownTimeout, so the drain would wait for it forever.
func TestHTTPServerSPAStores(t *testing.T) {
	ts := newTestSPA(t, "127.0.0.1:0", &HTTPServerSPARes{
		Root: t.TempDir() + "/",
		Stores: map[string]string{
			"settings": "local:///settings",
			"status":   "local:///status",
		},
		Writable: []string{"settings"},
		Types: map[string]string{
			"settings": "struct{name str}",
		},
	})
	events := testSPAEvents(t, ts.url)
	testSPAWaitDoc(t, events, "status", `{}`) // the snapshot on connect

	set := func(value string) string {
		return fmt.Sprintf(`{"ops": [{"op": "set", "path": ["name"], "value": %s}]}`, value)
	}
	if code := testSPAPatch(t, ts.url, "settings", set(`"web"`), nil); code != http.StatusOK {
		t.Fatalf("patch got: %d", code)
	}
	testSPAWaitDoc(t, events, "settings", `{"name":"web"}`)

	if code := testSPAPatch(t, ts.url, "settings", set(`42`), nil); code != http.StatusBadRequest {
		t.Errorf("patch of the wrong type got: %d", code)
	}
	if code := testSPAPatch(t, ts.url, "status", set(`"web"`), nil); code != http.StatusForbidden {
		t.Errorf("patch of a read-only store got: %d", code)
	}
	cross := map[string]string{"Sec-Fetch-Site": "cross-site"}
	if code := testSPAPatch(t, ts.url, "settings", set(`"evil"`), cross); code != http.StatusForbidden {
		t.Errorf("cross-site patch got: %d", code)
	}

	// Someone else, eg: json:edit, changes a store.
	store, err := engineUtil.ParseJSONStore("local:///status")
	if err != nil {
		t.Fatalf("func ParseJSONStore: %v", err)
	}
	if err := store.Edit(context.Background(), ts.init, func(*string) (*string, error) {
		s := `{"ready": true}`
		return &s, nil
	}); err != nil {
		t.Fatalf("func Edit: %v", err)
	}
	testSPAWaitDoc(t, events, "status", `{"ready":true}`)

	ts.stop()
	select {
	case _, ok := <-events:
		if ok {
			t.Fatalf("got an event after the drain")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the events stream didn't end")
	}
}

// TestHTTPServerSPAHost checks that on a loopback address, only a request with
// a loopback Host is served, so that a DNS rebinding web page can't write.
func TestHTTPServerSPAHost(t *testing.T) {
	ts := newTestSPA(t, "127.0.0.1:0", &HTTPServerSPARes{
		Root: t.TempDir() + "/",
		Stores: map[string]string{
			"settings": "local:///settings",
		},
		Writable: []string{"settings"},
	})
	_, port, err := net.SplitHostPort(ts.addr)
	if err != nil {
		t.Fatalf("func SplitHostPort: %v", err)
	}

	tests := []struct {
		host string
		ok   bool
	}{
		{ts.addr, true},
		{"localhost:" + port, true},
		{"LocalHost.:" + port, true},
		{"app.localhost:" + port, true},
		{"127.0.0.2:" + port, true},
		{"[::1]:" + port, true},
		{"localhost", true},
		{"evil.example:" + port, false},
		{"evil.example", false},
		{"localhost.evil.example:" + port, false},
		{"127.0.0.1.evil.example:" + port, false},
	}
	body := `{"ops": [{"op": "set", "path": ["name"], "value": "evil"}]}`
	for _, tc := range tests {
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			req, err := http.NewRequest(method, ts.url+"api/stores/settings", strings.NewReader(body))
			if err != nil {
				t.Fatalf("func NewRequest: %v", err)
			}
			req.Host = tc.host
			req.Header.Set("Content-Type", api.ContentType)
			client := &http.Client{Timeout: 10 * time.Second}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("func Do: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if forbidden := resp.StatusCode == http.StatusForbidden; forbidden == tc.ok {
				t.Errorf("%s with host %s got: %d", method, tc.host, resp.StatusCode)
			}
		}
	}
}

// TestHTTPServerSPARedirect checks that our path without its slash redirects to
// it with the slash, and that a longer path that starts with it isn't ours.
func TestHTTPServerSPARedirect(t *testing.T) {
	ts := newTestSPA(t, "127.0.0.1:0", &HTTPServerSPARes{
		Root: t.TempDir() + "/",
	})
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // don't follow it
		},
	}

	tests := []struct {
		path     string
		code     int
		location string
	}{
		{"/app", http.StatusMovedPermanently, "/app/"},
		{"/app?x=1&y=2", http.StatusMovedPermanently, "/app/?x=1&y=2"},
		{"/apple", http.StatusNotFound, ""},
	}
	for _, tc := range tests {
		resp, err := client.Get("http://" + ts.addr + tc.path)
		if err != nil {
			t.Fatalf("func Get: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Errorf("%s got: %d", tc.path, resp.StatusCode)
		}
		if location := resp.Header.Get("Location"); location != tc.location {
			t.Errorf("%s redirected to: %q", tc.path, location)
		}
	}
}

func TestHTTPServerSPARedirectPath(t *testing.T) {
	root := t.TempDir() + "/"
	spa := &HTTPServerSPARes{Path: "//app/", Root: root}
	if err := spa.Validate(); err == nil {
		t.Error("accepted a path with two leading slashes")
	}

	ts := newTestSPA(t, "127.0.0.1:0", &HTTPServerSPARes{
		Path: "/app?settings/",
		Root: root,
	})
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get("http://" + ts.addr + "/app%3Fsettings?tab=general%20settings")
	if err != nil {
		t.Fatalf("func Get: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("unexpected status: %d", resp.StatusCode)
	}
	if location := resp.Header.Get("Location"); location != "/app%3Fsettings/?tab=general%20settings" {
		t.Errorf("unexpected Location: %q", location)
	}
}

// testStalledSPA wraps one event stream with a writer that stalls on a
// document.
type testStalledSPA struct {
	*HTTPServerSPARes
	writing chan struct{}
	expired chan struct{}
}

func (obj *testStalledSPA) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.RawQuery == "stalled" {
		w = &testSPAStalledWriter{ResponseWriter: w, spa: obj, ctx: req.Context()}
	}
	obj.HTTPServerSPARes.ServeHTTP(w, req)
}

type testSPAStalledWriter struct {
	http.ResponseWriter
	spa *testStalledSPA
	ctx context.Context
}

func (obj *testSPAStalledWriter) Unwrap() http.ResponseWriter {
	return obj.ResponseWriter
}

func (obj *testSPAStalledWriter) Write(p []byte) (int, error) {
	if !bytes.HasPrefix(p, []byte("event: "+api.EventDoc+"\n")) {
		return obj.ResponseWriter.Write(p)
	}
	close(obj.spa.writing)
	select {
	case <-obj.spa.expired:
		return 0, os.ErrDeadlineExceeded
	case <-obj.ctx.Done(): // release the handler if the test fails early
		return 0, obj.ctx.Err()
	}
}

func (obj *testSPAStalledWriter) SetWriteDeadline(deadline time.Time) error {
	if !deadline.IsZero() && !deadline.After(time.Now()) {
		close(obj.spa.expired)
	}
	return nil
}

// TestHTTPServerSPAStalledClient checks that a blocked document write doesn't
// delay a patch or another events client, and that draining interrupts it.
func TestHTTPServerSPAStalledClient(t *testing.T) {
	spa := &testStalledSPA{
		HTTPServerSPARes: &HTTPServerSPARes{
			Root: t.TempDir() + "/",
			Stores: map[string]string{
				"settings": "local:///settings",
			},
			Writable: []string{"settings"},
		},
		writing: make(chan struct{}),
		expired: make(chan struct{}),
	}
	ts := newTestSPA(t, "127.0.0.1:0", spa)
	c := &http.Client{
		Transport: &http.Transport{ResponseHeaderTimeout: 10 * time.Second},
	}
	defer c.CloseIdleConnections()
	resp, err := c.Get(ts.url + "api/events?stalled")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events got status %d", resp.StatusCode)
	}
	select {
	case <-spa.writing:
	case <-time.After(10 * time.Second):
		t.Fatal("the stalled handler did not write a document")
	}

	events := testSPAEvents(t, ts.url)
	testSPAWaitDoc(t, events, "settings", `{}`)

	body := `{"ops": [{"op": "set", "path": ["mode"], "value": "ready"}]}`
	if code := testSPAPatch(t, ts.url, "settings", body, nil); code != http.StatusOK {
		t.Fatalf("patch got status %d", code)
	}
	testSPAWaitDoc(t, events, "settings", `{"mode":"ready"}`)

	ts.stop()
	select {
	case <-spa.expired:
	default:
		t.Error("the drain did not expire the stalled writer's deadline")
	}
}

// TestHTTPServerSPAClient checks the client, and that its Watch reconnects to
// the next server, eg: after a graph swap.
func TestHTTPServerSPAClient(t *testing.T) {
	spa := func() *HTTPServerSPARes {
		return &HTTPServerSPARes{
			Root: t.TempDir() + "/",
			Stores: map[string]string{
				"settings": "local:///settings",
			},
			Writable: []string{"settings"},
		}
	}
	ts := newTestSPA(t, "127.0.0.1:0", spa())
	c, err := client.New(ts.url + "api/")
	if err != nil {
		t.Fatalf("func New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := c.Watch(ctx)

	// next returns the next event which isn't a connection error.
	next := func() *client.Event {
		t.Helper()
		for {
			select {
			case event, ok := <-events:
				if !ok {
					t.Fatalf("func Watch ended")
				}
				if event.Err == nil {
					return event
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no event from func Watch")
			}
		}
	}
	hello := next().Hello
	if hello == nil {
		t.Fatalf("the first event isn't a hello")
	}
	if store := next().Store; store == nil || string(store.Doc) != `{}` {
		t.Fatalf("unexpected first store: %+v", store)
	}

	op, err := client.Set("web", "name")
	if err != nil {
		t.Fatalf("func Set: %v", err)
	}
	doc, err := c.Edit(ctx, "settings", op)
	if err != nil {
		t.Fatalf("func Edit: %v", err)
	}
	if string(doc.Doc) != `{"name":"web"}` {
		t.Fatalf("unexpected written doc: %s", doc.Doc)
	}
	if store := next().Store; store == nil || store.Rev != doc.Rev {
		t.Fatalf("unexpected changed store: %+v", store)
	}

	ts.stop()
	newTestSPA(t, ts.addr, spa()) // the next server, at the same address
	if again := next().Hello; again == nil || again.Instance == hello.Instance {
		t.Fatalf("func Watch didn't reconnect to the next server: %+v", again)
	}
}

// testWasm returns a tiny wasm, which imports these functions from gojs.
func testWasm(names ...string) []byte {
	section := &bytes.Buffer{}
	section.WriteByte(testWasmSize(len(names)))
	for _, name := range names {
		section.WriteByte(testWasmSize(len(httpServerSPAWasmModule)))
		section.WriteString(httpServerSPAWasmModule)
		section.WriteByte(testWasmSize(len(name)))
		section.WriteString(name)
		section.WriteByte(0) // a function
		section.WriteByte(0) // of type zero
	}
	b := []byte("\x00asm\x01\x00\x00\x00")
	b = append(b, 2, testWasmSize(section.Len())) // the import section
	return append(b, section.Bytes()...)
}

// testWasmSize returns a small size as the one byte that wasm stores it in.
func testWasmSize(n int) byte {
	if n < 0 || n > 0x7f {
		panic("the size doesn't fit in one byte")
	}
	return byte(n)
}

// TestHTTPServerSPACheckWasm checks that we only serve a wasm that has what it
// needs from our wasm_exec.js.
func TestHTTPServerSPACheckWasm(t *testing.T) {
	dir := t.TempDir()
	tests := map[string][]byte{
		"good.wasm":    testWasm("runtime.wasmExit", "syscall/js.valueGet"),
		"missing.wasm": testWasm("runtime.wasmExit", "runtime.notInWasmExec"),
		"builtin.wasm": httpServerUIMainWasmData, // empty if it wasn't built
	}
	for name, data := range tests {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatalf("func WriteFile: %v", err)
		}
	}

	if err := httpServerSPACheckWasm(filepath.Join(dir, "good.wasm")); err != nil {
		t.Errorf("good wasm: %v", err)
	}
	if err := httpServerSPACheckWasm(filepath.Join(dir, "missing.wasm")); err == nil {
		t.Errorf("a wasm with a missing import passed")
	}
	if len(httpServerUIMainWasmData) > 0 {
		if err := httpServerSPACheckWasm(filepath.Join(dir, "builtin.wasm")); err != nil {
			t.Errorf("the builtin wasm: %v", err)
		}
	}
}

// TestHTTPServerSPAGzipRoot checks that gzip fallbacks respect the static root.
func TestHTTPServerSPAGzipRoot(t *testing.T) {
	root := t.TempDir()
	const plain = "plain test asset"
	const compressed = "compressed test asset"
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := io.WriteString(zw, compressed); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "asset.js.gz")
	if err := os.WriteFile(outside, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "asset.js.gz")
	if err := os.WriteFile(inside, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	ts := newTestSPA(t, "127.0.0.1:0", &HTTPServerSPARes{Root: root + "/"})
	c := &http.Client{Timeout: 10 * time.Second}
	defer c.CloseIdleConnections()

	tests := []struct {
		name     string
		sidecar  string
		encoding string
		body     string
	}{
		{"inside", filepath.Base(inside), "gzip", compressed},
		{"outside", outside, "", plain},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name := tc.name + ".js"
			file := filepath.Join(root, name)
			if err := os.WriteFile(file, []byte(plain), 0600); err != nil {
				t.Fatal(err)
			}
			older := time.Unix(1, 0)
			if err := os.Chtimes(file, older, older); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.sidecar, file+".gz"); err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequest(http.MethodGet, ts.url+name, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept-Encoding", "gzip")
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("unexpected status: %d", resp.StatusCode)
			}
			if encoding := resp.Header.Get("Content-Encoding"); encoding != tc.encoding {
				t.Fatalf("bad Content-Encoding = %q, want %q", encoding, tc.encoding)
			}
			body := io.Reader(resp.Body)
			if tc.encoding == "gzip" {
				zr, err := gzip.NewReader(body)
				if err != nil {
					t.Fatal(err)
				}
				defer zr.Close()
				body = zr
			}
			got, err := io.ReadAll(body)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.body {
				t.Errorf("body = %q, want %q", got, tc.body)
			}
		})
	}
}
