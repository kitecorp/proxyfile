package render

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kitecorp/proxyfile/v2/internal/testsupport"
)

// A method may limit the request a caller sends it, rpc.methods[].max_request_bytes, or the field of that name of the
// .proto option's message: the largest message, in bytes as serialized, the gateway passes to the method. The Envoy
// output turns on Envoy's buffer filter on the method's route with the limit plus the 5 bytes of the gRPC prefix,
// answers 405 to a GET on the method's path and 400 to a request whose path carries a query, because the Connect
// bridge reads a message from the query, where the filter counts nothing, and answers 415 to a compressed request
// there, because the filter counts the bytes it receives and a compressed message is inflated past them only in the
// service. These tests hold the file's parts; what Envoy answers with them (a message of exactly the limit served, one
// byte more refused, a GET, a query and a compressed request refused) is the conformance battery's scenario "a method's
// request limit" (conformance/scenarios_test.go), run on Envoy 1.40.2.

// A file that writes no max_request_bytes renders the bytes v2.3.1 rendered for it, but for the lines that count a
// client of a rate limit by client: examples/full's YAML form as it was at v2.3.1, every key but a few, and the Envoy
// file v2.3.1 wrote for it (go run ./cmd/proxyfile render at the tag), with those lines as they are written now.
// -update never rewrites these two files, where it rewrites examples/full once the example takes the key.
func TestFilesWithoutTheLimitRenderAs231Did(t *testing.T) {
	dir := t.TempDir()
	files, problems := render(Request{Proxyfile: filepath.Join("testdata", "full-before-max-request-bytes.yaml"),
		Out: filepath.Join(dir, "envoy.yaml")})
	if problems != nil {
		t.Fatalf("render problems = %q, want none", testsupport.ProblemStrings(problems))
	}
	want := testsupport.ReadFile(t, filepath.Join("testdata", "full-before-max-request-bytes.envoy.yaml"))
	if !bytes.Equal(files[0].Bytes, want) {
		line, before, now := testsupport.FirstDifferentLine(want, files[0].Bytes)
		t.Errorf("envoy.yaml differs first on line %d:\n  v2.3.1:   %s\n  rendered: %s", line, before, now)
	}
}

// nginx and HAProxy cannot carry a method's request limit in this version, so each refuses a file whose method writes
// it, by the key and where it is written, as docs/portability.md requires of a key a target cannot carry, and writes no
// file: a limit dropped without a word would let through what the method refuses on Envoy. A limit read from a .proto
// option is refused as one written in rpc.methods, at the method's line in the .proto file, and only on the method
// that sets it: testdata/limit's GetCart, which sets none, is routed.
func TestRequestLimitRefusedByNginxAndHAProxy(t *testing.T) {
	throughOption, protoRoot := throughProto(t, "limit")
	cases := []struct {
		name, proxyfile string
		at              string // where the refusal names the key
	}{
		{name: "in rpc.methods", proxyfile: inMethods("2048"), at: "g.yaml:10:68"},
		{name: "through rpc.proto", proxyfile: throughOption, at: protoRoot + "/shop/v1/cart.proto:18:3"},
	}
	for _, target := range []struct{ name, generator string }{{"nginx", "nginx"}, {"haproxy", "HAProxy"}} {
		for _, c := range cases {
			t.Run(target.name+"/"+c.name, func(t *testing.T) {
				dir := t.TempDir()
				testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), c.proxyfile)
				files, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "out"),
					Target: target.name})
				if files != nil {
					t.Errorf("render returned files %q, want none", paths(files))
				}
				want := []string{c.at + `: "rpc.methods[].max_request_bytes" is refused by --target ` + target.name +
					": not written by this version's " + target.generator + " generator; leave max_request_bytes out, or render it for envoy"}
				if got := testsupport.ProblemStringsIn(dir, problems); !slices.Equal(got, want) {
					t.Errorf("problems = %q, want %q", got, want)
				}
			})
		}
	}
}

