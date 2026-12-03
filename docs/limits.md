# `limits`

`limits` caps the gateway's connections and the header block of a request; [a method's request
limit](#a-methods-request-limit) is written on the method. A size is written as
[the format](format.md#sizes-times-and-percentages) says, and [Defaults](defaults.md) says when the overload manager
runs. The heap budget is [`envoy.heap`](envoy.md#envoyheap), because only Envoy's overload manager has one.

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
route's metadata and its question for the auth check, so a refused request takes a token from the rpc entry's
`rate_limit` and the check is asked about it as about the method's own call; only the answer differs. What a caller
gets, as the [conformance battery](conformance.md) checks it on Envoy 1.40.2 with a limit of 2,048 bytes and the
Connect bridge on:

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
it is, one sent without `connect-protocol-version`
(`source/extensions/filters/http/connect_grpc_bridge/filter.cc` lines 263 and 264 at Envoy 1.40.2) or any Connect
unary call in a file without the bridge, is counted without a prefix: up to the limit and 5 bytes of it reach the
service, as the last two rows show. The filter counts the bytes sent, so a gRPC-Web text call, whose body is base64,
carries a message of at most about three quarters of the limit.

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
