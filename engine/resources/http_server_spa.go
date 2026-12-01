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

package resources

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed" // embed data with go:embed
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/purpleidea/mgmt/engine"
	"github.com/purpleidea/mgmt/engine/resources/http_server_spa/api"
	"github.com/purpleidea/mgmt/engine/traits"
	engineUtil "github.com/purpleidea/mgmt/engine/util"
	"github.com/purpleidea/mgmt/lang/types"
	jsonUtil "github.com/purpleidea/mgmt/lang/types/json"
	"github.com/purpleidea/mgmt/util"
	"github.com/purpleidea/mgmt/util/errwrap"
)

const (
	httpServerSPAKind = httpServerKind + ":spa"

	// httpServerSPAMaxBytes is the largest request body that we read.
	httpServerSPAMaxBytes = 1024 * 1024 // 1 MiB

	// httpServerSPAPing is how often an events stream sends a ping, so that
	// a proxy doesn't close it when it's idle, and so that we notice when a
	// client is gone.
	httpServerSPAPing = 15 * time.Second

	// httpServerSPAWriteTimeout is how long each write to an events stream
	// can take, before we cut that client.
	httpServerSPAWriteTimeout = 30 * time.Second

	// httpServerSPARetry is how many milliseconds an events stream client
	// should wait before it reconnects.
	httpServerSPARetry = 1000

	// httpServerSPAIndex is the page of the webui.
	httpServerSPAIndex = "index.html"

	// httpServerSPAWasm is where we serve the wasm in wasm mode.
	httpServerSPAWasm = "main.wasm"

	// httpServerSPAWasmExec is where we serve wasm_exec.js in wasm mode.
	httpServerSPAWasmExec = "wasm_exec.js"

	// httpServerSPAWasmModule is the module that a golang js/wasm program
	// imports everything from.
	httpServerSPAWasmModule = "gojs"
)

var (
	//go:embed http_server_spa/index.html.tmpl
	httpServerSPAIndexTmplData string

	// httpServerSPAIndexTmpl is the index.html that we generate in wasm
	// mode.
	httpServerSPAIndexTmpl = template.Must(template.New(httpServerSPAIndex).Option("missingkey=error").Parse(httpServerSPAIndexTmplData))

	// httpServerSPAStoreName is what the name of a store can be, since it's
	// in the API paths.
	httpServerSPAStoreName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

	// httpServerSPAWasmExecImports are the functions which our wasm_exec.js
	// provides to a golang js/wasm program. It's the same wasm_exec.js that
	// http:server:ui serves, which comes from the golang that built mgmt.
	httpServerSPAWasmExecImports = httpServerSPAJSImports(httpServerUIWasmExecData)
)

func init() {
	engine.RegisterResource(httpServerSPAKind, func() engine.Res { return &HTTPServerSPARes{} })
}

var _ HTTPServerGroupableRes = &HTTPServerSPARes{} // compile time check

// HTTPServerSPARes is a single-page web app (a webui) that exists within an
// http server. The name is used as its path, unless the path field is
// specified, and in that case it is used instead. It autogroups at runtime with
// an existing http server resource, and serves two things at that path: the
// webui itself, and the API that it uses to read and write some JSON documents
// in mgmt, which we call stores. A third party can build the webui, and it only
// needs this one resource to be used from mcl, no matter how many controls it
// has.
//
// The webui is either a single golang js/wasm program (the Wasm field), and we
// generate the index.html that runs it, or a whole dir (the Root field), which
// we serve as is. A file can have a gzipped copy next to it, eg: main.wasm.gz
// next to main.wasm, which we serve instead to a client that accepts it, unless
// it's older. Every file is served with Cache-Control: no-cache, so a rebuilt
// webui is loaded the next time. A request for the path without its slash, eg:
// /myapp, is redirected to /myapp/.
//
// Each store is a JSON document in a file, in etcd, or in the Local Value API,
// the same as the json:edit resource uses. The mcl code reads a store with
// world.getval, os.readfile or value.get_str, and encoding.decode_json_flexible
// and it writes one with json:edit. The webui can read every store, and it can
// only write the ones which are listed in Writable. A store can have an mcl
// type, so that the webui can't write anything that the mcl code can't read.
//
// The API is at api/ under the path, or eg: at api/v1/ if APIVersion is "v1".
// See the http_server_spa/api package for what's in it. Its writes are atomic,
// so they never lose a concurrent change by someone else, eg: by json:edit, or
// by this resource on another host for an etcd store. A write is only answered
// with a 200 once it's stored. Its events stream sends the current document of
// each store on connect, and then each store again whenever it changes. A slow
// client only ever gets the newest document, and it never delays any other
// client or the writes. The stream ends when the http server stops, eg: on a
// graph swap, so the client must reconnect, and then it gets every document
// again. A browser request from another website can't write anything, and on a
// loopback address, a request must have a loopback Host too, eg: localhost, so
// that a web page can't reach us with a name that resolves to one. But there is
// no auth, so anyone who can reach this can read every store, and write the
// writable ones.
type HTTPServerSPARes struct {
	traits.Base      // add the base methods without re-implementation
	traits.Edgeable  // XXX: add autoedge support
	traits.Groupable // can be grouped into HTTPServerRes

	init *engine.Init

	// Server is the name of the http server resource to group this into. If
	// it is omitted, and there is only a single http resource, then it will
	// be grouped into it automatically. If there is more than one main http
	// resource being used, then the grouping behaviour is *undefined* when
	// this is not specified, and it is not recommended to leave this blank!
	Server string `lang:"server" yaml:"server"`

	// Path is the path that this is served under. It must start and end
	// with a slash. If it is empty, then the name is used instead.
	Path string `lang:"path" yaml:"path"`

	// Root is the absolute path of a dir, which has the whole webui in it,
	// including its index.html. We serve it as it is. Use this for a webui
	// that the Wasm field can't do, eg: one with its own wasm_exec.js, or
	// which isn't golang. Nothing under api/ is served from it. Use either
	// this or Wasm.
	Root string `lang:"root" yaml:"root"`

	// Wasm is the absolute path of a golang js/wasm program, which is the
	// whole webui. We generate an index.html that runs it, and serve the
	// wasm_exec.js that it needs. That comes from the golang that built
	// mgmt, so the program must be built with the same one. We check that
	// it only needs what our wasm_exec.js has. The page has an empty body,
	// which the program fills in. Use either this or Root. To embed a
	// webui, copy the wasm out of the mgmt binary with the embedded.file
	// function, eg: `embedded.file("embedded/myapp", "/main.wasm")`, which
	// returns its path.
	Wasm string `lang:"wasm" yaml:"wasm"`

	// Title is the title of the index.html that we generate with Wasm.
	Title string `lang:"title" yaml:"title"`

	// Head is some html to put in the head of the index.html that we
	// generate with Wasm. This string allows html, so choose carefully!
	Head string `lang:"head" yaml:"head"`

	// Stores are the documents that the webui can read, by their names. A
	// name may only have letters, digits, underscores and dashes in it.
	// Each one is a store handle, the same as the json:edit resource takes,
	// eg: etcd:///myapp/settings, local:///myapp-settings, or
	// /var/lib/myapp/settings.json.
	Stores map[string]string `lang:"stores" yaml:"stores"`

	// Writable are the names of the stores that the webui can also write.
	// The others are read-only.
	Writable []string `lang:"writable" yaml:"writable"`

	// Types are the mcl types of some of the stores, by their names, eg:
	// "struct{name str; replicas int}". A write to one of these must leave
	// the document as something that decode_json_flexible can read as that
	// type, so a field may be missing, or extra, but not of the wrong type.
	// The type must be a struct, or a map with str keys.
	Types map[string]string `lang:"types" yaml:"types"`

	// APIVersion is put in the path of the API if it's set, eg: "v1" serves
	// it at api/v1/ instead of at api/. It only changes the path, since we
	// only ever serve the current API.
	APIVersion string `lang:"api_version" yaml:"api_version"`

	stores      map[string]*httpServerSPAStore
	instance    string
	index       []byte // the generated index.html in wasm mode
	crossOrigin *http.CrossOriginProtection

	mutex   *sync.Mutex           // guards the fields below
	ready   bool                  // Watch has read every store
	docs    map[string]*api.Store // the newest document of each store
	changed chan struct{}         // closed and replaced on every change
}