// In a file that writes none of the filters that wait for an answer before they pass a request on (limitProxyfile
// writes no auth, no auth.jwt and no ask_unlisted, and no rate limit either), the buffer filter is listed once, turned
// off, right before the Connect bridge, the place where Envoy 1.40.2 was measured to refuse a Connect body and a gRPC
// frame one byte past a method's limit, as in 2.4.0. Envoy refuses the entry without max_request_bytes (measured on
// Envoy 1.40.2), so it holds the smallest of the routes' values, here RemoveItem's 512 and the prefix's 5: no route the
// filter is off on reads it, and none it is on on admits more.
func TestRequestLimitListsTheBufferFilterRightBeforeTheBridge(t *testing.T) {
	filters := listAt(t, renderedTree(t, limitProxyfile(true, true)), filtersAt...)
	want := []string{"envoy.filters.http.lua", bufferFilter, "envoy.filters.http.connect_grpc_bridge", "envoy.filters.http.router"}
	got := filterNames(filters)
	if len(got) < len(want) || !slices.Equal(got[len(got)-len(want):], want) || strings.Count(strings.Join(got, " "), bufferFilter) != 1 {
		t.Errorf("the filters are %q, want them to end with %q and to hold %s once", got, want, bufferFilter)
	}
	i := slices.IndexFunc(filters, func(f any) bool { return valueAt(f, "name") == bufferFilter })
	if i < 0 {
		t.Fatalf("no filter is %s", bufferFilter)
	}
	entry := `
name: envoy.filters.http.buffer
disabled: true
typed_config:
  "@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.Buffer
  max_request_bytes: 517
`
	if d := firstDifference(decode(t, []byte(entry)), filters[i], ""); d != "" {
		t.Error(d)
	}
}

// Each method with a limit turns the filter on for its own route, with its limit and the 5 bytes of the gRPC prefix,
// which a Connect call's body gains in the bridge and a gRPC call's frame carries: a message of exactly the limit is
// served and one byte more refused (measured on Envoy 1.40.2). A method without one leaves the filter off.
func TestRequestLimitTurnsTheFilterOnPerRoute(t *testing.T) {
	want := `
- path: /shop.v1.CartService/AddItem
  buffer: {"@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute, buffer: {max_request_bytes: 2053}}
- path: /shop.v1.CartService/RemoveItem
  buffer: {"@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute, buffer: {max_request_bytes: 517}}
`
	for _, host := range listAt(t, renderedTree(t, limitProxyfile(true, true)), hostsAt...) {
		if d := firstDifference(decode(t, []byte(want)), limitedRoutes(t, host), ""); d != "" {
			t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
		}
	}
}

// limitedRoutes is each route of a virtual host that carries the buffer filter's entry, in the routes' order, as its
// path and the entry.
func limitedRoutes(t *testing.T, host any) []any {
	t.Helper()
	var limited []any
	for _, route := range listAt(t, host, "routes") {
		if entry := valueAt(route, "typed_per_filter_config", bufferFilter); entry != nil {
			limited = append(limited, map[string]any{"path": valueAt(route, "match", "path"), "buffer": entry})
		}
	}
	return limited
}

// The largest limit a method may set is 4294967290: the route's value adds the 5 bytes of the gRPC prefix, and Envoy
// reads that value as a uint32, whose largest is 4294967295. The largest renders from either source: the RPC table
// carries it as written, and the route's value decodes as the whole number 4294967295, so a value that wrapped past the
// uint32 or was written as a float such as 4.294967295e+09 fails.
func TestRequestLimitLargestValueRenders(t *testing.T) {
	throughOption, _ := throughProto(t, "limitlargest")
	cases := []struct{ name, proxyfile string }{
		{name: "in rpc.methods", proxyfile: inMethods("4294967290")},
		{name: "through rpc.proto", proxyfile: throughOption},
	}
	table := testsupport.Document{
		`[`,
		`  {"service": "shop.v1.CartService", "method": "AddItem", "action": "use", "reports": [], "max_request_bytes": 4294967290, "cluster": "cart_grpc"}`,
		`]`,
	}.String()
	routes := `
- path: /shop.v1.CartService/AddItem
  buffer: {"@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute, buffer: {max_request_bytes: 4294967295}}
`
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), c.proxyfile)
			req := Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "envoy.yaml"),
				RPCTable: filepath.Join(dir, "rpc.json")}
			files, problems := render(req)
			if problems != nil {
				t.Fatalf("render problems = %q, want none", testsupport.ProblemStringsIn(dir, problems))
			}
			if got, want := paths(files), outputs(req); !slices.Equal(got, want) {
				t.Fatalf("render returned files %q, want %q", got, want)
			}
			if got := string(files[1].Bytes); got != table {
				t.Errorf("the RPC table = %q, want %q", got, table)
			}
			hosts := listAt(t, decode(t, files[0].Bytes), hostsAt...)
			if len(hosts) == 0 {
				t.Fatal("envoy.yaml has no virtual host")
			}
			for _, host := range hosts {
				if d := firstDifference(decode(t, []byte(routes)), limitedRoutes(t, host), ""); d != "" {
					t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
				}
			}
		})
	}
}

