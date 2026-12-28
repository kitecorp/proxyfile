# Defaults

Everything the format has no key for is the same in every configuration the Envoy generator writes, and this page says
what that is.

- **One public listener** on `0.0.0.0`, so a container runtime can publish the port. It serves plain HTTP unless
  [`tls`](tls.md) is written. Who may reach it is the network's rule, not the gateway's. Each service gets one cluster for each port it declares, named `<service>_http` and
  `<service>_grpc`, with no TLS to the service.
- **One backend at `127.0.0.1` for a service** that writes neither `address` nor `addresses`. Requests are spread round
  robin when `balance` is not written, and a DNS name in `address` is asked of the host's resolver configuration when
  `dns` is not written. Without `health` every backend stays in the pool.
- **A DNS name is looked up for its IPv4 and IPv6 addresses both** (`dns_lookup_family: ALL` in the cluster's
  `DnsCluster`), whether it is a service's address, the tracing endpoint or the keys URL's host, and each address is a
  backend. Envoy's own default asks for IPv6 addresses first and for IPv4 ones only when there are none
  ([Backends and balancing](services.md#backends-and-balancing)).
- **A cluster that looks a name up is Envoy's `DnsCluster` extension** in the cluster's `cluster_type`, with
  `dns_lookup_family` and `dns.resolver` inside it, because Envoy 1.40.2 deprecates the DNS settings on the cluster
  itself in its favor. A file with a DNS name therefore needs Envoy 1.33 or later: `DnsCluster` first appears in Envoy
  1.33.0 (its `dns_cluster.proto` is absent at v1.32.13). Measured with `envoy --mode validate` in the official images,
  a file whose one service has a DNS name, with or without `dns.resolver`, loads in Envoy 1.33.14 and 1.40.2, and
  Envoy 1.32.13 refuses it with
  `could not find @type 'type.googleapis.com/envoy.extensions.clusters.dns.v3.DnsCluster'`; 1.33.0 to 1.33.13 were not
  measured. proxyfile 2.1.0 wrote the DNS settings on the cluster itself, a form all three load. Separately, Envoy
  1.33.14 refuses `balance: hash` (`no such field: 'hash_policy'`); the lowest version that takes it was not measured.
- **A rate limit by client counts an IPv6 client by its /64 network and an IPv4 address written as IPv6 whole**
  ([Rate limits](routes.md#rate-limits)), which the Envoy output tells apart with the rate limit action
  `remote_address_match`. A file with a `rate_limit` that counts by client therefore needs Envoy 1.38 or later: the
  action first appears in Envoy 1.38.0 (`route_components.proto` does not hold it at v1.37.11). Measured with
  `envoy --mode validate` in the official images, such a file loads in Envoy 1.38.0, 1.38.9 and 1.40.2, and Envoy
  1.37.11 refuses it with `no such field: 'remote_address_match'`; a file whose limits are all `by: all` holds no such
  action and loads in all four. `envoy.held_bodies` counts clients with the same action, so a file in which it covers a
  route needs Envoy 1.38 too; that file was loaded in 1.40.2 alone.
- **The client's address** is `forwarded` without `tls` and `connection` with it, when `client_address` is not
  written. With `forwarded` (`use_remote_address: false`) a proxy stands in front: `X-Forwarded-For` passes as it came,
  `X-Forwarded-Proto` is kept when present, and with no trusted hops Envoy takes the last `X-Forwarded-For` entry, the
  one the proxy in front appended, as the client's address. With `connection` (`use_remote_address: true`) the client's
  address is the peer of the connection, which Envoy appends to `X-Forwarded-For`, or its own address for a peer on a
  loopback address, and `X-Forwarded-Proto` is set from
  the connection. [The listener](listener.md#the-clients-address) says when to write which.
- **A browser origin that is not admitted gets `403` with the body `Invalid CORS request`**, the answer a Spring service
  gives for a refused origin. Changing it needs a key that does not exist yet.
- **Every response carries `x-request-id`**, the client's own when it sent one, so a caller can quote the id of a failed
  call. It is the `request_id` of the request log. With `client_address: connection`, Envoy replaces a client's own id
  on a request it counts as external.
- **The service's own `Server` header passes through**, and Envoy adds none of its own. The router adds no `x-envoy-*`
  header to a request it sends a service or to an answer. With `client_address: connection`, Envoy itself adds
  `x-envoy-external-address` to the request ([The listener](listener.md#the-clients-address)). With `auth.ask`, Envoy's
  own client for the check adds `x-envoy-upstream-service-time` to the check's answer, and a denial passes the check's
  headers on, so the gateway removes that header from every answer, a service's own copy included; the check's other
  headers still reach the client. That client also adds `x-envoy-internal: true` and `x-envoy-expected-rq-timeout-ms`
  to the request the check receives, which the generated file does not remove ([`auth`](auth.md)). Measured on Envoy
  1.40.2.
- **`Vary: Origin` on every response**, added to a `Vary` the service sent, never replacing it.
- **Every request's path is normalised before a route is picked.** `normalize_path: true`, `merge_slashes: true` and
  `path_with_escaped_slashes_action: UNESCAPE_AND_FORWARD` are always written: dot segments are resolved, repeated
  slashes merged, and `%2F`, a backslash and `%5C` read as `/`, so the route, a rate limit, the token, the check and
  the service all read the path the service receives. A `;` parameter on a name and the case of letters are kept as
  sent, and a `;` parameter on a dot segment written with dots is dropped with the segment resolved. Measured on Envoy
  1.40.2 ([`routes`](routes.md), [A route with `auth: off`](auth.md#a-route-with-auth-off)). Envoy drops that
  parameter itself from 1.40.0, and from 1.36.10, 1.37.6, 1.38.4 and 1.39.1 on the older release lines, as their
  release notes say, while the runtime setting `envoy.reloadable_features.strip_dotdot_segments_with_parameters` is
  on, its default. On an older Envoy, or with the setting off, the segment stays in the path and is answered `400` by
  the rule below: measured on Envoy 1.33.14, and on 1.40.2 with the setting off.
- **A path that still holds a dot segment with a `;` parameter, the `;` written or escaped once, is answered `400`.**
  The first route of every virtual host, `refused:dot-segment-with-parameter`, takes a path that holds `/.;`, `/..;`,
  `/.%3B` or `/..%3B` after normalisation, with the hex in either case, so no route of the proxyfile takes it and it
  reaches no service. Envoy keeps `%3B` escaped as sent, so a hop between the gateway and the service that decodes it
  once would hand the service the `..;` that [A route with `auth: off`](auth.md#a-route-with-auth-off) describes. A
  `;` escaped twice (`%253B`), a `;` on any other segment and the query reach the service as sent. Measured on Envoy
  1.40.2 and 1.33.14. The route does not turn `auth` off, so the token filter and the check still run before its
  `400`.
- **WebSocket is the one upgrade passed on.** Envoy answers any other `Upgrade` to a route with `403` and an empty
  body, and a WebSocket too on a route [`envoy.held_bodies`](envoy.md#envoyheld_bodies) covers.
- **A service that cannot be reached answers `502` with an empty body**, where Envoy's own answer is a `503` or a `502`
  with a body that describes the failure.
- **A Connect call over a rate limit gets the Connect error `resource_exhausted`**, a `429` with a JSON body, where
  Envoy's own `429` is plain text, which a Connect client reads as `unavailable`. It is written with a `rate_limit`
  ([Rate limits](routes.md#rate-limits)) and with an `envoy.held_bodies` that covers a route.
- **A check's 2xx other than `200` is answered `403`**, with `auth.ask`. Only `200` lets a request through, so the
  client never receives a success for a request that did not reach the service
  ([`auth`](auth.md#a-check-that-answers-another-2xx)).
- **Headers are removed early.** Everything in `remove_from_clients`, and with `auth.ask` the header
  `x-envoy-auth-failure-mode-allowed`, is removed before routing and before any filter. With `auth.ask`, the gateway
  also removes from clients the two question headers and every header the check may set (each name of `auth.accept`),
  and with `auth.jwt` every header a verified token sets (each header of `auth.jwt.claims`), and every header an
  environment of `origins` writes, in every environment, whether or not `remove_from_clients` lists them, because a
  client must not be able to forge what the gateway asks the check, what the check says, what the token says or which
  environment a request came to. With `tracing` (or `envoy.tracing`), `x-envoy-downstream-service-cluster` and
  `x-envoy-downstream-service-node` are removed after those, and with `otel`, `x-envoy-decorator-operation` last, which
  a client could otherwise use to rename the span; each unless an entry before it covers it. With `envoy.held_bodies`
  the two marks `x-gateway-body` and `x-gateway-protocol` are removed the same way, and then written by Envoy. A header
  an environment writes is removed from the request's trailers too, by the header mutation filter.
- **No `tracing` and no `envoy.tracing`: no tracer.** [Tracing](tracing.md) says what the key writes.
- **No `auth.send_request`: the check sees the path of `ask` only.** [What the check is
  told](auth.md#what-the-check-is-told) says what the key adds.
- **No `auth.jwt`: no token is verified at the proxy.** [Tokens](auth.md#tokens) says what the key adds.
- **Retries** happen only on `connect-failure` and `reset-before-request`, and go to a backend the request has not
  tried yet when the service has one. The retry policy carries Envoy's `previous_hosts` predicate with
  `host_selection_retry_max_attempts: 20`: a pick of a backend already tried is made again, at most 20 times, and then
  the retry goes to the last backend picked, so a service with one backend is still retried on it. The count is 20
  because a new pick can be a backend already tried: `least_requests` and `random` draw each pick anew, and `hash`
  takes the next entry along its ring, the same entries for a value every time. Measured on Envoy 1.40.2 with two
  backends and one refusing connections: with `random`, each count about halved the share of retries that reached the
  refusing backend again, from 24.8% at 1 to 0.19% at 7 and at 8 (1000 requests for each count); with `hash` on a
  header, 87 of 200 values hashed to the refusing backend, and 56, 27, 15, 5 and 3 of them still failed at counts 1 to
  5, none at 6. At 6, the smallest count at which 200 requests in a row were all answered `200` with every `balance`,
  `random` still failed 3 of 1000. At 20, by that halving, fewer than one in a million fail with `random`, and 5000
  requests with each `balance` were all answered by the other backend. Without the predicate a retry picked its
  backend as the first try did: with `least_requests`, 53 of 200 requests were answered `502`, and with `hash`, every
  request whose hash chose the refusing backend. Round robin takes the other of two backends next, with or without it.
- **The overload manager** checks every 0.25 seconds. It exists when `envoy.heap` or `limits.connections` is written.
- **The Connect bridge.** Each route of the rpc entry turns a Connect call into gRPC for the service's gRPC port, and
  the answer back into Connect. Envoy's bridge still writes the HTTP status of an older Connect error-code table for
  four codes, so a small Lua filter sets the current status: `canceled` 499, `deadline_exceeded` 504,
  `failed_precondition` 400 and `unimplemented` 501. Both filters are off for every other route, and neither is written
  when `envoy.connect_bridge` is `false`.
- **Route metadata.** With `auth.ask`, a plain route carries an empty action under `envoy.namespace`, and an RPC route
  carries its method's action. A route with `auth: off` carries none. The auth-unavailable log line reads it. A limited
  route also carries its bucket under `<envoy.namespace>.rate_limit`, which the rate limit filter reads, so a route with
  `auth: off` and a limit carries its bucket alone. A route `envoy.held_bodies` covers also carries what it can hold
  under `<envoy.namespace>.held_bodies`.
- **Three kinds of JSON log line on standard output.** The request log has the fields `time`, `route`, `host`, `method`,
  `protocol`, `status`, `flags`, `details`, `duration_ms`, `upstream_ms`, `bytes_in`, `bytes_out`, `upstream` and
  `request_id`, and with `auth.ask` also `authz_us`, how long the check took (`null` when none ran). The upstream
  failure line (`event: gateway_upstream_failure`) is written for each request an upstream failed. The auth-unavailable
  line (`event: gateway_auth_unavailable`) is written with `auth.ask` only. No log line holds a path, query, address,
  user agent or referrer, because paths can carry links and tokens. With `log`, the request log writes every response
  at or above `status_from`, every response with a response flag, and `sample` of the rest, chosen by the first eight
  hex digits of `x-request-id`.
- **The order of the filters:** set metadata (with `auth.ask`), header mutation, the check of each environment that
  writes `ask_unlisted`, which RBAC reads ([An origin no list holds](origins.md#an-origin-no-list-holds)), the RBAC
  refusal of a foreign browser origin, CORS, the rate limit filter (only when a route or the rpc entry has a
  `rate_limit`), the token filter (with `auth.jwt`), the auth check (with `auth.ask`), the Lua status filter and the
  Connect bridge (with an rpc entry, unless `envoy.connect_bridge` is `false`), and the router. A foreign origin and a
  request over a rate limit are refused before a token is verified or the check could be called, and a token is
  verified before the check is asked. With a method or a plain route that writes `max_request_bytes`, the buffer
  filter is listed among them right before the first of the origin checks, the token filter and the auth check the
  file writes, or, when it writes none, right before the Connect bridge, or the router without one
  ([Before the filters that wait](limits.md#before-the-filters-that-wait)). The budget of `envoy.held_bodies` is right
  before the buffer filter, or in that place in a file without one, and the filter that keeps `timeouts.request` on the
  routes it covers is right before the router.

## Fixed names

These names never follow `envoy.namespace` or any other key, because other programs read them. A tool that changes a
runtime value, for example, looks it up by its key.

| Name | What it is |
|---|---|
| `public` | The listener, its `stat_prefix` and the route table. |
| `refused:dot-segment-with-parameter` | The first route of every virtual host, which answers `400` to a path that still holds `/.;`, `/..;`, `/.%3B` or `/..%3B` (the hex in either case) after normalisation. The request log writes it as `route`. No route of the file can take the name, because a route name holds no colon. |
| `gateway.ext_authz.enabled` | The runtime key that switches the auth check, written with `auth.ask`. Its default comes from `auth.enabled`. |
| `gateway.request_log.min_status` | The runtime key for the lowest status that is always logged, written with `log`. Its default comes from `log.status_from`. |
| `gateway.request_log.sample` | The runtime key for the share of other requests that is logged, written with `log`. Its default comes from `log.sample`. |
| `gateway.local_reply.origin_refused_status` | The runtime key for the status the `Invalid CORS request` answer is matched on. Its default is `403`. |
| `gateway.local_reply.rate_limited_status` | The runtime key for the status the Connect answer to a call over a rate limit is matched on, written with a `rate_limit` or `envoy.held_bodies`. Its default is `429`. |
| `rate_limit` | The rate limit filter's `stat_prefix`, written with a `rate_limit`. |
| `held_bodies` | The name and `stat_prefix` of the filter that keeps the budget of `envoy.held_bodies`. |
| `held_bodies_timeout` | The name of the filter that keeps `timeouts.request` on the routes `envoy.held_bodies` covers, off for every other route. It writes `x-envoy-upstream-rq-timeout-ms`, in place of any value a client sent, for Envoy's router, which removes it: no service receives it. |
| `otel_collector` | The cluster of the tracing endpoint, written with the `otel` provider. |
| `jwks` | The cluster of the keys URL's host, written when `auth.jwt.keys` is an https URL. |
| `browser-origins` | The RBAC policy of each virtual host that admits a request with no `Origin`, and one from an origin the environment's hosts, `origins` or `patterns` admit. |
| `ask_unlisted:` | Followed by the environment's name, the name of the check of an environment that writes `ask_unlisted`, a filter off by default, which the environment's virtual host turns on by this name and its refused route turns off again. It keeps its decision in the filter state under this name and `.shadow`. |
| `admitted-by-the-check` | The second RBAC policy of the virtual host of such an environment, which admits a request only when the environment's check answered `200`. |
| `x-gateway-action`, `x-gateway-reports` | The question headers of an RPC route, read by the auth check. |
| `x-gateway-question` | The question `origins.<environment name>.question` sends the environment's check. |
| `x-gateway-body`, `x-gateway-protocol` | The marks of `envoy.held_bodies`: a chunked body's `transfer-encoding`, and the request's protocol. No service receives them. |
| `x-gateway-timeout-ms` | The check's deadline in milliseconds. |

One line of the generated file is meant for a tool to switch by editing the file as text: the default of the auth check.
It stays on one line in flow style for that purpose. It reads `{numerator: 100, denominator: HUNDRED}` when the check is
on and `{numerator: 0, denominator: HUNDRED}` when it is off:

```yaml
default_value: {numerator: 100, denominator: HUNDRED}
```

`proxyfile check` fails on an edited file, as it does on any edit, so check the file before a tool edits it. To change
the setting for good, change `auth.enabled` and render again.
