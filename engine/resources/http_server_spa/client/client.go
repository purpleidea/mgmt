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

// Package client is a client of the API that the http:server:spa resource
// serves to its webui. It only imports the stdlib, so it builds for js/wasm,
// for a webui, and natively, eg: for a tool or a test. In a webui, PageBase
// returns the base URL of the API.
//
// TODO: Add a helper which diffs two documents into the paths that changed, so
// a webui with many controls can update only those.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/purpleidea/mgmt/engine/resources/http_server_spa/api"
)

const (
	// DefaultRetry is how long Watch waits before it reconnects after an
	// error, until the server tells it otherwise.
	DefaultRetry = time.Second

	// IdleTimeout is how long Watch waits for anything from the server,
	// before it gives up on that connection and makes a new one. The server
	// sends a ping more often than this.
	IdleTimeout = 45 * time.Second
)

// Client is a client of one http:server:spa API.
type Client struct {
	// HTTPClient is used for every request. It's http.DefaultClient if it's
	// nil. It must not have a Timeout, since that would cut Watch.
	HTTPClient *http.Client

	base *url.URL
}

// New returns a client of the API at this base URL, which is the API dir of the
// resource, eg: http://localhost:8080/myapp/api/ or with a version in it.
func New(base string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return &Client{
		base: u,
	}, nil
}

// Error is the error from an answer which wasn't a 200.
type Error struct {
	// Code is the http status, eg: 409.
	Code int

	// Message says what went wrong.
	Message string

	// Store is the current document, on a 409 from an Old which didn't
	// match, or when what's stored isn't a JSON object. It may be nil.
	Store *api.Store
}

// Error returns the error message.
func (obj *Error) Error() string {
	return fmt.Sprintf("%d: %s", obj.Code, obj.Message)
}

// Info returns the info of the API, which says what the stores are.
func (obj *Client) Info(ctx context.Context) (*api.Info, error) {
	info := &api.Info{}
	if err := obj.do(ctx, http.MethodGet, "", nil, info); err != nil {
		return nil, err
	}
	return info, nil
}

// Get returns the document of a store.
func (obj *Client) Get(ctx context.Context, store string) (*api.Store, error) {
	doc := &api.Store{}
	if err := obj.do(ctx, http.MethodGet, "stores/"+url.PathEscape(store), nil, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Edit applies some ops to a store, in order, and atomically, and returns the
// document as it was written. If an op has an old value that didn't match, then
// nothing is written, and the error is an *Error with a 409, and the current
// document.
func (obj *Client) Edit(ctx context.Context, store string, ops ...*api.Op) (*api.Store, error) {
	body, err := json.Marshal(&api.Edit{Ops: ops})
	if err != nil {
		return nil, err
	}
	doc := &api.Store{}
	if err := obj.do(ctx, http.MethodPatch, "stores/"+url.PathEscape(store), body, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Set returns an op that sets the value at a path, eg: Set(3, "replicas").
func Set(value interface{}, path ...string) (*api.Op, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &api.Op{
		Op:    api.OpSet,
		Path:  path,
		Value: b,
	}, nil
}

// SetIf returns an op that sets the value at a path, but only if it's still the
// old value. A missing value is the same as nil.
func SetIf(old, value interface{}, path ...string) (*api.Op, error) {
	op, err := Set(value, path...)
	if err != nil {
		return nil, err
	}
	if op.Old, err = json.Marshal(old); err != nil {
		return nil, err
	}
	return op, nil
}

// Del returns an op that removes the value at a path.
func Del(path ...string) *api.Op {
	return &api.Op{
		Op:   api.OpDel,
		Path: path,
	}
}

// do sends a request to a path under the base, and decodes the answer.
func (obj *Client) do(ctx context.Context, method, p string, body []byte, result interface{}) error {
	u, err := obj.base.Parse(p)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", api.ContentType)
	}
	resp, err := obj.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return obj.error(resp)
	}
	return json.NewDecoder(resp.Body).Decode(result)
}

// error returns the error of an answer which wasn't a 200.
func (obj *Client) error(resp *http.Response) error {
	e := &api.Error{}
	if err := json.NewDecoder(resp.Body).Decode(e); err != nil || e.Error == "" {
		e.Error = resp.Status // it's not from the API, eg: from a proxy
	}
	return &Error{
		Code:    resp.StatusCode,
		Message: e.Error,
		Store:   e.Store,
	}
}

func (obj *Client) httpClient() *http.Client {
	if obj.HTTPClient != nil {
		return obj.HTTPClient
	}
	return http.DefaultClient
}

// Event is one event from Watch. Exactly one of its fields is set.
type Event struct {
	// Hello is the first event of each connection. The Instance in it
	// changes when the resource has started again, eg: after a graph swap.
	Hello *api.Hello

	// Store is the document of a store. Each connection sends every store
	// that it watches after its Hello, and then each one whenever it
	// changes.
	Store *api.Store

	// Err is a connection error. Watch reconnects after it.
	Err error
}

// Watch streams the documents of some stores, or of every store if there are
// none. Each connection starts with a Hello, and then every store. It
// reconnects whenever a connection ends, eg: when the http server stops for a
// graph swap, or when the server has said nothing for an IdleTimeout. It closes
// the channel once the ctx is done. The events are sent in order, so a slow
// reader slows down the stream, but it never holds up the server.
func (obj *Client) Watch(ctx context.Context, stores ...string) <-chan *Event {
	ch := make(chan *Event)
	go func() {
		defer close(ch)
		retry := DefaultRetry
		for {
			// A stream which ended cleanly was ended by the server,
			// eg: for a graph swap, so we reconnect to the next one
			// right away.
			err := obj.watch(ctx, stores, ch, &retry)
			if ctx.Err() != nil {
				return
			}
			delay := time.Duration(0)
			if err != nil {
				delay = retry
				select {
				case ch <- &Event{Err: err}:
				case <-ctx.Done():
					return
				}
			}
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

// watch reads one connection of the events stream. It returns nil if the server
// ended it.
func (obj *Client) watch(ctx context.Context, stores []string, ch chan<- *Event, retry *time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	u, err := obj.base.Parse("events")
	if err != nil {
		return err
	}
	q := url.Values{}
	for _, store := range stores {
		q.Add("store", store)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := obj.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return obj.error(resp)
	}

	// If the server says nothing for too long, then it might be gone
	// without closing the connection, so we cancel this one.
	idle := time.AfterFunc(IdleTimeout, cancel)
	defer idle.Stop()

	r := bufio.NewReader(resp.Body)
	event, data := "", ""
	for {
		line, err := r.ReadString('\n')
		if err == io.EOF && line == "" {
			return nil // the server ended it
		}
		if err != nil {
			return err
		}
		idle.Reset(IdleTimeout)

		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				event = value
			case "data":
				if data != "" {
					data += "\n"
				}
				data += value
			case "retry":
				if ms, err := strconv.Atoi(value); err == nil && ms >= 0 {
					*retry = time.Duration(ms) * time.Millisecond
				}
			}
			// A comment, eg: a ping, has an empty field, which we
			// ignore.
			continue
		}

		// A blank line ends an event.
		var e *Event
		switch event {
		case api.EventHello:
			e = &Event{Hello: &api.Hello{}}
			err = json.Unmarshal([]byte(data), e.Hello)
		case api.EventDoc:
			e = &Event{Store: &api.Store{}}
			err = json.Unmarshal([]byte(data), e.Store)
		}
		event, data = "", ""
		if err != nil {
			return err
		}
		if e == nil {
			continue // an event that we don't know
		}
		select {
		case ch <- e:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