// One above the largest is refused from either source, as a value outside the range, and no target writes a file: the
// route's value would be 4294967296, past the largest uint32. In rpc.methods the format check refuses it at the value,
// in its own words. A .proto file is outside the format, so the option's limit is refused at the option key, in the
// form of the package's other problems of the option's message, with the format check's words and bound, naming the
// method and its value because the option key is in the proxyfile and the value in a .proto file. The option's range
// starts at 0, because a method that leaves the field out reads as 0, which is no limit.
func TestRequestLimitOverTheLargestIsRefused(t *testing.T) {
	throughOption, _ := throughProto(t, "limitover")
	cases := []struct{ name, proxyfile, want string }{
		{name: "in rpc.methods", proxyfile: inMethods("4294967291"),
			want: `g.yaml:10:87: "max_request_bytes" must be a whole number from 1 to 4294967290`},
		{name: "through rpc.proto", proxyfile: throughOption,
			want: "g.yaml:9:11: the field max_request_bytes of the option's message shop.v1.Route must be a whole number " +
				"from 0 to 4294967290; shop.v1.CartService/AddItem sets 4294967291"},
	}
	for _, target := range Targets {
		for _, c := range cases {
			t.Run(target.Name+"/"+c.name, func(t *testing.T) {
				dir := t.TempDir()
				testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), c.proxyfile)
				files, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "out"),
					Target: target.Name})
				if files != nil {
					t.Errorf("render returned files %q, want none", paths(files))
				}
				if got, want := testsupport.ProblemStringsIn(dir, problems), []string{c.want}; !slices.Equal(got, want) {
					t.Errorf("problems = %q, want %q", got, want)
				}
			})
		}
	}
}

// sentToCart sends the package shop.v1 to the service cart; inMethods and throughProto give it its methods.
const sentToCart = "listen: 8000\nservices:\n  cart: {grpc: 5001}\norigins:\n  all: {hosts: [localhost]}\n" +
	"routes:\n  - rpc: {to: {\"shop.v1.*\": cart}}\n"

// inMethods is sentToCart with one method in rpc.methods, shop.v1.CartService/AddItem, whose max_request_bytes is
// limit: the key on line 10 at column 68, its value at column 87.
func inMethods(limit string) string {
	return sentToCart + "rpc:\n  methods:\n" +
		"    - {service: shop.v1.CartService, method: AddItem, action: use, max_request_bytes: " + limit + "}\n"
}

// throughProto is sentToCart with its methods read through rpc.proto, the option key on line 9 at column 11, from the
// .proto files under the tree of internal/protofiles/testdata called name. It returns the tree's absolute path too,
// which a problem in one of its files names.
func throughProto(t *testing.T, name string) (proxyfile, root string) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "protofiles", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return sentToCart + "rpc:\n  proto: {option: shop.v1.route, roots: [" + root + "]}\n", root
}

