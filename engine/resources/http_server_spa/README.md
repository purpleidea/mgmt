# The http:server:spa API

The `http:server:spa` resource hosts a single-page web app (a webui) in an
`http:server`, and serves an API that the webui uses to read and write some
JSON documents in mgmt. A third party can build the webui, and it only needs
this one resource in mcl, no matter how many controls it has. This page is
what the author of a webui needs to know.

## The resource

```mcl
import "encoding"
import "fmt"
import "world"

http:server ":8080" {}

# The webui can only write settings of this type, which is how we read them.
$settings_type = "struct{name str; replicas int}"

http:server:spa "/myapp/" {
	# A golang js/wasm file. We make the index.html, and serve wasm_exec.js.
	wasm => "/usr/share/myapp/main.wasm",
	title => "myapp",

	stores => {
		"settings" => "etcd:///myapp/settings",
		"status" => "etcd:///myapp/status",
	},
	writable => ["settings"],
	types => {
		"settings" => $settings_type,
	},
	#api_version => "v1", # opt in to /myapp/api/v1/ instead of /myapp/api/
}

# The webui writes settings, and mcl reads them reactively.
$json = world.try_getval("myapp/settings") <|> "{}"
$settings = encoding.decode_json_flexible($json, $settings_type)

# mcl writes status, and the webui sees it live.
json:edit "myapp-status" {
	store => "etcd:///myapp/status",
	edits => [fmt.printf(".replicas = %d", $settings->replicas)],
}
```

## The webui

Set exactly one of these:

* `root` is a dir with the whole webui in it, including its `index.html`,
which we serve as it is. Use this for anything else, eg: a program built with
another golang, or with TinyGo, along with its own `wasm_exec.js`, or a webui
which isn't golang. Nothing under `api/` is served from it.

* `wasm` is the path of a golang js/wasm program, built with
`GOOS=js GOARCH=wasm`. We generate the `index.html` that runs it, with the
`title` and `head` params, and serve our own `wasm_exec.js`. That comes from the
golang that built mgmt, so the program must be built with the same one, and we
refuse to serve one that needs something which our `wasm_exec.js` doesn't have.
The page has an empty body, which the program fills in.

If a file has a gzipped copy next to it, eg: `main.wasm.gz` next to `main.wasm`,
then we serve that instead to a client which accepts gzip, unless it's older.
Every file is served with `Cache-Control: no-cache`, so a rebuilt webui is
loaded the next time.

A request for the path without its slash, eg: `/myapp`, is redirected to
`/myapp/`, since the relative urls of the webui only work under the slash.

## Stores

Each store is a JSON document, which is always an object. Its handle is the same
as the `json:edit` resource takes:

| Handle | Kept in | Seen by | mcl reads it with |
|---|---|---|---|
| `etcd:///myapp/status` | the World string store | the whole cluster | `world.getval` |
| `file:///var/lib/myapp/status.json` | a file | this host, and other programs | `os.readfile` |
| `local:///myapp-status` | the Local Value API, in the mgmt prefix | this mgmt | `value.get_str` |

The `mcl` writes a store with `json:edit`. The webui can read every store, and
it can only write the ones listed in `writable`. A store in `types` must stay a
document which `encoding.decode_json_flexible` can read as that type, so a field
may be missing, or extra, but a write which leaves one of the wrong type is
refused.

## The API

The API base is `api/` under the path of the resource, eg: `/myapp/api/`, or
`/myapp/api/v1/` if `api_version` is `"v1"`. The `index.html` that we generate
says where it is, relative to the page, in its `mgmt-api` meta tag.

| Request | Answer |
|---|---|
| `GET <base>` | the info: `program`, `version`, `hostname`, `title`, and the `stores` |
| `GET <base>stores/<name>` | the store |
| `PATCH <base>stores/<name>` | edits the store, and answers it as it was written |
| `GET <base>events` | a `text/event-stream` of the stores |

Every body is JSON. The info has each store with its `mode`, which is `r` or
`rw`, and its `type`, if it has one. A store is:

```json
{"store": "settings", "rev": "01ef...", "doc": {"name": "web", "replicas": 3}}
```

The `rev` changes whenever the document does. A missing document is `{}`. If
what's stored isn't a JSON object, then there's an `error` instead of a `doc`.

An error answer is `{"error": "..."}`, and on a `409`, it also has the current
`store`.

### Writing

A `PATCH` has `Content-Type: application/json`, and a body of ops:

```json
{"ops": [
	{"op": "set", "path": ["name"], "value": "web"},
	{"op": "set", "path": ["replicas"], "value": 3, "old": 2},
	{"op": "del", "path": ["legacy"]}
]}
```

* A path is a list of object keys. A `set` makes any missing objects above its
value, and a `del` of a missing value does nothing.

* The ops are applied in order, and atomically, so a write never loses a change
by someone else, eg: by `json:edit`, by another tab, or by another host on an
etcd store.

* When two writes change different fields, both of them stay. When they change
the same field, the last one wins, unless the op has an `old` value. Then it
only applies if the field still has that value, and otherwise nothing is written
and the answer is a `409`. A missing value is the same as `null`.

* A `200` means that it's stored: in etcd, in a file which was synced, or in the
Local Value API.

* `400`: the ops are bad, or the result doesn't match the type of the store.
`403`: the store is read-only, or the request is from another website. `404`:
there's no such store. `413`: the body is over 1MiB. `415`: the body isn't
`application/json`. `503`: the server isn't ready, so try again.

### Events

`GET <base>events` takes an optional `?store=a&store=b` filter, and the default
is every store. It sends:

```text
retry: 1000

event: hello
data: {"instance": "...", "stores": {...}}

event: doc
data: {"store": "settings", "rev": "...", "doc": {...}}

: ping
```

* Each connection starts with a `hello`, and then a `doc` for each store, and
then another one whenever a store changes. Nothing is replayed, so a client
which reconnects just gets the current documents again.

* A slow client only ever gets the newest document of each store, so it never
falls behind, and it never holds up anyone else.

* The stream ends when the http server stops, eg: for a graph swap. Reconnect
right away, and the next server answers. The `instance` in the `hello` changes
when the resource starts again, and the `stores` in it say if mcl changed them.

* A ping comes every 15 seconds. If nothing comes for longer, then reconnect.

* Use one stream for all the stores, since browsers only allow 6 connections to
a server over HTTP/1.1.

## The golang client

The `github.com/purpleidea/mgmt/engine/resources/http_server_spa/client` package
is a client of this API, which only imports the stdlib, so it builds for
js/wasm. Its wire types are in the `.../http_server_spa/api` package.

```golang
base, err := client.PageBase() // in a webui, from the page
c, err := client.New(base)

op, err := client.Set("web", "name")
doc, err := c.Edit(ctx, "settings", op)

for event := range c.Watch(ctx) { // it reconnects by itself
	if event.Store != nil {
		// show event.Store.Doc
	}
}
```

## Security

A browser request from another website can't write anything. There's no auth
yet, so anyone who can reach the server can read every store, and write the
writable ones. Only let trusted clients reach it.

On a loopback address, eg: `127.0.0.1:8080`, a request must also have a loopback
`Host`, eg: `localhost:8080` or `127.0.0.1:8080`, or it's a `403`. Otherwise a
web page in a browser on the same machine could reach the server with a name
that resolves to a loopback address (DNS rebinding), and since the browser would
see the server as the same website as that page, it could write. So use a
loopback name or ip in the url, and not some other name for it.