// Default returns some sensible defaults for this resource.
func (obj *HTTPServerSPARes) Default() engine.Res {
	return &HTTPServerSPARes{}
}

// getPath returns the actual path we respond to. When Path is not specified, we
// use the Name.
func (obj *HTTPServerSPARes) getPath() string {
	if obj.Path != "" {
		return obj.Path
	}
	return obj.Name()
}

// apiBase returns the path of the API, relative to our path.
func (obj *HTTPServerSPARes) apiBase() string {
	if obj.APIVersion != "" {
		return "api/" + obj.APIVersion + "/"
	}
	return "api/"
}

// ParentName is used to limit which resources autogroup into this one. If it's
// empty then it's ignored, otherwise it must match the Name of the parent to
// get grouped.
func (obj *HTTPServerSPARes) ParentName() string {
	return obj.Server
}

// Validate checks if the resource data structure was populated correctly.
func (obj *HTTPServerSPARes) Validate() error {
	p := obj.getPath()
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("the path must be absolute")
	}
	if strings.HasPrefix(p, "//") {
		return fmt.Errorf("the path must start with a single slash")
	}
	if !strings.HasSuffix(p, "/") {
		return fmt.Errorf("the path must end with a slash")
	}

	if (obj.Root == "") == (obj.Wasm == "") {
		return fmt.Errorf("exactly one of root or wasm must be set")
	}
	if obj.Root != "" && (!strings.HasPrefix(obj.Root, "/") || !strings.HasSuffix(obj.Root, "/")) {
		return fmt.Errorf("the root must be the absolute path of a dir")
	}
	if obj.Wasm != "" && (!strings.HasPrefix(obj.Wasm, "/") || strings.HasSuffix(obj.Wasm, "/")) {
		return fmt.Errorf("the wasm must be the absolute path of a file")
	}
	if obj.Wasm == "" && (obj.Title != "" || obj.Head != "") {
		return fmt.Errorf("the title and head are only used with wasm")
	}

	for name, handle := range obj.Stores {
		if !httpServerSPAStoreName.MatchString(name) {
			return fmt.Errorf("invalid store name: %q", name)
		}
		if _, err := engineUtil.ParseJSONStore(handle); err != nil {
			return errwrap.Wrapf(err, "invalid store %s", name)
		}
	}
	writable := make(map[string]struct{})
	for _, name := range obj.Writable {
		if _, exists := obj.Stores[name]; !exists {
			return fmt.Errorf("writable store %s doesn't exist", name)
		}
		if _, exists := writable[name]; exists {
			return fmt.Errorf("duplicate writable store: %s", name)
		}
		writable[name] = struct{}{}
	}
	for name, s := range obj.Types {
		if _, exists := obj.Stores[name]; !exists {
			return fmt.Errorf("the store %s of a type doesn't exist", name)
		}
		if _, err := httpServerSPAType(s); err != nil {
			return errwrap.Wrapf(err, "invalid type of store %s", name)
		}
	}

	if v := obj.APIVersion; strings.Contains(v, "/") || v == "." || v == ".." {
		return fmt.Errorf("the api version must be one path segment")
	}

	return nil
}