// A method with a limit takes its message in a request body only, so five routes on its path come before its own route.
// The first answers 405 to a GET, with allow: POST as HTTP requires of a 405 (RFC 9110, 15.5.6): the Connect bridge
// makes a gRPC call of a Connect GET whose message is in the query, and the buffer filter counts no byte of a request
// without a body. It matches the method GET exactly, never "not POST", so a browser's preflight OPTIONS still reaches the
// route the CORS filter answers for. The second answers 400 to a request of any other method whose path carries a
// query string, ? in :path, which the route's own path match leaves out: the bridge reads a message from the query of
// any request that ends with its headers, a POST, PUT or DELETE with no body as well (measured on Envoy 1.40.2), and no
// gRPC or Connect call with a body carries a query. The other three answer 415 to a compressed request before any
// filter reads its body: the filter counts the bytes it receives, so a compressed message under the limit could inflate
// far past it in the service. There is one for each header a caller compresses a request by, grpc-encoding for gRPC,
// content-encoding for a Connect unary call and connect-content-encoding for the Connect streaming form, each when the
// header is present and is not identity in that case. A method without a limit keeps its one route, so a GET, a query
// or a compressed call to it is served as before.
func TestRequestLimitRefusesAGetAQueryAndCompressedRequests(t *testing.T) {
	refusal := func(header string) string {
		return fmt.Sprintf(`
- name: cart-rpc
  match:
    path: /shop.v1.CartService/AddItem
    headers:
      - {name: %s, string_match: {safe_regex: {regex: %q}}}
  direct_response: {status: 415}`, header, notIdentity)
	}
	get := `
- name: cart-rpc
  match:
    path: /shop.v1.CartService/AddItem
    headers:
      - {name: ":method", string_match: {exact: GET}}
  direct_response: {status: 405}
  response_headers_to_add:
    - header: {key: allow, value: POST}`
	query := `
- name: cart-rpc
  match:
    path: /shop.v1.CartService/AddItem
    headers:
      - {name: ":path", string_match: {contains: "?"}}
  direct_response: {status: 400}`
	cases := []struct{ path, want string }{
		{path: "/shop.v1.CartService/AddItem", want: get + query + refusal("grpc-encoding") + refusal("content-encoding") +
			refusal("connect-content-encoding") + `
- name: cart-rpc
  match: {path: /shop.v1.CartService/AddItem}
`},
		{path: "/shop.v1.CartService/GetCart", want: `
- name: cart-rpc
  match: {path: /shop.v1.CartService/GetCart}
`},
	}
	// Without the bridge the routes are the same: the 415 on grpc-encoding is then all that keeps a compressed gRPC call
	// from being inflated in the service.
	for _, bridge := range []bool{true, false} {
		hosts := listAt(t, renderedTree(t, limitProxyfile(true, bridge)), hostsAt...)
		for _, c := range cases {
			t.Run(fmt.Sprintf("bridge %t%s", bridge, c.path), func(t *testing.T) {
				for _, host := range hosts {
					// Each route on the path, in the routes' order, as its name, its match, its direct answer and the
					// headers it adds to its answer.
					var got []any
					for _, route := range listAt(t, host, "routes") {
						if valueAt(route, "match", "path") == c.path {
							got = append(got, only(route, []string{"name", "match", "direct_response", "response_headers_to_add"}))
						}
					}
					if d := firstDifference(decode(t, []byte(c.want)), got, ""); d != "" {
						t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
					}
				}
			})
		}
	}
}

// notIdentity is the one matcher of each 415 route: it takes every value of the header but exactly identity, an empty
// value included. Envoy 1.40.2 matches each value of a header written more than once on its own, and an inverted exact
// match fails as soon as one value is identity, so a request that wrote identity and gzip went past it to the method's
// route; one expression that no value but identity matches refuses such a request on its gzip whichever line comes
// first (measured on Envoy 1.40.2).
const notIdentity = "^(?s:.{0,7}|.{9,}|[^i].{7}|i[^d].{6}|id[^e].{5}|ide[^n].{4}|iden[^t].{3}|ident[^i].{2}|identi[^t].|identit[^y])$"

// The expression each 415 route renders, compiled as RE2 (Go's regexp reads the syntax Envoy's safe_regex does), takes
// every value but identity: the other case, a value one letter short or long, and a list that holds identity beside
// another name are all refused.
func TestRequestLimitCompressionMatcherTakesAllButIdentity(t *testing.T) {
	values := []struct {
		value string
		taken bool
	}{
		{"identity", false},
		{"", true}, {"gzip", true}, {"br", true}, {"deflate", true},
		{"identit", true}, {"identityx", true}, {"xidentity", true}, {"Identity", true}, {"IDENTITY", true},
		{"identity,gzip", true}, {"gzip,identity", true}, {"identity, identity", true},
		{"identitys", true}, {strings.Repeat("y", 40), true},
	}
	host := listAt(t, renderedTree(t, limitProxyfile(true, true)), hostsAt...)[0]
	for _, header := range []string{"grpc-encoding", "content-encoding", "connect-content-encoding"} {
		t.Run(header, func(t *testing.T) {
			var expression string
			for _, route := range listAt(t, host, "routes") {
				if valueAt(route, "match", "path") == "/shop.v1.CartService/AddItem" && valueAt(route, "match", "headers", 0, "name") == header {
					expression, _ = valueAt(route, "match", "headers", 0, "string_match", "safe_regex", "regex").(string)
				}
			}
			if expression == "" {
				t.Fatalf("no route on /shop.v1.CartService/AddItem matches %s with a safe_regex", header)
			}
			matcher := regexp.MustCompile(expression)
			for _, v := range values {
				if got := matcher.MatchString(v.value); got != v.taken {
					t.Errorf("%s %q: taken = %t, want %t", header, v.value, got, v.taken)
				}
			}
		})
	}
}

