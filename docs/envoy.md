# `envoy`

The `envoy` block holds the keys only the Envoy generator reads: the namespace of the gateway's metadata, its heap
budget, how many clients a rate limit remembers, the request bodies one client can make the gateway hold, the old place
of tracing and the Connect bridge. nginx and HAProxy have nothing that matches them ([Portability](portability.md)), so
a file written for one of those leaves the block out, and a file written for several proxies keeps it beside their
blocks. A render for another proxy reads none of the block and refuses none of it: `namespace`, `heap`,
`rate_limit_clients`, `held_bodies`, `connect_bridge` and `envoy.tracing` are left as written, so one file carries
Envoy's settings beside another proxy's. Tracing for every proxy is the core key `tracing`; tracing
written at `envoy.tracing`, its old place, is Envoy's alone. proxyfile 1.x read `namespace` and `tracing` at the top of
the file and `heap` under `limits`; from 2.1 `tracing` is read at the top again.

```yaml
envoy:
  namespace: example.gateway
  heap: 256MiB
```

## `envoy.namespace`

The namespace of the gateway's own metadata: the metadata of each route the auth check applies to, and the flag the
auth-unavailable log line reads. It is `proxyfile` when not written. A limited route's bucket is under
`<namespace>.rate_limit` ([Rate limits](routes.md#rate-limits)), and what a route `held_bodies` covers can hold under
`<namespace>.held_bodies`. [Defaults](defaults.md#fixed-names) lists the names
that never follow it.

## `envoy.heap`

The heap budget of Envoy's overload manager: at 90% of it the gateway shrinks its heap, and at 98% it refuses new
requests. A size is written as [the format](format.md#sizes-times-and-percentages) says, and [Defaults](defaults.md)
says how often the overload manager checks.

## `envoy.rate_limit_clients`

How many clients the gateway remembers for each route, or rpc entry, whose `rate_limit` counts `by: client`: a whole
number from 1 to 4294967295, the range Envoy takes, and 65,536 when not written. Past it, the client seen longest ago is
forgotten and starts again with a full bucket. A smaller number saves heap, which matters beside a small `envoy.heap`.
The budget of [`envoy.held_bodies`](#envoyheld_bodies) remembers as many, in one table for all its routes. In a file
with neither a limit by client nor that budget the key is accepted and changes no answer.

A wrong number does harm both ways, each measured on Envoy 1.40.2:

- Too low, it lets clients past their limit, and a sender that takes turns between more addresses than the key (for
  IPv6, more /64 networks) is not limited at all, because each is forgotten before its next request. Write a number well
  above the clients one route sees in the time a bucket takes to refill.
- Too high for `envoy.heap`, it lets a sender stop the gateway. The table of each limited route grows with every new
  client until it is full, and is never made smaller. When the heap cannot hold it, a sender with many addresses fills
  the heap, and the gateway then refuses every new request with `503` and does not recover by itself. Keep the key times
  the cost of one client, added up over the limited routes, well inside `envoy.heap`.

[Rate limits](routes.md#rate-limits) gives the time a bucket takes to refill and the measured cost of one client.

## `envoy.held_bodies`

On some routes Envoy holds a request's body until it is whole: those with `max_request_bytes`
([a method's](limits.md#a-methods-request-limit) or [a route's](limits.md#a-routes-request-limit)), and every RPC route
when `connect_bridge` is on. Without this key nothing bounds how many unfinished bodies one client can make Envoy hold,
or for how long: a `rate_limit` counts requests, not bytes, and `timeouts.idle` starts again on every byte.
`held_bodies` gives each client a budget of bytes on those routes, and their requests a deadline:

```yaml
envoy:
  held_bodies:
    size: 32MiB
    refill: 256KiB
    time: 60s
```

`size` is the budget, `refill` what comes back to it each second, steadily, and `time` the longest a request may take.
All three are required. The requests of one client that Envoy holds at one time are charged at most about `size` and
`refill` times `time` together. Keep that far inside `envoy.heap`: Envoy can keep many times as much memory for them,
about 27 times in one of the measurements below. The budget is one for each client, shared by every covered route, and
a client is what [`by: client`](routes.md#rate-limits) counts: an IPv4 address, or an IPv6 /64 network. A file with the
key therefore needs Envoy 1.38 or later when it covers a route ([Defaults](defaults.md)).

A request is charged once, before its body is read, and a request that ends early gets nothing back:

| Request to a covered route | Charge |
|---|---|
| No body, or one that declares up to 8 KiB | 8 KiB |
| Declares more than 8 KiB | the declared length, and at most the most the route holds |
| A chunked body, or an HTTP/2 request with no `content-length` | the most the route holds |

The most a route holds is its `max_request_bytes`, with the 5 bytes of the gRPC prefix on a method's route, and never
counted below 8 KiB. An RPC route without a limit, which the bridge covers, holds what Envoy's own limits allow: 1 MiB
over HTTP/1.1 and 16 MiB over HTTP/2 (Envoy's defaults, measured on Envoy 1.40.2). A native gRPC call declares no
length, so on such a route each one is charged 16 MiB; write `max_request_bytes` on the methods native clients call. An
HTTP/2 request without a body and without a length, such as a `GET`, is charged the most too, because its headers do not
say that no body follows. A browser's preflight over HTTP/2 is such a request. In a file with `ask_unlisted` the budget
comes before CORS, so each such preflight to a covered route is charged the most the route holds, and a preflight over
the budget gets a `429` without CORS headers, which makes the browser block the call. In such a file write
`max_request_bytes` on the methods browsers call, and a `size` that leaves room for their preflights. In a file without
`ask_unlisted` CORS comes first and answers the preflight, so the budget does not see it.

What a client gets, measured on Envoy 1.40.2:

- **Over the budget**: Envoy's own `429` with the body `local_rate_limited`, at once, and `grpc-status` 8 for a gRPC
  call. The connection is closed when the request had a body. A Connect call gets the Connect error
  `resource_exhausted`, as over a [rate limit](routes.md#rate-limits). In a file with `ask_unlisted` the budget comes
  before CORS, so this `429` carries no CORS headers and a browser's script gets a network error in its place, as with
  the `413` there ([Before the filters that wait](limits.md#before-the-filters-that-wait)). In a file without
  `ask_unlisted` CORS comes first, as for that `413`.
- **Past `time`**, counted from the request's headers and whatever its progress: `408` while the body is unfinished,
  `504` when the service has not answered, and `grpc-status` 4 for a gRPC call.
- **`timeouts.request`** holds as on any other route: counted from the end of the request, 15 s when not written, and
  answered `504`, or `grpc-status` 14 for a gRPC call. Whichever of it, `time` and `timeouts.idle` is reached first ends
  the request. With `timeouts.request: 2s` and `time: 4s`, a request to a service that never answered ended at 2 s, on a
  covered route and on another alike, and one whose body never ended was answered `408` at 4 s. So `time` has to leave
  room for the body to arrive and for the service to answer; with `timeouts.request: none` it is the only limit on a
  silent service.
- **A gRPC caller's own deadline** is kept when it is the shorter one: the call ends at its `grpc-timeout`, with
  `grpc-status` 4, when that comes before both limits above. The service receives the shorter of the caller's
  `grpc-timeout` and `time`, and `time` when the caller sent none. A Connect call ends at the two limits above whatever
  its `connect-timeout-ms`, which the bridge passes on to the service as it came, longer than them or not; the service
  receives no deadline from a Connect call without one.
- **A WebSocket upgrade** to a covered route: `403`. It declares no length, so it would pass the budget.

An answer that has started is cut at `time` too: the client gets status 200, then the connection ends before the body
does. So do not write the key in a file whose covered RPC methods stream for longer. `timeouts.request` cuts a started
answer the same way, on a covered route and on another alike, so keep it longer than such a method streams.

The gateway marks each request with `x-gateway-body` and `x-gateway-protocol` for the budget; a client's copies are
removed, and no service receives either.

The key counts each client on its own. It does not bound a sender with many addresses, the headers and connections a
client holds, or a route the budget does not cover. Nor does it count what a client sends behind an HTTP/1.1 request
that still waits for its answer: Envoy keeps up to about 1 MiB of it for each connection before it reads it as a request
(measured on Envoy 1.40.2), and a file without the key does not count it either. `limits.connections` caps the
connections of all clients together.

Nor does the key bound Envoy's memory: it counts what each request is charged, and Envoy can keep many times as much.
Measured on Envoy 1.40.2 over HTTP/1.1, not over HTTP/2, with one client that reached Envoy directly and stayed inside a
`size` of 32 MiB, with 21 MiB of heap in use before it started:

- **Each held request costs memory of its own.** About 3,900 requests, each on a connection of its own, that declared
  8,192 bytes and sent 1 byte of them took the heap in use to 205 MiB: about 49 KiB a request, against a charge of
  8 KiB. With 8,191 bytes of body sent it was the same, and with about 14 KB of headers on each as well about 98 KiB a
  request.
- **A body that arrives in pieces costs more than its length.** Over HTTP/1.1, with a body sent under a
  `content-length`, Envoy keeps a 16 KiB block for each piece of 512 bytes or more that it reads, and merges smaller
  ones. 32 unfinished bodies of 1 MiB took the heap in use to 151 MiB in pieces of 4,096 bytes, to 395 MiB in pieces of
  1,400 and to 878 MiB in pieces of 600.

Behind a proxy that holds each body until it is whole, and passes it on in large pieces, a client can neither make Envoy
hold an unfinished body nor choose the size of the pieces it reads; that was not measured. Where clients reach Envoy
directly, do not count on the key to keep one of them from filling `envoy.heap`.

A file is refused when the budget cannot work on one of its routes: when `size` is below the most one request to the
route is charged, as such a request would be answered `429` forever, so a file with the bridge on and a method without
`max_request_bytes` needs `16MiB` or more; and when the most one request to the route is charged, its
`max_request_bytes` with the 5 bytes of the gRPC prefix on a method, is above 1,000,000,000 bytes, the largest charge
Envoy takes. In a file with no covered route the key is accepted and changes no answer.

## `envoy.connect_bridge`

`true`, the default, makes each RPC route take Connect calls as well as gRPC ones: Envoy's Connect-gRPC bridge turns a
Connect call into gRPC for the service and the answer back into Connect, and a small Lua filter sets the current Connect
status on the bridge's errors ([Defaults](defaults.md)). `false` routes gRPC calls alone: each RPC route sends a call to
the service's gRPC port with neither filter, as the nginx and HAProxy files do, so a Connect call reaches the service as
it came. [`examples/grpc`](../examples/grpc/) writes `connect_bridge: false`.

## `envoy.tracing`

`envoy.tracing` is the old place of [`tracing`](tracing.md), which every 2.x release reads with the `xray` provider and
3.0 removes. It renders the same bytes as the same keys written under `tracing`, and a file that writes both is refused.
[`examples/tracing/envoy-tracing/proxyfile.yaml`](../examples/tracing/envoy-tracing/proxyfile.yaml) writes the tracing
example at this place. [Tracing](tracing.md) says what each key does.

<!-- keys: envoy -->
| Key | Meaning | Rule | Class |
|---|---|---|---|
| `envoy` | The settings only the Envoy generator reads: the namespace of the gateway's metadata, its heap budget, how many clients a rate limit remembers, the request bodies one client can make the gateway hold, the old place of tracing and the Connect bridge. | A mapping. | envoy |
| `envoy.namespace` | The namespace of the gateway's own metadata, which the routes and the request log use; proxyfile when not written. | Lower-case letters, digits, dots, - and \_, starting with a letter. | envoy |
| `envoy.heap` | The heap budget: the gateway shrinks its heap at 90% of it and refuses new requests at 98%. | A size such as 192MiB. | envoy |
| `envoy.rate_limit_clients` | How many clients each limited route with by: client remembers; past it, the client seen longest ago is forgotten and starts again with a full bucket. 65536 when not written. | A whole number from 1 to 4294967295. It also bounds the clients `held_bodies` remembers. It changes no answer in a file with neither a limit by client nor `held_bodies`. | envoy |
| `envoy.held_bodies` | A budget of request-body bytes for each client, and a deadline, on the routes that hold whole bodies: those with max\_request\_bytes, and every RPC route when connect\_bridge is on. | A mapping. No budget and no deadline when not written. A request over the budget is answered `429` before its body is read; see docs/envoy.md. It changes no answer in a file with no such route. | envoy |
| `envoy.held_bodies.size` | The budget: the most bytes one client can take at once. | Required. A size such as 32MiB. At most `4194303KiB`, and at least the most one request to a route it covers is charged. | envoy |
| `envoy.held_bodies.refill` | The bytes that come back to a client's budget each second. | Required. A size such as 256KiB. At most `4194303KiB`. | envoy |
| `envoy.held_bodies.time` | How long a request on those routes may take, from its headers to the end of its answer; one that takes longer is ended. | Required. A time such as 60s. `none` is not accepted. `timeouts.request` still holds on those routes, and the one reached first ends the request. | envoy |
| `envoy.tracing` | The old place of tracing, read in every 2.x release with the xray provider only; 3.0 removes it. | A mapping. Not with `tracing`. | envoy |
| `envoy.tracing.provider` | The tracing system the spans go to: a mapping with one key that names it. | Required. A mapping with the one key xray. | envoy |
| `envoy.tracing.provider.xray` | AWS X-Ray: where the segments go, their name and which requests are traced. | A mapping. | envoy |
| `envoy.tracing.provider.xray.agent` | Where the segments go over UDP: an X-Ray daemon, or an agent that takes X-Ray segments; 127.0.0.1:2000 when not written. | An IPv4 address and a port from 1 to 65535, such as 127.0.0.1:2000. | envoy |
| `envoy.tracing.provider.xray.segment` | The name of the gateway's segments, which names its node in X-Ray's service map. | Required. 1 to 200 characters: letters, digits, spaces and \_ . : / % & # = + \\ - @. | envoy |
| `envoy.tracing.provider.xray.sample` | Which requests are traced when the request does not say: the rules, then the default. Without it, Envoy traces the first request each second and 5% of the others. | A mapping. Without it no manifest is written and Envoy's own rule applies, which is `first: 1, rate: 5%`. | envoy |
| `envoy.tracing.provider.xray.sample.first` | How many requests each second are traced before rate applies; 1 when not written. | A whole number from 0 to 4294967295. | envoy |
| `envoy.tracing.provider.xray.sample.rate` | The share of the other requests that is traced; 5% when not written. | A whole percentage such as 5%. From `0%` to `100%`, the form of `log.sample`. | envoy |
| `envoy.tracing.provider.xray.sample.rules` | Rules tried in the order written, before the default; the first that matches a request decides. | A list; each item is a mapping. It may be empty. Each rule decides with its own `first` and `rate`. | envoy |
| `envoy.tracing.provider.xray.sample.rules[].host` | Matches the Host header, with its port when the request has one; \* when not written. | A pattern of letters, digits, ., -, :, \[, \], \* and ?. | envoy |
| `envoy.tracing.provider.xray.sample.rules[].method` | Matches the request's method; \* when not written. | A method in capitals, or a pattern of capitals, \* and ?. | envoy |
| `envoy.tracing.provider.xray.sample.rules[].path` | Matches the request's path, with its query; \* when not written. | A pattern of printable characters without spaces, starting with / or \*. | envoy |
| `envoy.tracing.provider.xray.sample.rules[].first` | How many matching requests each second are traced before rate applies. | Required. A whole number from 0 to 4294967295. | envoy |
| `envoy.tracing.provider.xray.sample.rules[].rate` | The share of the other matching requests that is traced. | Required. A whole percentage such as 5%. From `0%` to `100%`, the form of `log.sample`. | envoy |
| `envoy.tracing.tags` | Tags on each span, by name. | A mapping keyed by tag name. Written order is kept, in both forms. | envoy |
| `envoy.tracing.tags.<tag name>` | One tag: the environment variable or the request header it reads, and an optional default. | A mapping. The tag name is letters, digits and \_. | envoy |
| `envoy.tracing.tags.<tag name>.env` | An environment variable of the gateway's process, read once when Envoy starts. | A variable name: letters, digits and \_, not starting with a digit. Exactly one of `env` and `header` is written. | envoy |
| `envoy.tracing.tags.<tag name>.header` | A request header. | A lower-case header name. Exactly one of `env` and `header` is written. | envoy |
| `envoy.tracing.tags.<tag name>.default` | The value when the variable is unset or the header is absent; without it the span gets no tag then. | One character or more. | envoy |
| `envoy.tracing.path_in_url` | true keeps the request's path in the span's URL, its first 256 characters; false, the default, keeps the scheme and the host only. | `true` or `false`. | envoy |
| `envoy.connect_bridge` | true turns each Connect call on an RPC route into gRPC for the service, and the answer back into Connect; false routes gRPC calls alone. true when not written. | `true` or `false`. `false` also leaves out the Lua filter that corrects the status of the bridge's errors. | envoy |
<!-- /keys -->