// Init runs some startup code for this resource.
func (obj *HTTPServerSPARes) Init(init *engine.Init) error {
	obj.init = init // save for later

	writable := make(map[string]struct{})
	for _, name := range obj.Writable {
		writable[name] = struct{}{}
	}
	obj.stores = make(map[string]*httpServerSPAStore)
	for name, handle := range obj.Stores {
		store, err := engineUtil.ParseJSONStore(handle)
		if err != nil {
			return err
		}
		s := &httpServerSPAStore{
			name:  name,
			store: store,
			info: &api.StoreInfo{
				Mode: api.ModeRead,
			},
		}
		if _, exists := writable[name]; exists {
			s.info.Mode = api.ModeReadWrite
		}
		if t, exists := obj.Types[name]; exists {
			if s.typ, err = httpServerSPAType(t); err != nil {
				return err
			}
			s.info.Type = t
		}
		obj.stores[name] = s
	}

	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	obj.instance = hex.EncodeToString(b)

	if obj.Wasm != "" {
		buf := &bytes.Buffer{}
		if err := httpServerSPAIndexTmpl.Execute(buf, map[string]interface{}{
			"meta":  api.MetaName,
			"api":   obj.apiBase(), // relative to the page
			"title": obj.Title,
			//nolint:gosec // G203: Head is operator-configured raw HTML, not attacker input
			"head": template.HTML(obj.Head),
		}); err != nil {
			return errwrap.Wrapf(err, "could not generate the %s", httpServerSPAIndex)
		}
		obj.index = buf.Bytes()
	}

	obj.crossOrigin = http.NewCrossOriginProtection()
	obj.mutex = &sync.Mutex{}
	obj.docs = make(map[string]*api.Store)
	obj.changed = make(chan struct{})

	return nil
}

// Cleanup is run by the engine to clean up after the resource is done. The
// stores are kept.
func (obj *HTTPServerSPARes) Cleanup() error {
	return nil
}

