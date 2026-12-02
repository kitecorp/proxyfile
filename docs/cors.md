# `cors`

`cors` holds the CORS settings every environment shares. [origins](origins.md) says how the gateway answers a browser
with them, and when `origins` names a file, that file holds the settings instead. `Access-Control-Allow-Origin`, and
`Access-Control-Expose-Headers` from `expose_headers`, go only to an origin an environment's `origins` or `patterns`
hold, or that its check admits when it writes `ask_unlisted`, but `null`, and in such an environment to its own origin,
a host on `https` at the default port. Without `ask_unlisted`, an origin on the environment's own host that neither
list holds is admitted without them, also when it is the request's own host and port; its preflight still carries
`Access-Control-Allow-Methods`, `Access-Control-Allow-Headers` and `Access-Control-Max-Age` from `allow_methods`,
`allow_headers` and `max_age` (measured on Envoy 1.40.2). With `ask_unlisted`, the host on another scheme or port is
put to the check, and gets them only when the check admits it
([An origin no list holds](origins.md#an-origin-no-list-holds)).

<!-- keys: cors -->
| Key | Meaning | Rule | Class |
|---|---|---|---|
| `cors` | The CORS settings every environment shares. | A mapping. Not written when `origins` names a file, which holds its own `cors`. | core |
| `cors.allow_methods` | The value of Access-Control-Allow-Methods. | Text. | core |
| `cors.allow_headers` | The value of Access-Control-Allow-Headers. | Text. | core |
| `cors.expose_headers` | The value of Access-Control-Expose-Headers. | Text. | core |
| `cors.max_age` | The value of Access-Control-Max-Age: how long a browser may keep a preflight answer. | A number of seconds. Written as text. | core |
<!-- /keys -->