// Each of the five routes before a limited method's own carries what the method's route carries for the filters before
// the router, and nothing for the filters after the answer is known: the same metadata, so the request is counted in the
// rpc entry's rate limit and the check is told the method's action as for the method's own call, and the same
// header_mutation entry, which writes the question for the check; no buffer, bridge or lua entry. Only the answer
// differs. A file with neither auth nor a rate limit writes neither key on any of them.
func TestRequestLimitRefusalsCarryTheMethodsRouteData(t *testing.T) {
	const checked = `listen: 8000
services:
  cart: {http: 5000, grpc: 5001}
auth: {ask: cart /check, timeout: 1s, enabled: true, when_unavailable: deny}
origins:
  all: {hosts: [localhost]}
routes:
  - rpc: {to: {"shop.v1.*": cart}, rate_limit: {requests: 40, per: 1s, by: all}}
rpc:
  methods:
    - {service: shop.v1.CartService, method: AddItem, action: use, reports: [browse], max_request_bytes: 2048}
envoy: {namespace: edge, connect_bridge: %t}
`
	const carried = `
metadata: {filter_metadata: {edge: {action: use}, edge.rate_limit: {all: rpc}}}
typed_per_filter_config:
  envoy.filters.http.header_mutation:
    "@type": type.googleapis.com/envoy.extensions.filters.http.header_mutation.v3.HeaderMutationPerRoute
    mutations:
      request_mutations:
        - {append: {header: {key: x-gateway-action, value: use}, append_action: OVERWRITE_IF_EXISTS_OR_ADD}}
        - {append: {header: {key: x-gateway-reports, value: browse}, append_action: OVERWRITE_IF_EXISTS_OR_ADD}}
`
	cases := []struct {
		name, proxyfile string
		want            string // each refusal route's metadata and typed_per_filter_config
	}{
		{name: "auth and a rate limit, the bridge on", proxyfile: fmt.Sprintf(checked, true), want: carried},
		{name: "auth and a rate limit, the bridge off", proxyfile: fmt.Sprintf(checked, false), want: carried},
		{name: "neither", proxyfile: limitProxyfile(true, true), want: "{}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, host := range listAt(t, renderedTree(t, c.proxyfile), hostsAt...) {
				var got []any
				for _, route := range listAt(t, host, "routes") {
					if valueAt(route, "match", "path") == "/shop.v1.CartService/AddItem" && valueAt(route, "direct_response") != nil {
						got = append(got, only(route, []string{"metadata", "typed_per_filter_config"}))
					}
				}
				entry := decode(t, []byte(c.want))
				if d := firstDifference([]any{entry, entry, entry, entry, entry}, got, ""); d != "" {
					t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
				}
			}
		})
	}
}

// Without the Connect bridge, in a file that writes none of the filters that wait for an answer (limitProxyfile), the
// buffer filter takes the bridge's place, right before the router, as in 2.4.0.
func TestRequestLimitWithoutTheBridgeSitsRightBeforeTheRouter(t *testing.T) {
	got := filterNames(listAt(t, renderedTree(t, limitProxyfile(true, false)), filtersAt...))
	want := []string{bufferFilter, "envoy.filters.http.router"}
	if len(got) < len(want) || !slices.Equal(got[len(got)-len(want):], want) || strings.Count(strings.Join(got, " "), bufferFilter) != 1 {
		t.Errorf("the filters are %q, want them to end with %q and to hold %s once", got, want, bufferFilter)
	}
}