// Watch is the primary listener for this resource and it outputs events. It
// watches every store, and keeps the newest document of each one for the API.
// It only sends its startup event once it has read every store, so the API has
// them all before the http server takes its first request. A change to a store
// doesn't send an event, since we have nothing to apply.
func (obj *HTTPServerSPARes) Watch(ctx context.Context) error {
	wg := &sync.WaitGroup{}
	defer wg.Wait() // runs after the cancel below

	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops the store watches

	// A Watch which runs again must read every store again first.
	defer func() {
		obj.mutex.Lock()
		obj.ready = false
		obj.mutex.Unlock()
	}()

	// These are big enough that a send never blocks, since each store watch
	// only sends once to each of them.
	errs := make(chan error, len(obj.stores))
	started := make(chan struct{}, len(obj.stores))

	for _, s := range obj.stores {
		init := obj.init.Copy()
		first := true // only used by the goroutine of this store
		init.Event = func(ctx context.Context) error {
			if err := obj.refresh(ctx, s); err != nil {
				return err
			}
			if first {
				first = false
				started <- struct{}{}
			}
			return nil
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.store.Watch(ctx, init)
			if err == nil {
				err = fmt.Errorf("the watch of store %s exited", s.name)
			}
			errs <- err
		}()
	}

	for range obj.stores {
		select {
		case <-started:
		case err := <-errs:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	obj.mutex.Lock()
	obj.ready = true
	obj.mutex.Unlock()

	if err := obj.init.Event(ctx); err != nil {
		return err
	}

	select {
	case err := <-errs:
		if ctx.Err() != nil {
			return ctx.Err() // we're shutting down
		}
		return err

	case <-ctx.Done(): // closed by the engine to signal shutdown
		return ctx.Err()
	}
}

// refresh reads a store, and if it changed, it keeps the new document and wakes
// up the events streams.
func (obj *HTTPServerSPARes) refresh(ctx context.Context, s *httpServerSPAStore) error {
	value, err := s.store.Get(ctx, obj.init)
	if err != nil {
		return errwrap.Wrapf(err, "could not read store %s", s.name)
	}
	doc := httpServerSPADoc(s.name, value)

	obj.mutex.Lock()
	defer obj.mutex.Unlock()

	if old, exists := obj.docs[s.name]; exists && old.Rev == doc.Rev {
		return nil // nothing changed
	}
	if doc.Error != "" {
		obj.init.Logf("store %s: %s", s.name, doc.Error)
	}
	obj.docs[s.name] = doc
	close(obj.changed)
	obj.changed = make(chan struct{})
	return nil
}

// CheckApply checks that the webui is there. In wasm mode, that's also a check
// that the program only needs what our wasm_exec.js has. It has nothing to
// apply, since the stores are changed as the requests come in.
func (obj *HTTPServerSPARes) CheckApply(ctx context.Context, apply bool) (bool, error) {
	if obj.Wasm != "" {
		if err := httpServerSPACheckWasm(obj.Wasm); err != nil {
			return false, err
		}
	}
	if obj.Root != "" {
		info, err := os.Stat(obj.Root)
		if err != nil {
			return false, errwrap.Wrapf(err, "can't stat the root")
		}
		if !info.IsDir() {
			return false, fmt.Errorf("the root is not a dir")
		}
	}
	return true, nil
}

// Cmp compares two resources and returns an error if they are not equivalent.
func (obj *HTTPServerSPARes) Cmp(r engine.Res) error {
	// we can only compare HTTPServerSPARes to others of the same kind
	res, ok := r.(*HTTPServerSPARes)
	if !ok {
		return fmt.Errorf("res is not the same kind")
	}

	if obj.Server != res.Server {
		return fmt.Errorf("the Server field differs")
	}
	if obj.Path != res.Path {
		return fmt.Errorf("the Path differs")
	}
	if obj.Root != res.Root {
		return fmt.Errorf("the Root differs")
	}
	if obj.Wasm != res.Wasm {
		return fmt.Errorf("the Wasm differs")
	}
	if obj.Title != res.Title {
		return fmt.Errorf("the Title differs")
	}
	if obj.Head != res.Head {
		return fmt.Errorf("the Head differs")
	}
	if err := engineUtil.StrMapCmp(obj.Stores, res.Stores); err != nil {
		return errwrap.Wrapf(err, "the Stores differ")
	}
	if err := engineUtil.StrSetCmp(obj.Writable, res.Writable); err != nil {
		return errwrap.Wrapf(err, "the Writable differs")
	}
	if err := engineUtil.StrMapCmp(obj.Types, res.Types); err != nil {
		return errwrap.Wrapf(err, "the Types differ")
	}
	if obj.APIVersion != res.APIVersion {
		return fmt.Errorf("the APIVersion differs")
	}

	return nil
}

// UnmarshalYAML is the custom unmarshal handler for this struct. It is
// primarily useful for setting the defaults.
func (obj *HTTPServerSPARes) UnmarshalYAML(unmarshal func(interface{}) error) error {
	type rawRes HTTPServerSPARes // indirection to avoid infinite recursion

	def := obj.Default()               // get the default
	res, ok := def.(*HTTPServerSPARes) // put in the right format
	if !ok {
		return fmt.Errorf("could not convert to HTTPServerSPARes")
	}
	raw := rawRes(*res) // convert; the defaults go here

	if err := unmarshal(&raw); err != nil {
		return err
	}

	*obj = HTTPServerSPARes(raw) // restore from indirection with type conversion!
	return nil
}

// AcceptHTTP determines whether we will respond to this request. Return nil to
// accept, or any error to pass.
func (obj *HTTPServerSPARes) AcceptHTTP(req *http.Request) error {
	p := obj.getPath()
	if strings.HasPrefix(req.URL.Path, p) {
		return nil
	}
	if p != "/" && req.URL.Path == strings.TrimSuffix(p, "/") {
		return nil // our path without its slash, which we redirect
	}
	return fmt.Errorf("unhandled path")
}

// ServeHTTP is the standard HTTP handler that will be used here.
func (obj *HTTPServerSPARes) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if err := httpServerSPACheckHost(req); err != nil {
		httpServerSPAWriteError(w, http.StatusForbidden, err, nil)
		return
	}
	p := obj.getPath()
	if !strings.HasPrefix(req.URL.Path, p) {
		// This is our path without its slash, eg: /myapp, which we
		// redirect to /myapp/, as golang's ServeMux does, since the
		// relative urls of a page only work under the slash.
		target := url.URL{
			Path:     p,
			RawQuery: req.URL.RawQuery,
		}
		http.Redirect(w, req, target.String(), http.StatusMovedPermanently)
		return
	}
	rel := strings.TrimPrefix(req.URL.Path, p)
	if rel == "api" || strings.HasPrefix(rel, "api/") {
		obj.serveAPI(w, req, rel)
		return
	}
	obj.serveApp(w, req, rel)
}

// serveAPI serves the requests under api/. The path is relative to ours.
func (obj *HTTPServerSPARes) serveAPI(w http.ResponseWriter, req *http.Request, rel string) {
	if err := obj.crossOrigin.Check(req); err != nil {
		httpServerSPAWriteError(w, http.StatusForbidden, err, nil)
		return
	}
	base := obj.apiBase()
	if !strings.HasPrefix(rel, base) {
		httpServerSPAWriteError(w, http.StatusNotFound, fmt.Errorf("the API is at %s", base), nil)
		return
	}
	sub := strings.TrimPrefix(rel, base)

	obj.mutex.Lock()
	ready := obj.ready
	obj.mutex.Unlock()
	if !ready {
		w.Header().Set("Retry-After", "0")
		httpServerSPAWriteError(w, http.StatusServiceUnavailable, fmt.Errorf("not ready"), nil)
		return
	}

	switch {
	case sub == "":
		if httpServerSPAMethod(w, req, http.MethodGet) {
			obj.serveInfo(w)
		}

	case sub == "events":
		if httpServerSPAMethod(w, req, http.MethodGet) {
			obj.serveEvents(w, req)
		}

	case strings.HasPrefix(sub, "stores/"):
		name := strings.TrimPrefix(sub, "stores/")
		s, exists := obj.stores[name]
		if !exists {
			httpServerSPAWriteError(w, http.StatusNotFound, fmt.Errorf("no store named %s", name), nil)
			return
		}
		if !httpServerSPAMethod(w, req, http.MethodGet, http.MethodPatch) {
			return
		}
		if req.Method == http.MethodPatch {
			obj.servePatch(w, req, s)
			return
		}
		obj.mutex.Lock()
		doc := obj.docs[name]
		obj.mutex.Unlock()
		if doc.Error != "" {
			httpServerSPAWriteError(w, http.StatusInternalServerError, fmt.Errorf("the store is broken"), doc)
			return
		}
		httpServerSPAWriteJSON(w, http.StatusOK, doc)

	default:
		httpServerSPAWriteError(w, http.StatusNotFound, fmt.Errorf("not found"), nil)
	}
}

// storeInfo returns the info of every store.
func (obj *HTTPServerSPARes) storeInfo() map[string]*api.StoreInfo {
	stores := make(map[string]*api.StoreInfo)
	for name, s := range obj.stores {
		stores[name] = s.info
	}
	return stores
}

// serveInfo answers a GET of the API base.
func (obj *HTTPServerSPARes) serveInfo(w http.ResponseWriter) {
	httpServerSPAWriteJSON(w, http.StatusOK, &api.Info{
		Program:  obj.init.Program,
		Version:  obj.init.Version,
		Hostname: obj.init.Hostname,
		Title:    obj.Title,
		Stores:   obj.storeInfo(),
	})
}

// servePatch applies an edit to a store, and only answers once it's stored.
func (obj *HTTPServerSPARes) servePatch(w http.ResponseWriter, req *http.Request, s *httpServerSPAStore) {
	if s.info.Mode != api.ModeReadWrite {
		httpServerSPAWriteError(w, http.StatusForbidden, fmt.Errorf("the store %s is read-only", s.name), nil)
		return
	}
	if t, _, err := mime.ParseMediaType(req.Header.Get("Content-Type")); err != nil || t != api.ContentType {
		httpServerSPAWriteError(w, http.StatusUnsupportedMediaType, fmt.Errorf("the body must be %s", api.ContentType), nil)
		return
	}

	req.Body = http.MaxBytesReader(w, req.Body, httpServerSPAMaxBytes)
	// Read the whole bounded body so the limit also covers trailing data.
	body, err := io.ReadAll(req.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			httpServerSPAWriteError(w, http.StatusRequestEntityTooLarge, err, nil)
			return
		}
		httpServerSPAWriteError(w, http.StatusBadRequest, errwrap.Wrapf(err, "invalid edit"), nil)
		return
	}

	edit := &api.Edit{}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(edit); err != nil {
		httpServerSPAWriteError(w, http.StatusBadRequest, errwrap.Wrapf(err, "invalid edit"), nil)
		return
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		httpServerSPAWriteError(w, http.StatusBadRequest, fmt.Errorf("the body must contain exactly one edit"), nil)
		return
	}

	ops, err := httpServerSPAOps(edit.Ops)
	if err != nil {
		httpServerSPAWriteError(w, http.StatusBadRequest, err, nil)
		return
	}

	var written, current *string
	err = s.store.Edit(req.Context(), obj.init, func(value *string) (*string, error) {
		current = value // this can run more than once
		output, err := httpServerSPAApply(value, ops, s.typ)
		written = output
		return output, err
	})
	var httpErr *httpServerSPAError
	if errors.As(err, &httpErr) {
		var doc *api.Store
		if httpErr.code == http.StatusConflict || httpErr.code == http.StatusInternalServerError {
			doc = httpServerSPADoc(s.name, current)
		}
		httpServerSPAWriteError(w, httpErr.code, httpErr.err, doc)
		return
	}
	if err != nil {
		if req.Context().Err() == nil { // the client is still there
			obj.init.Logf("could not write store %s: %v", s.name, err)
			httpServerSPAWriteError(w, http.StatusInternalServerError, fmt.Errorf("could not write the store"), nil)
		}
		return
	}

	httpServerSPAWriteJSON(w, http.StatusOK, httpServerSPADoc(s.name, written))
}

