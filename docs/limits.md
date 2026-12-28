# `limits`

`limits` caps the gateway's connections and the header block of a request; [a method's request
limit](#a-methods-request-limit) is written on the method, and [a route's](#a-routes-request-limit) on the route. How
many bytes of unfinished bodies one client can make Envoy hold on the routes with such a limit is
[`envoy.held_bodies`](envoy.md#envoyheld_bodies). A size is written as [the
format](format.md#sizes-times-and-percentages) says, and [Defaults](defaults.md) says when the overload manager runs.
The heap budget is [`envoy.heap`](envoy.md#envoyheap), because only Envoy's overload manager has one.

<!-- keys: limits -->
| Key | Meaning | Rule | Class |
|---|---|---|---|
| `limits` | Limits on connections and request headers. | A mapping. | core |
| `limits.connections` | The most connections at once, from clients and to each service. | A whole number from 1 to 4294967295. | core |
| `limits.request_headers` | The largest header block and the most header fields a request may carry. | A mapping. | core |
| `limits.request_headers.size` | The largest header block of a request. | Required. A size such as 96KiB. At most `8MiB`. | core |
| `limits.request_headers.count` | The most header fields in a request. | Required. A whole number from 1 to 4294967295. | core |
<!-- /keys -->

## A method's request limit

`rpc.methods[].max_request_bytes`, or the field of that name of the message of the option `rpc.proto` names, is the
largest request message, in bytes as serialized, the gateway passes to one RPC method ([`rpc`](rpc.md)): a whole
number from 1 to 4294967290. A method that does not write it has no limit. Only the Envoy output writes it; nginx and
HAProxy refuse it ([Portability](portability.md)).

The Envoy output turns on Envoy's buffer filter on the method's route, with the limit and the 5 bytes of the gRPC
prefix, which a gRPC call's frame carries and the Connect bridge writes before the body of a Connect call it converts,
so in those calls a message of exactly the limit is served and one byte more is refused. A method with a limit takes
its message in a request body only, so five routes on the method's path come before its own. The first answers `405`
with `allow: POST` to a `GET`, and the second `400` to a request of any other method whose path carries a query
string: the Connect bridge builds a message from the query of a request that has no body, whatever its method, and
the filter counts no byte of it. No gRPC call and no Connect call with a body carries a query; a browser's preflight
`OPTIONS` to the method's path with a query gets the `400` too. The other three answer `415` to a request whose
`grpc-encoding`, `content-encoding` or `connect-content-encoding` has any value other than `identity`, also when the
header is written more than once, whatever its size: the filter counts the bytes it receives, and a compressed message
is inflated only in the service. Each is refused before the service reads any of it. The five routes carry the method
route's metadata, all but the entry that says what the method's route can hold, and its question for the auth check. So
a refused request takes a token from the rpc entry's `rate_limit` and the check is asked about it as about the method's
own call, but [`envoy.held_bodies`](envoy.md#envoyheld_bodies) takes nothing from a client's budget for it and sets it
no deadline. What a caller gets, as the [conformance battery](conformance.md) checks it on Envoy 1.40.2 with a limit of
2,048 bytes and the Connect bridge on:

| Request | Answer |
|---|---|
| A Connect call over HTTP/1.1 whose body is exactly the limit | served |
| A Connect call over HTTP/1.1 whose body is one byte over the limit | `413`, `content-type: text/plain`, the body `Payload Too Large`; for a body 1 to 5 bytes over, the service may see the call opened and reset, with no byte of the message, and over HTTP/2 for a larger body too (below) |
| A gRPC call over HTTP/1.1 whose message is one byte over the limit | HTTP `200`, `grpc-status` 2, `grpc-message: Payload Too Large` |
| A Connect call with `content-encoding: gzip` | `415` |
| A gRPC call over HTTP/2 with `grpc-encoding: gzip` | `grpc-status` 2 |
| A gRPC call over HTTP/1.1 with `grpc-encoding` written on two lines, `identity` and `gzip`, in either order | `grpc-status` 2 |
| A Connect call with `content-encoding`, or a call in the Connect streaming form with `connect-content-encoding`, written on two lines, `identity` and `gzip`, in either order | `415` |
| A gRPC call over HTTP/2 with `grpc-encoding: identity` | served |
| A Connect GET over HTTP/1.1 whose message, in the query, is under the limit | `405`, `allow: POST` |
| A call in the Connect streaming form with `connect-content-encoding: gzip` | `415` |
| A `POST` or a `DELETE` over HTTP/1.1 with no body and its message in the query, as a Connect GET carries it | `400` |
| A Connect call over HTTP/1.1 without `connect-protocol-version` whose body is the limit and 5 bytes | served, the body whole |
| The same call with a body of the limit and 6 bytes | `413`, `content-type: text/plain`, the body `Payload Too Large` |

Over HTTP/1.1, the form the battery's rows send a body in, the limit holds as the table says. The 5 bytes are a gRPC
prefix only for a body that carries one or that the bridge writes one before. A Connect unary call the bridge leaves as
it is, one sent without `connect-protocol-version` (`source/extensions/filters/http/connect_grpc_bridge/filter.cc` lines
263 and 264 at Envoy 1.40.2) or any Connect unary call in a file without the bridge, is counted without a prefix: up to
the limit and 5 bytes of it reach the service, as the last two rows show. A call the bridge converts is counted the same
way while the check of an origin no list holds, the token filter fetching its keys or the auth check holds it
([Before the filters that wait](#before-the-filters-that-wait)). The filter counts the bytes sent, so a gRPC-Web text
call, whose body is base64, carries a message of at most about three quarters of the limit.

Over HTTP/2 Envoy's buffer filter passes on without counting it a body that arrives whole in the request's one DATA
frame, the frame that ends the request (`source/extensions/filters/http/buffer/buffer_filter.cc` lines 69 to 75 at
Envoy 1.40.2: a body that ends the request continues at once). HTTP/2's frames hold 16,384 bytes unless the listener
raises the size (RFC 9113, section 4.2), so over HTTP/2 a limit under one frame can let through, in one frame, a
message of up to 16,379 bytes, a frame less the 5 bytes of the gRPC prefix, in a gRPC call, a gRPC-Web call or a call
in the Connect streaming form, and a body without a frame prefix of up to 16,384 bytes. A Connect unary call the
bridge converts is counted as the bridge adds the prefix: in one frame, a body of up to the limit and 5 bytes reaches
the method, and a longer one gets `413` with Envoy's text `Request rejected because the filter's internal buffer size
exceeds the configured limit.` (measured on Envoy 1.40.2). Over HTTP/2 the service may see a Connect call the bridge
converts opened and reset, with no byte of the message, whenever the call is refused for its size, sent in one frame
or in more (measured on Envoy 1.40.2); over HTTP/1.1 only when its body is 1 to 5 bytes over the limit.

A limit is for a method whose request is one message. The filter holds a request until it ends (`buffer_filter.cc`
lines 69 to 79), so on a method that takes a stream of requests the limit would count the whole stream, and the
service would read no message until the client ends it. With `rpc.proto` such a method with a limit is a problem
([`rpc`](rpc.md)); a methods file does not say which methods stream, so leave the key out on such a method there. The
filter adds `content-length` to a call sent without one (`buffer_filter.cc` lines 91 to 97), so the service sees one.

The limit binds on the method's own route alone. A route written before the rpc entry whose `prefix`, `path` or
`pattern` takes the method's path would serve every call to it first, with no limit, so such a file is a problem,
whatever the route's other conditions: `route "cart" is written before the rpc entry and takes the path of
shop.v1.CartService/AddItem, so that method's max_request_bytes would not apply; write the route after the rpc
entry`. A route after the rpc entry that sends the same paths to the same service is not limited either, and takes the
spellings of the method's path that Envoy's normalisation does not turn into that path: a trailing slash, another
case, `;p=1` on the method or on the service, `%3Bp=1`, `%20` and a trailing dot (measured on Envoy 1.40.2). Whether
the service reads one of them as the method depends on the service. The spellings Envoy does normalise, such as `//`,
`%2F`, an escaped letter, `/./`, `/x/../` and a backslash, reach the method's route and its limit.

## A route's request limit

`routes[].max_request_bytes` is the largest request body, in bytes as the proxy receives it, the gateway passes to one
plain route's service ([`routes`](routes.md)): a whole number from 1 to 4294967295. A route that does not write it has
no limit. Only the Envoy output writes it; nginx and HAProxy refuse it ([Portability](portability.md)).

The Envoy output turns on Envoy's buffer filter on the route, with the limit as written: a plain route's body carries
no gRPC prefix. The filter counts the body as the proxy receives it, framed by its length or chunked, and the proxy
decodes no body, so a compressed body is counted, and reaches the service, as it is sent. The route refuses no form of
request beyond the `413` of a larger body, and adds no route before its own. What a caller gets, as the
[conformance battery](conformance.md) checks it on Envoy 1.40.2 with a limit of 2,048 bytes:

| Request | Answer |
|---|---|
| A `POST` over HTTP/1.1 whose body, framed by its length, is exactly the limit | served, the body whole |
| The same with a body one byte over the limit | `413`, `content-type: text/plain`, the body `Payload Too Large`; no service receives it |
| A chunked body one byte over the limit | `413`, as above |
| A body of the limit as sent, with `content-encoding: gzip` | served, the body and the header as sent |

The filter holds a request until its body ends (`buffer_filter.cc` lines 69 to 79), so the service reads none of it
before then: a route whose service reads a body as it arrives, such as a long upload, gets it only once it is whole. A
route with a limit carries no WebSocket: the filter waits for the end of a body, which an upgrade request does not send,
so the upgrade is held and the service does not receive it (measured on Envoy 1.40.2: no answer within 6 s, where the
same request to a route without the key reached the service at once); with `envoy.held_bodies` it is answered `403` at
once. The filter adds `content-length` to a body sent
without one (`buffer_filter.cc` lines 91 to 97), so the service sees one. Over HTTP/2, a body that arrives whole in the
request's one DATA frame is passed on without being counted, as on a method's route
([A method's request limit](#a-methods-request-limit)).

## Unfinished bodies

A request limit bounds one body, not how many a client sends at once or how slowly. The filter holds each until it
ends, and an idle timeout starts again on every byte. [`envoy.held_bodies`](envoy.md#envoyheld_bodies) bounds both: a
budget of bytes for each client, shared by every method and route with a limit and, with the Connect bridge on, every
other RPC route, and a deadline for their requests. It is charged right before the buffer filter, by the length a
request declares, so a request over the budget is answered `429` before any of its body is held, whatever its size: one
that is also over its route's limit gets the `429`, not the `413`. A request that declares no length, such as a native
gRPC call or a chunked body, is charged the most its route can hold: over HTTP/2 that is 16 MiB a call on a method
without `max_request_bytes`, so write one on the methods such clients call. The budget counts what requests are
charged, not Envoy's memory, which a client that reaches Envoy directly can still fill
([`envoy.held_bodies`](envoy.md#envoyheld_bodies)). The key is off when not written.

## Before the filters that wait

Envoy's buffer filter, which holds the limit of each method and route that writes one, is listed right before the first
filter the file writes that can hold a request while it waits for an answer: the check of an origin no list holds
([`ask_unlisted`](origins.md#an-origin-no-list-holds)), the token filter ([`auth.jwt`](auth.md#tokens)), while it
fetches the keys of a URL, and the auth check ([`auth.ask`](auth.md)). So a request over the buffer filter's value, a
method's limit and 5 bytes or a route's limit, is answered before any of them is asked about it, and no service receives
it; what that means for a Connect call the bridge converts is below the table. The token filter counts as one whatever
its keys, so a file that moves its keys from a file to a URL moves no filter. A file that writes none of the three lists
the buffer filter right before the Connect bridge, or before the router without one, after the rate limit, as 2.4.0 did.

On a route with a limit, the filters after the buffer filter see a request only once its body is whole
(`buffer_filter.cc` lines 50 to 67). So:

- The auth check is asked once the body has arrived, not while it arrives: a request it lets through takes the
  check's time more than before.
- A request the token filter or the auth check refuses is read whole first, up to the limit, then refused; one over the
  buffer filter's value is answered `413` instead of their answer.
- In a file with `ask_unlisted`, the RBAC refusal of a foreign origin, CORS and the rate limit come after the buffer
  filter too. A request they refuse is read whole first in the same way. A request over the buffer filter's value is
  answered `413` before the rate limit counts it; a Connect call the bridge converts 1 to 5 bytes over a method's limit
  is within that value, so the rate limit counts it, and when no filter after the buffer filter holds it, it is answered
  `413` once the bridge writes the prefix (measured on Envoy 1.40.2). The `413` to a body over the buffer filter's value
  carries no CORS headers, as the battery checks it, because the CORS filter adds them only to a request it saw before
  the answer (`cors_filter.cc` lines 113 and 185 to 188), so a browser's script gets a network error in its place (the
  Fetch standard, "CORS check"). In a file without `ask_unlisted` CORS comes first, and the `413` to an origin the file
  admits carries `access-control-allow-origin`, as the battery checks it on a route's limit.
- A request without a body, a browser's preflight among them, passes the buffer filter at once (`buffer_filter.cc`
  lines 52 to 55) and is answered as on a route without a limit. A file with
  [`envoy.held_bodies`](envoy.md#envoyheld_bodies) and `ask_unlisted` is the exception: there the budget charges the
  preflight first and may refuse it.

What a caller gets while a filter waits, as the conformance battery checks it on Envoy 1.40.2 with a method limited to
2,048 bytes and the Connect bridge on, an auth check and an origin check that each answer after 200 ms, and a keys
server that answers the token filter's fetch after 200 ms:

| Request | Answer |
|---|---|
| A gRPC call over HTTP/1.1 one byte over the limit, or whose message is 64 KiB, with an `authorization` header the auth check is asked about | HTTP `200`, `grpc-status` 2, `grpc-message: Payload Too Large`; no service receives it |
| A gRPC call over HTTP/1.1 one byte over the limit from an origin the origin check admits | HTTP `200`, `grpc-status` 2; the origin check is not asked, and no service receives it |
| A gRPC call over HTTP/1.1 one byte over the limit with a token, before the token filter has read a token | HTTP `200`, `grpc-status` 2; no service receives it |
| A Connect call over HTTP/1.1 the bridge converts, whose body is the limit and 5 bytes, while the auth check, the origin check or the token filter fetching its keys holds it | served, the body whole |
| The same call with a body of the limit and 6 bytes | `413`, `content-type: text/plain`, the body `Payload Too Large`; no service receives it, and the origin check is not asked |
| A Connect call the bridge converts, one byte over the limit, with a token, sent on the connection of a call the token filter verified with its keys | `413`, as above |
| A Connect call without `connect-protocol-version` whose body is the limit, with that header, from that origin or with that token | served, the body whole |
| A preflight from a listed origin, to the limited method or to one without a limit | `200` with the origin allowed; the origin check is not asked |
| A Connect call 6 bytes over the limit from a listed origin, in a file with `ask_unlisted` | `413` with no `access-control-allow-origin` |

While the check of an origin no list holds, the token filter fetching its keys, or the auth check holds a Connect unary
call the bridge converts, the call is counted without the 5-byte prefix, as a call the bridge leaves as it is: a body of
up to the limit and 5 bytes reaches the service, and one of the limit and 6 bytes is answered `413`, as the battery
shows for each of the three. A call none of them holds is counted with the prefix, as in
[A method's request limit](#a-methods-request-limit), and so is a call the token filter verifies with keys it already
holds. The battery pins the call for which the token filter fetches its keys, and, on one connection, a call after the
keys are held. Envoy 1.40.2's token filter keeps the keys it fetched for each worker thread (`jwt_authn/jwks_cache.cc`
lines 197 to 204) and fetches them again once they expire (`authenticator.cc` lines 270 to 300), so a later call on a
new connection may reach a worker that has to fetch them first and is then held as the first call is; no row pins which
worker a call reaches.
