# `origins`

`origins` gives, for each environment, the hosts it serves and the browser origins it admits; or, as in 1.0, it names
an origins file that holds them. An environment may also serve only some of the rpc services
([An environment that serves only some services](#an-environment-that-serves-only-some-services)) and write headers of
its own on its requests ([Headers an environment writes](#headers-an-environment-writes)).

Each environment becomes one virtual host. It serves the environment's hosts, and the port in the Host header plays no
part, so a local setup may reach the gateway on any port. A browser request is admitted when:

- it carries no `Origin` header, or
- its `Origin` is one of the environment's own hosts, on either scheme and any port (with `ask_unlisted`, only the
  exact own origin; see below), or
- its `Origin` is in the environment's `origins` or matches one of its `patterns`.

Any other browser origin is refused with `403`, preflights, requests and WebSocket upgrades alike, before CORS, the auth
check or any service sees it, unless the environment puts it to a check of its own
([An origin no list holds](#an-origin-no-list-holds)). For an admitted origin the gateway answers every preflight
itself, so none reaches a route's service or the auth check; the preflight of an origin no list holds reaches only the
environment's own check, when it writes one.

Only an origin that `origins` or `patterns` holds, or that the environment's own check admits, gets
`Access-Control-Allow-Origin` and `Access-Control-Expose-Headers`, but an admitted `null`, which gets neither; with that
check, the environment's own origin gets them too ([An origin no list holds](#an-origin-no-list-holds)). To such an
origin every answer, its preflight's included, carries `Access-Control-Allow-Origin` with that origin, and
`Access-Control-Expose-Headers` when `expose_headers` is written, replacing any the service sent. In an environment
that writes no `ask_unlisted`, an origin on one of its own hosts that neither list holds is admitted without those two
headers, also when its host and port are the request's own `Host`: its requests reach the service, and its preflight
is answered `200` with `Access-Control-Allow-Methods`, `Access-Control-Allow-Headers` and `Access-Control-Max-Age`
from `cors` but no `Access-Control-Allow-Origin`, so a browser does not act on them (the Fetch standard, "CORS check").
A browser needs no CORS header for a page's own origin, which it sends with some requests, such as a `POST`, so the
gateway admits it. A page on another port or scheme of the same host is another origin to the browser, which refuses an
answer without `Access-Control-Allow-Origin`; to let it read answers, write its origin in `origins` or `patterns`. In
an environment that writes `ask_unlisted`, such a page's origin is put to the check as any origin no list holds, and
gets the header only when the check admits it: only the own origin, a host on `https` at the default port, is admitted
without asking. Measured on Envoy 1.40.2 with the full example's `live`
environment and `cors`: `https://www.example.com` to `api.example.com`, listed in `origins`, got both headers on its
request and its preflight; `https://api.example.org` to `api.example.org`, and `https://api.example.org:8443` to
`api.example.org:8443`, in neither list, got neither, and their preflights carried the other three.

The `max_age` lets a browser keep an admitted preflight, so an origin removed from the file may keep working that long
in a browser that cached its preflight.

Each list is sorted in byte order and holds no value twice, so adding or removing a value changes one line.

<!-- keys: origins -->
| Key | Meaning | Rule | Class |
|---|---|---|---|
| `origins` | The browser origins each environment admits, by environment name; or, as in 1.0, the name of an origins file, relative to this file. | Required. A mapping of environments by name, or a file name. At least one environment. | core |
| `origins.<environment name>` | One environment: its hosts and the browser origins it admits. | A mapping. The environment name is one character or more. | core |
| `origins.<environment name>.hosts` | The host names the environment serves, without a port. | Required. A list; each item is text. Not empty. Lower-case host names, such as `api.example.com`. No host is in two environments. | core |
| `origins.<environment name>.origins` | The browser origins admitted exactly, each scheme://host\[:port\]. | A list; each item is text. Lower case, `http` or `https`, no path. | core |
| `origins.<environment name>.patterns` | The browser origins admitted by pattern, where \* matches any run of characters. | A list; each item is text. A `*` matches dots too. Each is `scheme://host[:port]` with at least one `*`. | core |
| `origins.<environment name>.ask_unlisted` | The service and the path asked about a browser origin that neither origins nor patterns holds, and that is not the own origin of one of the hosts, on https at the default port; an origin it admits is answered as a listed one, but null, which gets no Access-Control-Allow-Origin. | A service and a path, such as accounts /check. The service needs an `http` port. It is asked before CORS, and sent the `Origin` and `question`: its `200` admits the origin, and any other answer, or none within `1s`, refuses it with the `403` a foreign origin gets. An origin a list holds, and a host's own origin, are never asked about; a host on another scheme or port is. | core |
| `origins.<environment name>.question` | The question sent to the check ask\_unlisted names, in x-gateway-question. | Letters, digits, dots, - and \_. Needs `ask_unlisted`. Without it the check is sent no `x-gateway-question`. | core |
| `origins.<environment name>.services` | The rpc services the environment serves, by full name; it serves every route when not written. | A list; each item is a full service name such as shop.v1.CartService. Not empty. Each has a method the rpc entry routes. The environment gets the routes of these services' methods and no plain route, so any other path is answered `404`, a gRPC call with HTTP `200` and `grpc-status` 12. nginx and HAProxy refuse the key. | core |
| `origins.<environment name>.headers` | The request headers the gateway writes on every request a route of the environment takes, over any value the client sent, by header name. | A mapping keyed by header name. The service, the auth check and the check `ask_unlisted` names receive them. A header one environment writes is removed from every client's request, its trailers included, in every environment. Not a header `auth.only_with_header`, `auth.accept`, `auth.jwt.claims` or a service's `hash.header` names, nor the one that carries the token. nginx and HAProxy refuse the key. | core |
| `origins.<environment name>.headers.<header name>` | The value the header has on every request the environment serves. | One printable ASCII character or more, none of them %, with no space at either end. The header name is a lower-case header name that starts with x-, and none of `x-envoy-*`, `x-gateway-*`, `x-forwarded-*`, `x-amzn-*` and `x-request-id`. | core |
<!-- /keys -->

## An origin no list holds

A gateway whose customers bring their own domains cannot list every origin. `ask_unlisted` names a service of the
gateway and the path it is asked at, written as `auth.ask` is, and `question` what it is asked:

```yaml
origins:
  live:
    hosts: [api.example.com]
    origins: ["https://www.example.com"]
    ask_unlisted: accounts /auth/origin
    question: browser-origin
```

A browser request to `live` whose `Origin` is in neither list, and is not on one of the environment's hosts, is then
put to that service before CORS instead of being refused. The gateway sends it a request at the path, with the
`Origin` and, when `question` is written, `x-gateway-question` set to it. Like the auth check's, that request carries
the client's `Host` and method and `Content-Length: 0`, never the client's path or query, and here never its
`Authorization` either: the service is asked about an origin, not a user. The service answers:

- `200` to admit the origin. The request is then answered as one from a listed origin, but `null` (below) gets no
  `Access-Control-Allow-Origin`: its preflight gets `200` with
  `Access-Control-Allow-Origin` set to the origin and the rest of `cors`, and any other request goes on to the auth
  check, when `auth.ask` is written, and to its service, and its answer carries `Access-Control-Allow-Origin`, a
  denial of the auth check's too.
- Anything else to refuse it: the client gets the `403` `Invalid CORS request` a foreign origin gets without the key,
  with none of the service's status, headers or body. A `5xx`, and no answer within `1s`, refuse the origin too.

An origin a list holds, the environment's own origin (one of its hosts on `https` at the default port), and a request
with no `Origin` are never put to the service; the same host on `http` or on another port is put to it as any origin
no list holds, and gains no header the check does not grant. Nor is a request
whose path the gateway refuses with `400` (a `.` or `..` segment with a `;` parameter): RBAC refuses such an origin
there unasked, as without the key. An environment that writes no `ask_unlisted` refuses every origin its lists and
hosts do not admit, as before. The gateway keeps no answer: each request from such an origin asks the service again,
and a browser keeps an admitted preflight for `max_age`, as it does a listed origin's. Measured on Envoy 1.40.2, by
the scenario "an origin no list holds" of the [conformance battery](conformance.md). The nginx and HAProxy generators
of this version refuse both keys ([Portability](portability.md)).

The Envoy output writes the check once for the environment, never once for each route, so the key adds the same bytes to
the file whatever its number of routes. It adds one filter, which the environment's virtual host turns on and which
skips every request the lists and the own origin admit, and two entries on that virtual host: an RBAC policy that admits
an origin the check admitted, and a CORS matcher that holds every origin with a scheme, so that such an origin gets
`Access-Control-Allow-Origin`. With the key, the environment's own origin gets `Access-Control-Allow-Origin` set to it
too, which grants a page at that origin nothing. An origin with no scheme, such as `null`, which a sandboxed frame or a
local file sends, gets no `Access-Control-Allow-Origin` even when the check admits it, where 2.3.0 gave it one, because
an answer that names `null` is readable by every such page. 2.3.0 wrote a copy of each route instead, which made the
file and Envoy's memory grow with the number of routes times the number of origins.

## An environment that serves only some services

Every environment serves every route of the file, unless it writes `services`: the full names of the rpc services it
serves. [`examples/sites/yaml/proxyfile.yaml`](../examples/sites/yaml/proxyfile.yaml) is one gateway for two sites:

```yaml
origins:
  shop:
    hosts: [shop.example.com]
    headers: {x-site: shop}
  partner:
    hosts: [api.example.org]
    services: [example.accounts.v1.ProfileService]
    headers: {x-site: partner}
```

`partner` serves the methods of `example.accounts.v1.ProfileService` that the rpc entry routes, each by the same route
as in `shop`: the same service behind it, the same question for the check, the same limits, and one rate limit for both
environments. It serves nothing else. A method of another service, a plain route's path and any other path are answered
`404` with an empty body, a preflight too and whatever the request's `Origin`. A gRPC call (content type
`application/grpc`) is answered HTTP `200` with `grpc-status: 12`, unimplemented, instead. Neither reaches a service or
a check. The one route besides those methods is the first of every virtual host, which answers `400` to a path that
still holds a dot segment with a `;` parameter ([Defaults](defaults.md)).

The list decides which services an environment has, not which methods: a method added to a listed service is served there
too. A name no routed method has is a problem, found when the file is rendered, because the environment would refuse
its callers. An empty list is a problem too; leave the key out to serve every route.

## Headers an environment writes

`headers` holds request headers and their values, which the gateway writes on every request a route of the environment
takes. In the example above, the service behind `partner` reads `x-site: partner`, and so does the auth check,
whatever the client sent:

- The headers are written before `ask_unlisted`'s check and the auth check are asked, so both receive them, without
  naming them in `auth.send`, and the service receives the same values.
- A header one environment writes is removed from every client's request in every environment, before a route is
  picked, as if [`remove_from_clients`](listener.md) named it, which it may, and a trailer of that name is removed
  before the service receives it. So in an environment that does not write the header, no service and no check sees a
  client's copy, and a missing header says as much as a value.
- A request no route of the environment takes gets no header, because it reaches no service and no check.

The value says which host was asked, not who the caller is, because a client chooses the environment by the host it
sends: a service that separates tenants by the header must also bind the caller's credential to the tenant.

A value is printable ASCII and is written as it stands. It holds no `%`, which Envoy reads as the start of a
substitution, and it is not empty and has no space at either end.

A name is one of your own. The row `headers.<header name>` of the key table above gives its form and the names that are
refused, because Envoy, the gateway, a load balancer, a tracing provider or a service already gives them a meaning. A
header the file gives another meaning is refused too: the one `auth.only_with_header` names, the one that carries the
token of `auth.jwt`, and each that `auth.accept`, `auth.jwt.claims` or a service's `hash.header` names.

### What the header does not cover

A name spelled with an underscore, `x_site` for `x-site`, is another header to the gateway and reaches the service as
the client sent it, and some servers read the two as one. On a WebSocket upgrade the client's `Connection` header is
forwarded word for word, and may name the written header as one the next proxy drops. So a service refuses a request
without the header instead of assuming a value, reads the header by its exact name, and nothing between the gateway and
the service may drop headers named in `Connection`.

Measured on Envoy 1.40.2, with a client that sent an `x-site` of its own to each environment, as a header and as a
trailer. The nginx and HAProxy generators of this version refuse `services` and `headers`
([Portability](portability.md)).

## The origins file

When `origins` names a file, a relative path is read from the proxyfile's directory, and an absolute path as written.
Written in the proxyfile, `origins` is instead a mapping from each environment's name to its keys, such as `hosts`,
`origins` and `patterns`, and `cors` is a key of its own beside it, as
[`examples/full/yaml/proxyfile.yaml`](../examples/full/yaml/proxyfile.yaml) shows. Every key and rule below holds in
both places, with two differences. The file writes an environment's name as `name`, and the proxyfile as the key. A
HOCON proxyfile merges an environment written twice, where the file and the YAML form report it. An origins file looks
like this:

```json
{
  "cors": {
    "allow_methods": "*",
    "allow_headers": "*",
    "expose_headers": "Content-Disposition,X-Request-Id",
    "max_age": "600"
  },
  "environments": [
    {
      "name": "live",
      "hosts": ["api.example.com", "api.example.org"],
      "origins": ["https://example.com", "https://www.example.com"],
      "patterns": ["https://*.example.com"]
    },
    {
      "name": "test",
      "hosts": ["api.test.example.com"],
      "origins": ["http://localhost:3000", "https://test.example.com"],
      "patterns": ["https://*.test.example.com"]
    },
    {
      "name": "local",
      "hosts": ["127.0.0.1", "localhost"],
      "origins": [],
      "patterns": ["http://*.example.com:*", "http://localhost:*"]
    }
  ]
}
```

<!-- keys: origins file -->
| Key | Meaning | Rule | Class |
|---|---|---|---|
| `cors` | The CORS settings every environment shares. | A mapping. | core |
| `cors.allow_methods` | The value of Access-Control-Allow-Methods. | Text. | core |
| `cors.allow_headers` | The value of Access-Control-Allow-Headers. | Text. | core |
| `cors.expose_headers` | The value of Access-Control-Expose-Headers. | Text. | core |
| `cors.max_age` | The value of Access-Control-Max-Age: how long a browser may keep a preflight answer. | A number of seconds. Written as text. | core |
| `environments` | The environments, each with its hosts and the browser origins it admits. | Required. A list; each item is a mapping. At least one environment. | core |
| `environments[].name` | The environment's name. | Required. Text. It names the environment's virtual host. Not empty, and not used by another environment. | core |
| `environments[].hosts` | The host names the environment serves, without a port. | Required. A list; each item is text. Not empty. Lower-case host names, such as `api.example.com`. No host is in two environments. | core |
| `environments[].origins` | The browser origins admitted exactly, each scheme://host\[:port\]. | A list; each item is text. Lower case, `http` or `https`, no path. | core |
| `environments[].patterns` | The browser origins admitted by pattern, where \* matches any run of characters. | A list; each item is text. A `*` matches dots too. Each is `scheme://host[:port]` with at least one `*`. | core |
| `environments[].ask_unlisted` | The service and the path asked about a browser origin that neither origins nor patterns holds, and that is not the own origin of one of the hosts, on https at the default port; an origin it admits is answered as a listed one, but null, which gets no Access-Control-Allow-Origin. | A service and a path, such as accounts /check. The service needs an `http` port. It is asked before CORS, and sent the `Origin` and `question`: its `200` admits the origin, and any other answer, or none within `1s`, refuses it with the `403` a foreign origin gets. An origin a list holds, and a host's own origin, are never asked about; a host on another scheme or port is. | core |
| `environments[].question` | The question sent to the check ask\_unlisted names, in x-gateway-question. | Letters, digits, dots, - and \_. Needs `ask_unlisted`. Without it the check is sent no `x-gateway-question`. | core |
| `environments[].services` | The rpc services the environment serves, by full name; it serves every route when not written. | A list; each item is a full service name such as shop.v1.CartService. Not empty. Each has a method the rpc entry routes. The environment gets the routes of these services' methods and no plain route, so any other path is answered `404`, a gRPC call with HTTP `200` and `grpc-status` 12. nginx and HAProxy refuse the key. | core |
| `environments[].headers` | The request headers the gateway writes on every request a route of the environment takes, over any value the client sent, by header name. | A mapping keyed by header name. The service, the auth check and the check `ask_unlisted` names receive them. A header one environment writes is removed from every client's request, its trailers included, in every environment. Not a header `auth.only_with_header`, `auth.accept`, `auth.jwt.claims` or a service's `hash.header` names, nor the one that carries the token. nginx and HAProxy refuse the key. | core |
| `environments[].headers.<header name>` | The value the header has on every request the environment serves. | One printable ASCII character or more, none of them %, with no space at either end. The header name is a lower-case header name that starts with x-, and none of `x-envoy-*`, `x-gateway-*`, `x-forwarded-*`, `x-amzn-*` and `x-request-id`. | core |
<!-- /keys -->