// serveEvents streams the document of each store which the client asked for, on
// connect, and again whenever one changes. A slow client only ever gets the
// newest documents, and never holds anything up, since we only hold the mutex
// to look at them. It ends when the http server starts to drain, even if it's
// stuck in a write to a stalled client, or when a write takes too long.
func (obj *HTTPServerSPARes) serveEvents(w http.ResponseWriter, req *http.Request) {
	want := make(map[string]struct{})
	for _, name := range req.URL.Query()["store"] {
		if _, exists := obj.stores[name]; !exists {
			httpServerSPAWriteError(w, http.StatusNotFound, fmt.Errorf("no store named %s", name), nil)
			return
		}
		want[name] = struct{}{}
	}
	names := []string{}
	for name := range obj.stores {
		if _, exists := want[name]; exists || len(want) == 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	// The http server's timeouts are for normal requests, and would cut
	// this stream, so we use our own deadline for each write instead. A
	// ResponseRecorder in the tests doesn't support these.
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}

	// A write which is stuck on a stalled client can't see the drain, so
	// the drain cuts it, by moving its deadline to now. Otherwise the drain
	// would wait for it until its deadline, and the drain holds up a graph
	// swap. The mutex stops a flush from moving the deadline back again.
	mutex := &sync.Mutex{}
	drained := false
	wg := &sync.WaitGroup{}
	defer wg.Wait() // we can't use rc after we return
	done := make(chan struct{})
	defer close(done) // runs before the wait
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-httpServerDraining(req.Context()):
			mutex.Lock()
			drained = true
			_ = rc.SetWriteDeadline(time.Now()) // cut a stuck write
			mutex.Unlock()
		case <-done:
		}
	}()

	flush := func() error {
		if err := rc.Flush(); err != nil {
			return err
		}
		mutex.Lock()
		defer mutex.Unlock()
		if drained {
			return fmt.Errorf("the http server is draining")
		}
		// The deadline of the next write starts now.
		err := rc.SetWriteDeadline(time.Now().Add(httpServerSPAWriteTimeout))
		if errors.Is(err, http.ErrNotSupported) {
			return nil
		}
		return err
	}
	write := func(event string, data interface{}) error {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		return err
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if err := flush(); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "retry: %d\n\n", httpServerSPARetry); err != nil {
		return
	}
	if err := write(api.EventHello, &api.Hello{
		Instance: obj.instance,
		Stores:   obj.storeInfo(),
	}); err != nil {
		return
	}

	ticker := time.NewTicker(httpServerSPAPing)
	defer ticker.Stop()
	sent := make(map[string]string) // the rev that we sent of each store
	for {
		obj.mutex.Lock()
		docs := []*api.Store{}
		for _, name := range names {
			if doc := obj.docs[name]; doc.Rev != sent[name] {
				docs = append(docs, doc)
			}
		}
		changed := obj.changed
		obj.mutex.Unlock()

		for _, doc := range docs {
			if err := write(api.EventDoc, doc); err != nil {
				return
			}
			sent[doc.Store] = doc.Rev
		}
		if err := flush(); err != nil {
			return
		}

		select {
		case <-changed:

		case <-ticker.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}

		// The http server is stopping, eg: for a graph swap. It waits
		// for running requests, so we let go now, and the client
		// reconnects to the next one.
		case <-httpServerDraining(req.Context()):
			return

		case <-req.Context().Done(): // the client left, or the cut
			return
		}
	}
}