// Three filters may hold a request while they wait for an answer before they pass it on: the check of an origin no list
// holds, one for each environment that writes ask_unlisted, while it asks; the token filter, while it fetches the keys
// of a URL; and ext_authz, while it asks. The buffer filter is listed right before the first of them the file writes,
// so a request over the buffer filter's value, a method's limit and the 5 bytes of the gRPC prefix or a plain route's
// limit, is answered before any of them is asked about it, and its service receives none of it. While one of them holds
// a Connect call the bridge converts, the call is counted without the prefix, so it is within that value up to 5 bytes
// over its method's limit (docs/limits.md, "Before the filters that wait"). What Envoy 1.40.2 answers, that bound
// included, is the battery's scenario "a method's request limit". The rate limit, CORS and RBAC the filter then comes
// after in a file with ask_unlisted answer a refused request once its body is read. Each row is the whole list, so a
// filter moved anywhere else, or a second buffer filter, fails it. Every file below has a rate limit and the bridge, so
// the rows also show the filter after the rate limit when no origin check comes first.
func TestRequestLimitListsTheBufferFilterBeforeTheFirstFilterThatWaits(t *testing.T) {
	cases := []struct {
		name      string
		proxyfile string
		want      []string
	}{
		{name: "auth.ask alone: right before ext_authz, after the rate limit", proxyfile: placeProxyfile(true, false),
			want: []string{"envoy.filters.http.set_metadata", "envoy.filters.http.header_mutation", "envoy.filters.http.rbac",
				"envoy.filters.http.cors", "envoy.filters.http.local_ratelimit", bufferFilter, "envoy.filters.http.ext_authz",
				"envoy.filters.http.lua", "envoy.filters.http.connect_grpc_bridge", "envoy.filters.http.router"}},
		{name: "auth.jwt alone: right before the token filter", proxyfile: placeProxyfile(false, true),
			want: []string{"envoy.filters.http.header_mutation", "envoy.filters.http.rbac", "envoy.filters.http.cors",
				"envoy.filters.http.local_ratelimit", bufferFilter, "envoy.filters.http.jwt_authn", "envoy.filters.http.lua",
				"envoy.filters.http.connect_grpc_bridge", "envoy.filters.http.router"}},
		{name: "auth.ask and auth.jwt: right before the token filter", proxyfile: placeProxyfile(true, true),
			want: []string{"envoy.filters.http.set_metadata", "envoy.filters.http.header_mutation", "envoy.filters.http.rbac",
				"envoy.filters.http.cors", "envoy.filters.http.local_ratelimit", bufferFilter, "envoy.filters.http.jwt_authn",
				"envoy.filters.http.ext_authz", "envoy.filters.http.lua", "envoy.filters.http.connect_grpc_bridge",
				"envoy.filters.http.router"}},
		{name: "ask_unlisted in two environments with auth.ask and auth.jwt: right before the first origin check",
			proxyfile: placeProxyfile(true, true, "live", "test"),
			want: []string{"envoy.filters.http.set_metadata", "envoy.filters.http.header_mutation", bufferFilter,
				"ask_unlisted:live", "ask_unlisted:test", "envoy.filters.http.rbac", "envoy.filters.http.cors",
				"envoy.filters.http.local_ratelimit", "envoy.filters.http.jwt_authn", "envoy.filters.http.ext_authz",
				"envoy.filters.http.lua", "envoy.filters.http.connect_grpc_bridge", "envoy.filters.http.router"}},
		{name: "ask_unlisted alone: right before the origin check", proxyfile: placeProxyfile(false, false, "live"),
			want: []string{"envoy.filters.http.header_mutation", bufferFilter, "ask_unlisted:live", "envoy.filters.http.rbac",
				"envoy.filters.http.cors", "envoy.filters.http.local_ratelimit", "envoy.filters.http.lua",
				"envoy.filters.http.connect_grpc_bridge", "envoy.filters.http.router"}},
		{name: "none of them: right before the bridge, after the rate limit, as in 2.4.0", proxyfile: placeProxyfile(false, false),
			want: []string{"envoy.filters.http.header_mutation", "envoy.filters.http.rbac", "envoy.filters.http.cors",
				"envoy.filters.http.local_ratelimit", "envoy.filters.http.lua", bufferFilter,
				"envoy.filters.http.connect_grpc_bridge", "envoy.filters.http.router"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := filterNames(listAt(t, renderedTree(t, c.proxyfile), filtersAt...)); !slices.Equal(got, c.want) {
				t.Errorf("the filters are %q, want %q", got, c.want)
			}
		})
	}
}

// placeProxyfile is a gateway whose service cart answers the package shop.v1 over gRPC, through an rpc entry with a rate
// limit and the Connect bridge, and whose method AddItem writes max_request_bytes 2048. ask adds the auth check, asked
// of accounts at /check, and jwt the token filter, whose keys are at a URL. Without unlisted, its one environment, all,
// admits one origin by its list; with unlisted, each environment it names, in that order and each on a host of its own,
// does, and puts an origin its list does not hold to accounts at /origin.
func placeProxyfile(ask, jwt bool, unlisted ...string) string {
	var b strings.Builder
	b.WriteString("listen: 8000\nservices:\n  cart: {grpc: 5001}\n  accounts: {http: 7070}\n")
	if ask || jwt {
		b.WriteString("auth:\n")
	}
	if ask {
		b.WriteString("  ask: accounts /check\n  timeout: 1s\n  enabled: true\n  when_unavailable: deny\n")
	}
	if jwt {
		b.WriteString("  jwt: {issuer: \"https://login.example.com\", audiences: [api.example.com], keys: \"https://login.example.com/jwks.json\"}\n")
	}
	b.WriteString("origins:\n")
	if len(unlisted) == 0 {
		b.WriteString("  all: {hosts: [localhost], origins: [\"http://localhost:3000\"]}\n")
	}
	for _, environment := range unlisted {
		fmt.Fprintf(&b, "  %[1]s:\n    hosts: [api.%[1]s.example.com]\n    origins: [\"https://www.%[1]s.example.com\"]\n", environment)
		b.WriteString("    ask_unlisted: accounts /origin\n")
	}
	b.WriteString("routes:\n  - rpc: {to: {\"shop.v1.*\": cart}, rate_limit: {requests: 40, per: 1s, by: all}}\n")
	b.WriteString("rpc:\n  methods:\n    - {service: shop.v1.CartService, method: AddItem, action: use, max_request_bytes: 2048}\n")
	b.WriteString("envoy: {connect_bridge: true}\n")
	return b.String()
}

