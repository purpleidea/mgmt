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

// Package api has the types of the API which the http:server:spa resource
// serves to its webui. It only imports the stdlib, so that a webui can use it
// from any GOOS, including js/wasm.
//
// All the paths are relative to the API base, which is api/ under the path of
// the resource, or eg: api/v1/ if its api_version param is "v1". Every body is
// JSON, and every error answer is an Error.
//
//	GET   <base>               an Info
//	GET   <base>stores/<name>  a Store
//	PATCH <base>stores/<name>  an Edit, which answers the Store as it was written
//	GET   <base>events         a text/event-stream of a Hello, and then Stores
//
// TODO: The stores are only the first API. Others can go next to them under the
// API base, such as read-only views of some internal mgmt state, which might be
// a new API set alongside Local and World.
package api

import (
	"encoding/json"
)

const (
	// ContentType is the content type of every body, except the events.
	ContentType = "application/json"

	// MetaName is the name of the meta tag in the index.html which the
	// resource generates, whose content is the API base, relative to the
	// page.
	MetaName = "mgmt-api"

	// ModeRead is the mode of a store which the webui can only read.
	ModeRead = "r"

	// ModeReadWrite is the mode of a store which the webui can also write.
	ModeReadWrite = "rw"

	// OpSet sets the value at a path, and makes any missing objects above
	// it.
	OpSet = "set"

	// OpDel removes the value at a path. It's a no-op if it's missing.
	OpDel = "del"

	// EventHello is the name of the first event of every events stream. Its
	// data is a Hello.
	EventHello = "hello"

	// EventDoc is the name of the event which has the document of a store.
	// Its data is a Store. A stream sends one for each store on connect,
	// and then one whenever a store changes.
	EventDoc = "doc"
)

// Info is the answer to a GET of the API base.
type Info struct {
	// Program is the name of the program, which is usually mgmt.
	Program string `json:"program"`

	// Version is the version of the program.
	Version string `json:"version"`

	// Hostname is the hostname of the mgmt which served this.
	Hostname string `json:"hostname"`

	// Title is the title of the webui, which may be empty.
	Title string `json:"title"`

	// Stores are the stores, by their names.
	Stores map[string]*StoreInfo `json:"stores"`
}

// StoreInfo describes one store.
type StoreInfo struct {
	// Mode is ModeRead or ModeReadWrite.
	Mode string `json:"mode"`

	// Type is the mcl type which every write must leave the document as,
	// eg: "struct{name str; replicas int}". It's empty if any JSON object
	// is allowed.
	Type string `json:"type,omitempty"`
}

// Hello is the first event of every events stream.
type Hello struct {
	// Instance changes every time that the resource starts, eg: after a
	// graph swap.
	Instance string `json:"instance"`

	// Stores are the stores, by their names, the same as in the Info. A
	// webui can compare them with what it expects, in case the mcl changed.
	Stores map[string]*StoreInfo `json:"stores"`
}

// Store is the document of one store.
type Store struct {
	// Store is the name of the store.
	Store string `json:"store"`

	// Rev is an opaque string, which changes whenever the document does.
	Rev string `json:"rev"`

	// Doc is the document, which is a JSON object. A missing document is an
	// empty object. It's empty if Error is set.
	Doc json.RawMessage `json:"doc,omitempty"`

	// Error is set instead of Doc, if what's stored isn't a JSON object.
	Error string `json:"error,omitempty"`
}

// Edit is the body of a PATCH of a store. Its ops are applied in order, and
// atomically, so a concurrent write by someone else is never lost. If any op
// fails, then none of them are applied.
type Edit struct {
	// Ops are the edits to make.
	Ops []*Op `json:"ops"`
}

// Op is one edit of a store.
type Op struct {
	// Op is OpSet or OpDel.
	Op string `json:"op"`

	// Path is the list of object keys down to the value. It's never empty.
	Path []string `json:"path"`

	// Value is the new value of an OpSet.
	Value json.RawMessage `json:"value,omitempty"`

	// Old is optional. If it's set, then the op only applies if the value
	// at the path is still this one, otherwise the whole edit fails with a
	// 409. A missing value is the same as null. They're compared as JSON.
	Old json.RawMessage `json:"old,omitempty"`
}

// Error is the body of every error answer.
type Error struct {
	// Error says what went wrong.
	Error string `json:"error"`

	// Store is the current document, on a 409 from an Old which didn't
	// match, or when what's stored isn't a JSON object.
	Store *Store `json:"store,omitempty"`
}