// serveApp serves the webui. The path is relative to ours.
func (obj *HTTPServerSPARes) serveApp(w http.ResponseWriter, req *http.Request, rel string) {
	if !httpServerSPAMethod(w, req, http.MethodGet, http.MethodHead) {
		return
	}
	w.Header().Set("Cache-Control", "no-cache")

	if obj.Wasm != "" {
		switch rel {
		case "", httpServerSPAIndex:
			http.ServeContent(w, req, httpServerSPAIndex, time.Time{}, bytes.NewReader(obj.index))

		case httpServerSPAWasmExec:
			http.ServeContent(w, req, httpServerSPAWasmExec, time.Time{}, bytes.NewReader(httpServerUIWasmExecData))

		case httpServerSPAWasm:
			// It can change on disk at any time, so check it each
			// time, which only reads up to its import section.
			if err := httpServerSPACheckWasm(obj.Wasm); err != nil {
				obj.init.Logf("can't serve the wasm: %v", err)
				http.Error(w, "the webui can't run", http.StatusInternalServerError)
				return
			}
			obj.serveFile(w, req, obj.Wasm, httpServerSPAWasm)

		default:
			http.NotFound(w, req)
		}
		return
	}

	if rel == "" || strings.HasSuffix(rel, "/") {
		rel += httpServerSPAIndex
	}
	p, err := util.SecureJoin(obj.Root, rel)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	obj.serveFile(w, req, p, path.Base(rel))
}

// serveFile serves a file, or its gzipped copy, eg: main.wasm.gz next to
// main.wasm, if there is one, and the client accepts it, and it's not older.
// The name sets the content type.
func (obj *HTTPServerSPARes) serveFile(w http.ResponseWriter, req *http.Request, p, name string) {
	//nolint:gosec // G703: p is the Wasm param, or SecureJoin made it in Root
	f, err := os.Open(p)
	if err != nil {
		sendHTTPError(w, err)
		return
	}
	defer f.Close() // ignore error
	info, err := f.Stat()
	if err != nil {
		sendHTTPError(w, err)
		return
	}
	if info.IsDir() {
		http.NotFound(w, req)
		return
	}

	w.Header().Add("Vary", "Accept-Encoding")
	if httpServerSPAAcceptsGzip(req) {
		if gz, err := obj.openGzip(p); err == nil {
			defer gz.Close() // ignore error
			if gzInfo, err := gz.Stat(); err == nil && !gzInfo.IsDir() && !gzInfo.ModTime().Before(info.ModTime()) {
				w.Header().Set("Content-Encoding", "gzip")
				http.ServeContent(w, req, name, gzInfo.ModTime(), gz)
				return
			}
		}
	}
	http.ServeContent(w, req, name, info.ModTime(), f)
}

// openGzip opens a sidecar next to the resolved asset. In static mode the
// sidecar's own symlinks must also stay within the root.
func (obj *HTTPServerSPARes) openGzip(p string) (*os.File, error) {
	if obj.Root == "" { // wasm mode
		return os.Open(obj.Wasm + ".gz")
	}
	rel, err := filepath.Rel(obj.Root, p)
	if err != nil {
		return nil, err
	}
	return os.OpenInRoot(obj.Root, rel+".gz")
}

// httpServerSPAStore is one of the stores of an http:server:spa resource.
type httpServerSPAStore struct {
	name  string
	store *engineUtil.JSONStore
	info  *api.StoreInfo
	typ   *types.Type // nil if any JSON object is allowed
}

// httpServerSPAError is an error from an edit, with the status to answer.
type httpServerSPAError struct {
	code int
	err  error
}

// Error returns the error message.
func (obj *httpServerSPAError) Error() string {
	return obj.err.Error()
}

// httpServerSPAOp is a parsed op of an edit.
type httpServerSPAOp struct {
	edit *jsonEdit
	old  *interface{} // nil if the op has no precondition
}

// httpServerSPAOps parses the ops of an edit.
func httpServerSPAOps(ops []*api.Op) ([]*httpServerSPAOp, error) {
	if len(ops) == 0 {
		return nil, fmt.Errorf("the edit has no ops")
	}
	result := []*httpServerSPAOp{}
	for i, op := range ops {
		if op == nil || len(op.Path) == 0 {
			return nil, fmt.Errorf("op %d has no path", i)
		}
		for _, key := range op.Path {
			if key == "" {
				return nil, fmt.Errorf("op %d has an empty key", i)
			}
		}
		x := &httpServerSPAOp{
			edit: &jsonEdit{
				keys: op.Path,
			},
		}
		switch op.Op {
		case api.OpSet:
			if op.Value == nil {
				return nil, fmt.Errorf("op %d has no value", i)
			}
			value, err := httpServerSPADecode(op.Value)
			if err != nil {
				return nil, errwrap.Wrapf(err, "op %d has an invalid value", i)
			}
			x.edit.operation = jsonEditOperationSet
			x.edit.value = value

		case api.OpDel:
			if op.Value != nil {
				return nil, fmt.Errorf("op %d can't have a value", i)
			}
			x.edit.operation = jsonEditOperationDelete

		default:
			return nil, fmt.Errorf("op %d is unknown: %q", i, op.Op)
		}
		if op.Old != nil {
			old, err := httpServerSPADecode(op.Old)
			if err != nil {
				return nil, errwrap.Wrapf(err, "op %d has an invalid old value", i)
			}
			x.old = &old
		}
		result = append(result, x)
	}
	return result, nil
}