// A method's limit holds on its own route only, so a route written before the rpc entry that takes the method's path
// would serve every call to it with no limit: Envoy picks the first route that matches. Such a file is refused, by the
// route, naming the method, whatever the route's other conditions and wherever the limit is written; a method without
// a limit is not named. A route before the entry that takes no limited path, and the same route after the entry, are
// not refused.
func TestRequestLimitRefusesARouteBeforeTheEntryThatTakesItsPath(t *testing.T) {
	const head = "listen: 8000\nservices:\n  cart: {http: 5000, grpc: 5001}\norigins:\n  all: {hosts: [localhost]}\nroutes:\n"
	const entry = "  - rpc: {to: {\"shop.v1.*\": cart}}\n"
	const methods = "rpc:\n  methods:\n    - {service: shop.v1.CartService, method: AddItem, max_request_bytes: 2048}\n" +
		"    - {service: shop.v1.CartService, method: GetCart}\n"
	const covering = "  - {name: cart, prefix: /shop.v1.CartService/, to: cart}\n"
	// The route on line 7, the first of routes.
	const refusal = `g.yaml:7:5: route "cart" is written before the rpc entry and takes the path of shop.v1.CartService/AddItem, ` +
		"so that method's max_request_bytes would not apply; write the route after the rpc entry"
	protoRoot, err := filepath.Abs(filepath.Join("..", "protofiles", "testdata", "limit"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, proxyfile string
		methodsFile     string // written to m.json and given as --rpc-methods when not empty
		want            []string
	}{
		{name: "a prefix of the service", proxyfile: head + covering + entry + methods, want: []string{refusal}},
		{name: "the prefix /", proxyfile: head + "  - {name: cart, prefix: /, to: cart}\n" + entry + methods, want: []string{refusal}},
		{name: "the method's path", proxyfile: head + "  - {name: cart, path: /shop.v1.CartService/AddItem, to: cart}\n" + entry + methods,
			want: []string{refusal}},
		{name: "a pattern", proxyfile: head + "  - {name: cart, pattern: \"/shop[.]v1[.]CartService/[A-Za-z]+\", to: cart}\n" + entry + methods,
			want: []string{refusal}},
		{name: "a prefix of the service with a method", proxyfile: head + "  - {name: cart, prefix: /shop.v1.CartService/, method: POST, to: cart}\n" +
			entry + methods, want: []string{refusal}},
		{name: "the limit in a methods file", proxyfile: head + covering + entry,
			methodsFile: `[{"service": "shop.v1.CartService", "method": "AddItem", "max_request_bytes": 2048}, {"service": "shop.v1.CartService", "method": "GetCart"}]`,
			want:        []string{refusal}},
		{name: "the limit in a .proto option", proxyfile: head + covering + entry +
			"rpc:\n  proto: {option: shop.v1.route, roots: [" + protoRoot + "]}\n", want: []string{refusal}},
		{name: "a route before the entry that takes no method's path", proxyfile: head + "  - {name: static, prefix: /static/, to: cart}\n" +
			entry + methods},
		{name: "the same route after the entry", proxyfile: head + entry + covering + methods},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			req := Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "envoy.yaml")}
			testsupport.WriteFile(t, req.Proxyfile, c.proxyfile)
			if c.methodsFile != "" {
				req.RPCMethods = filepath.Join(dir, "m.json")
				testsupport.WriteFile(t, req.RPCMethods, c.methodsFile)
			}
			files, problems := render(req)
			if got := testsupport.ProblemStringsIn(dir, problems); !slices.Equal(got, c.want) {
				t.Errorf("problems = %q, want %q", got, c.want)
			}
			if wantFiles := c.want == nil; (files != nil) != wantFiles {
				t.Errorf("render returned files %q, want files: %t", paths(files), wantFiles)
			}
		})
	}
}