// httpServerSPAApply applies the ops to a document, which is nil if it doesn't
// exist, and returns the new one. If it doesn't change, it returns the same
// document, so it's not rewritten. It's pure, so it can run more than once.
func httpServerSPAApply(value *string, ops []*httpServerSPAOp, typ *types.Type) (*string, error) {
	root := make(map[string]interface{})
	if value != nil {
		var err error
		if root, err = engineUtil.DecodeJSONObject([]byte(*value)); err != nil {
			return nil, &httpServerSPAError{
				code: http.StatusInternalServerError,
				err:  errwrap.Wrapf(err, "the store is broken"),
			}
		}
	}
	before, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}

	for i, op := range ops {
		if op.old != nil && !jsonEditEqual(httpServerSPALookup(root, op.edit.keys), *op.old) {
			return nil, &httpServerSPAError{
				code: http.StatusConflict,
				err:  fmt.Errorf("op %d: the old value doesn't match", i),
			}
		}
		if err := applyJSONEdit(root, op.edit); err != nil {
			return nil, &httpServerSPAError{
				code: http.StatusBadRequest,
				err:  errwrap.Wrapf(err, "op %d", i),
			}
		}
	}

	after, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	if typ != nil {
		if _, err := jsonUtil.FlexibleValueOfJSON(string(after), typ); err != nil {
			return nil, &httpServerSPAError{
				code: http.StatusBadRequest,
				err:  errwrap.Wrapf(err, "the store must be a %s", typ),
			}
		}
	}
	if bytes.Equal(before, after) {
		return value, nil // don't rewrite it
	}

	output, err := engineUtil.EncodeJSONObject(root)
	if err != nil {
		return nil, err
	}
	return &output, nil
}

// httpServerSPALookup returns the value at a path in a document, or nil if it's
// missing.
func httpServerSPALookup(root map[string]interface{}, keys []string) interface{} {
	var value interface{} = root
	for _, key := range keys {
		m, ok := value.(map[string]interface{})
		if !ok {
			return nil
		}
		if value, ok = m[key]; !ok {
			return nil
		}
	}
	return value
}