// A route before an rpc entry none of whose methods writes a limit is not refused, and the file renders the bytes it
// rendered before the rule: testdata/route-before-rpc-entry.envoy.yaml, written by go run ./cmd/proxyfile render from
// testdata/route-before-rpc-entry.yaml at the commit before the rule, 940904a.
func TestARouteBeforeAnEntryWithoutALimitRendersAsBefore(t *testing.T) {
	dir := t.TempDir()
	files, problems := render(Request{Proxyfile: filepath.Join("testdata", "route-before-rpc-entry.yaml"), Out: filepath.Join(dir, "envoy.yaml")})
	if problems != nil {
		t.Fatalf("render problems = %q, want none", testsupport.ProblemStrings(problems))
	}
	want := testsupport.ReadFile(t, filepath.Join("testdata", "route-before-rpc-entry.envoy.yaml"))
	if !bytes.Equal(files[0].Bytes, want) {
		line, before, now := testsupport.FirstDifferentLine(want, files[0].Bytes)
		t.Errorf("envoy.yaml differs first on line %d:\n  before:   %s\n  rendered: %s", line, before, now)
	}
}

// A file whose methods write no limit writes no buffer filter at all, neither on the listener nor on a route: its
// filters are those it had before the key, the bridge and its Lua filter last before the router.
func TestNoLimitNoBufferFilter(t *testing.T) {
	envoy := renderedEnvoy(t, limitProxyfile(false, true))
	want := []string{"envoy.filters.http.lua", "envoy.filters.http.connect_grpc_bridge", "envoy.filters.http.router"}
	if got := filterNames(listAt(t, decode(t, envoy), filtersAt...)); len(got) < len(want) || !slices.Equal(got[len(got)-len(want):], want) {
		t.Fatalf("the filters are %q, want them to end with %q", got, want)
	}
	for _, text := range []string{bufferFilter, "envoy.extensions.filters.http.buffer."} {
		if n := bytes.Count(envoy, []byte(text)); n != 0 {
			t.Errorf("envoy.yaml holds %s %d times, want none", text, n)
		}
	}
}

// bufferFilter is the name of Envoy's buffer filter, under which the listener lists it and a route turns it on.
const bufferFilter = "envoy.filters.http.buffer"

// filtersAt is the path of the HTTP filters of an Envoy tree, and hostsAt that of its virtual hosts.
var (
	filtersAt = []any{"static_resources", "listeners", 0, "filter_chains", 0, "filters", 0, "typed_config", "http_filters"}
	hostsAt   = []any{"static_resources", "listeners", 0, "filter_chains", 0, "filters", 0, "typed_config", "route_config", "virtual_hosts"}
)

// filterNames is the name of each HTTP filter, in the listener's order.
func filterNames(filters []any) []string {
	var found []string
	for _, f := range filters {
		name, _ := valueAt(f, "name").(string)
		found = append(found, name)
	}
	return found
}

// limitProxyfile is a gateway whose one service, cart, answers the package shop.v1 over gRPC, with three methods:
// AddItem, which writes max_request_bytes 2048 with limits, RemoveItem, 512 with limits, and GetCart, which writes
// none. bridge is the file's envoy.connect_bridge.
func limitProxyfile(limits, bridge bool) string {
	limit := func(n int) string {
		if !limits {
			return ""
		}
		return fmt.Sprintf(", max_request_bytes: %d", n)
	}
	var b strings.Builder
	b.WriteString("listen: 8000\nservices:\n  cart: {grpc: 5001}\n")
	b.WriteString("origins:\n  all: {hosts: [localhost], origins: [\"http://localhost:3000\"]}\n")
	b.WriteString("routes:\n  - rpc: {to: {\"shop.v1.*\": cart}}\n")
	b.WriteString("rpc:\n  methods:\n")
	fmt.Fprintf(&b, "    - {service: shop.v1.CartService, method: AddItem, action: use%s}\n", limit(2048))
	fmt.Fprintf(&b, "    - {service: shop.v1.CartService, method: RemoveItem%s}\n", limit(512))
	b.WriteString("    - {service: shop.v1.CartService, method: GetCart}\n")
	fmt.Fprintf(&b, "envoy: {connect_bridge: %t}\n", bridge)
	return b.String()
}