// httpServerSPADecode decodes exactly one JSON value, and keeps its numbers as
// they were, the same as DecodeJSONObject does.
func httpServerSPADecode(data []byte) (interface{}, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value interface{}
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

// httpServerSPADoc returns the document of a store, from what's stored, which
// is nil if it doesn't exist. The rev is a hash of what's stored.
func httpServerSPADoc(name string, value *string) *api.Store {
	raw := ""
	if value != nil {
		raw = *value
	}
	sum := sha256.Sum256([]byte(raw))
	doc := &api.Store{
		Store: name,
		Rev:   hex.EncodeToString(sum[:8]),
	}

	root := make(map[string]interface{})
	if value != nil {
		var err error
		if root, err = engineUtil.DecodeJSONObject([]byte(raw)); err != nil {
			doc.Error = err.Error()
			return doc
		}
	}
	data, err := json.Marshal(root)
	if err != nil {
		doc.Error = err.Error()
		return doc
	}
	doc.Doc = data
	return doc
}

// httpServerSPAType parses the type of a store, which must be a JSON object.
func httpServerSPAType(s string) (*types.Type, error) {
	typ := types.NewType(s)
	if typ == nil {
		return nil, fmt.Errorf("can't parse the type: %s", s)
	}
	if typ.Kind == types.KindStruct {
		return typ, nil
	}
	if typ.Kind == types.KindMap && typ.Key != nil && typ.Key.Kind == types.KindStr {
		return typ, nil
	}
	return nil, fmt.Errorf("the type must be a struct, or a map with str keys: %s", s)
}

// httpServerSPAMethod returns true if the request has one of these methods.
// Otherwise it answers it, and returns false.
func httpServerSPAMethod(w http.ResponseWriter, req *http.Request, methods ...string) bool {
	for _, method := range methods {
		if req.Method == method {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	httpServerSPAWriteError(w, http.StatusMethodNotAllowed, fmt.Errorf("method not allowed"), nil)
	return false
}

// httpServerSPACheckHost returns an error if a request came in on a loopback
// address, but doesn't have a loopback Host. Only this machine can reach a
// loopback address, but so can a web page in a browser on it, if the name of
// that page resolves to a loopback address, eg: with DNS rebinding. Then that
// name is the Host, and the browser treats us as the same origin as the page,
// so CrossOriginProtection would let it write. A loopback Host can't be such a
// page. This isn't auth, since anyone on this machine can still reach us.
func httpServerSPACheckHost(req *http.Request) error {
	local, ok := req.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || !httpServerSPALoopback(local.String()) {
		return nil // we're not on a loopback address
	}
	if req.Host == "" {
		return nil // only an HTTP/1.0 client can leave it out, not a browser
	}
	if !httpServerSPALoopback(req.Host) {
		return fmt.Errorf("the host must be a loopback address, eg: localhost")
	}
	return nil
}

// httpServerSPALoopback returns true if this host, which may have a port, is
// localhost, or a name in it, eg: app.localhost, or a loopback ip.
func httpServerSPALoopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]") // ipv6
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true // browsers never look these up in dns
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// httpServerSPAAcceptsGzip returns true if the client accepts gzip.
func httpServerSPAAcceptsGzip(req *http.Request) bool {
	for _, x := range strings.Split(req.Header.Get("Accept-Encoding"), ",") {
		coding, params, _ := strings.Cut(x, ";")
		if strings.TrimSpace(coding) != "gzip" {
			continue
		}
		q, exists := strings.CutPrefix(strings.ReplaceAll(params, " ", ""), "q=")
		if !exists {
			return true
		}
		f, err := strconv.ParseFloat(q, 64)
		return err != nil || f > 0 // q=0 means not acceptable
	}
	return false
}

// httpServerSPAWriteJSON answers with some JSON. We encode it before we send
// the status, so that an encoding error can still be a 500.
func httpServerSPAWriteJSON(w http.ResponseWriter, code int, data interface{}) {
	b, err := json.Marshal(data)
	if err != nil {
		http.Error(w, "could not encode the answer", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", api.ContentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n')) // the client may be gone
}

// httpServerSPAWriteError answers with an error. The store can be nil.
func httpServerSPAWriteError(w http.ResponseWriter, code int, err error, store *api.Store) {
	httpServerSPAWriteJSON(w, code, &api.Error{
		Error: err.Error(),
		Store: store,
	})
}

// httpServerSPACheckWasm checks that a wasm is a golang js/wasm program, which
// only needs what our wasm_exec.js has.
func httpServerSPACheckWasm(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close() // ignore error

	imports, err := httpServerSPAWasmImports(bufio.NewReader(f))
	if err != nil {
		return errwrap.Wrapf(err, "can't read the wasm")
	}
	if len(imports) == 0 {
		return fmt.Errorf("the wasm isn't a golang js/wasm program")
	}
	for _, x := range imports {
		if x[0] != httpServerSPAWasmModule {
			return fmt.Errorf("the wasm isn't a golang js/wasm program, it imports %s.%s", x[0], x[1])
		}
		if _, exists := httpServerSPAWasmExecImports[x[1]]; !exists {
			return fmt.Errorf("the wasm needs %s, which our wasm_exec.js doesn't have, so it must be built with the same golang as mgmt (%s)", x[1], runtime.Version())
		}
	}
	return nil
}

// httpServerSPAWasmImports reads the imports of a wasm, as module and name
// pairs. It only reads up to the import section, which is near the start.
func httpServerSPAWasmImports(r *bufio.Reader) ([][2]string, error) {
	header := make([]byte, 8)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, err
	}
	if !bytes.Equal(header, []byte("\x00asm\x01\x00\x00\x00")) {
		return nil, fmt.Errorf("not a wasm")
	}

	for {
		id, err := r.ReadByte()
		if err == io.EOF {
			return nil, nil // there are no imports
		}
		if err != nil {
			return nil, err
		}
		size, err := httpServerSPAULEB(r)
		if err != nil {
			return nil, err
		}
		if id == 2 { // the import section
			return httpServerSPAWasmImportSection(bufio.NewReader(io.LimitReader(r, int64(size))))
		}
		if id > 2 { // the sections are in order, apart from custom ones
			return nil, nil
		}
		if _, err := io.CopyN(io.Discard, r, int64(size)); err != nil {
			return nil, err
		}
	}
}

// httpServerSPAWasmImportSection reads the contents of a wasm import section.
func httpServerSPAWasmImportSection(r *bufio.Reader) ([][2]string, error) {
	name := func() (string, error) {
		n, err := httpServerSPAULEB(r)
		if err != nil {
			return "", err
		}
		if n > 64*1024 { // don't allocate a huge buffer for a bad size
			return "", fmt.Errorf("the import name is too long")
		}
		b := make([]byte, n)
		_, err = io.ReadFull(r, b)
		return string(b), err
	}
	limits := func() error {
		flags, err := r.ReadByte()
		if err != nil {
			return err
		}
		if _, err := httpServerSPAULEB(r); err != nil { // min
			return err
		}
		if flags&1 != 0 {
			_, err = httpServerSPAULEB(r) // max
		}
		return err
	}

	count, err := httpServerSPAULEB(r)
	if err != nil {
		return nil, err
	}
	imports := [][2]string{}
	for i := uint32(0); i < count; i++ {
		module, err := name()
		if err != nil {
			return nil, err
		}
		field, err := name()
		if err != nil {
			return nil, err
		}
		imports = append(imports, [2]string{module, field})

		kind, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		switch kind {
		case 0: // a function, with its type index
			_, err = httpServerSPAULEB(r)
		case 1: // a table, with its type and its limits
			if _, err = r.ReadByte(); err == nil {
				err = limits()
			}
		case 2: // a memory, with its limits
			err = limits()
		case 3: // a global, with its type and mutability
			_, err = r.Discard(2)
		case 4: // a tag, with its attribute and its type index
			if _, err = r.ReadByte(); err == nil {
				_, err = httpServerSPAULEB(r)
			}
		default:
			err = fmt.Errorf("unknown import kind: %d", kind)
		}
		if err != nil {
			return nil, err
		}
	}
	return imports, nil
}

// httpServerSPAULEB reads an unsigned LEB128 number, which is how wasm stores
// its sizes and counts. They're never bigger than 32 bits.
func httpServerSPAULEB(r *bufio.Reader) (uint32, error) {
	var x uint64
	for shift := uint(0); shift < 35; shift += 7 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		x |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			if x > math.MaxUint32 {
				return 0, fmt.Errorf("invalid number")
			}
			return uint32(x), nil
		}
	}
	return 0, fmt.Errorf("invalid number")
}

// httpServerSPAJSImports returns the names of the functions which a
// wasm_exec.js provides, eg: runtime.wasmExit and syscall/js.valueGet.
func httpServerSPAJSImports(js []byte) map[string]struct{} {
	re := regexp.MustCompile(`"([A-Za-z0-9_/]+\.[A-Za-z0-9_]+)"\s*:`)
	names := make(map[string]struct{})
	for _, match := range re.FindAllSubmatch(js, -1) {
		names[string(match[1])] = struct{}{}
	}
	return names
}
