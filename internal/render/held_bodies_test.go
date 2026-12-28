package render

import (
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/kitecorp/proxyfile/v2/internal/testsupport"
)

// heldBlock is an envoy block with a budget of held bodies, which sizes and durations of the rows below fit in.
const heldBlock = "envoy: {held_bodies: {size: 32MiB, refill: 256KiB, time: 60s}, connect_bridge: true}\n"

// withBudget is a proxyfile of placeProxyfile or limitProxyfile with the budget in its envoy block.
func withBudget(proxyfile string) string {
	return string(bytes.Replace([]byte(proxyfile), []byte("envoy: {connect_bridge: true}\n"), []byte(heldBlock), 1))
}

// The budget is charged before anything holds a body: right before the buffer filter, and in the place that filter has
// when no route writes a limit. So with ask_unlisted it comes before CORS and without it after CORS and the rate limit.
// The filter that keeps timeouts.request is always the last before the router.
func TestHeldBodiesPlace(t *testing.T) {
	cases := []struct {
		name, proxyfile string
		want            []string
	}{
		{name: "with ask_unlisted: before the origin check and CORS", proxyfile: placeProxyfile(false, false, "live"),
			want: []string{"envoy.filters.http.header_mutation", "held_bodies", bufferFilter, "ask_unlisted:live", "envoy.filters.http.rbac",
				"envoy.filters.http.cors", "envoy.filters.http.local_ratelimit", "envoy.filters.http.lua",
				"envoy.filters.http.connect_grpc_bridge", "held_bodies_timeout", "envoy.filters.http.router"}},
		{name: "with a rate limit and an auth check: after the first and before the second", proxyfile: placeProxyfile(true, false),
			want: []string{"envoy.filters.http.set_metadata", "envoy.filters.http.header_mutation", "envoy.filters.http.rbac",
				"envoy.filters.http.cors", "envoy.filters.http.local_ratelimit", "held_bodies", bufferFilter, "envoy.filters.http.ext_authz",
				"envoy.filters.http.lua", "envoy.filters.http.connect_grpc_bridge", "held_bodies_timeout", "envoy.filters.http.router"}},
		{name: "with no limit, and so no buffer filter: before the bridge", proxyfile: limitProxyfile(false, true),
			want: []string{"envoy.filters.http.header_mutation", "envoy.filters.http.rbac", "envoy.filters.http.cors", "envoy.filters.http.lua",
				"held_bodies", "envoy.filters.http.connect_grpc_bridge", "held_bodies_timeout", "envoy.filters.http.router"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := filterNames(listAt(t, renderedTree(t, withBudget(c.proxyfile)), filtersAt...)); !slices.Equal(got, c.want) {
				t.Errorf("the filters are %q, want %q", got, c.want)
			}
		})
	}
}

// heldGateway has a route of each kind the budget charges apart: a route and a method with a limit, a route whose limit
// is under the smallest charge, and a method with none, which the bridge covers. The route web is not covered.
const heldGateway = `listen: 8000
services:
  shop: {http: 8080, grpc: 8081}
timeouts: {request: %s}
origins:
  all: {hosts: [localhost]}
routes:
  - {name: upload, prefix: /upload, to: shop, max_request_bytes: 65536}
  - {name: small, prefix: /small, to: shop, max_request_bytes: 2048}
  - rpc: {to: {"shop.v1.*": shop}}
  - {name: web, prefix: /, to: shop}
rpc:
  methods:
    - {service: shop.v1.CartService, method: AddItem, max_request_bytes: 65536}
    - {service: shop.v1.CartService, method: GetCart}
`

// What each kind of request to each kind of route is charged. Exactly one charge must match a request: with none it
// passes for free, and with two it is charged twice. The battery's rows of held bodies measure the main ones on Envoy;
// here are the edges of each range and the charges of a route without a limit over each protocol.
func TestHeldBodiesCharges(t *testing.T) {
	tree := renderedTree(t, fmt.Sprintf(heldGateway, "2s")+heldBlock)
	const chunked, none = "chunked", ""
	cases := []struct {
		route, protocol, length string // length is what the request declares, or chunked or none
		want                    int
	}{
		{"upload", "HTTP/1.1", none, 8192},
		{"upload", "HTTP/1.1", chunked, 65536},
		{"upload", "HTTP/2", none, 65536},
		{"upload", "HTTP/1.1", "0", 8192},
		{"upload", "HTTP/1.1", "8192", 8192},
		{"upload", "HTTP/1.1", "8193", 8193},
		{"upload", "HTTP/2", "65536", 65536},
		{"upload", "HTTP/1.1", "65537", 65536},
		{"upload", "HTTP/2", "9223372036854775807", 65536},
		// A method's limit is held with the 5 bytes of the gRPC prefix.
		{"/shop.v1.CartService/AddItem", "HTTP/1.1", chunked, 65541},
		{"small", "HTTP/1.1", chunked, 8192},
		{"small", "HTTP/2", none, 8192},
		{"small", "HTTP/1.1", "2000000000", 8192},
		{"/shop.v1.CartService/GetCart", "HTTP/1.1", chunked, 1048576},
		{"/shop.v1.CartService/GetCart", "HTTP/1.1", "8388608", 1048576},
		{"/shop.v1.CartService/GetCart", "HTTP/2", "8388608", 8388608},
		{"/shop.v1.CartService/GetCart", "HTTP/2", "16777217", 16777216},
		{"/shop.v1.CartService/GetCart", "HTTP/2", none, 16777216},
	}
	for _, c := range cases {
		t.Run(c.route+" "+c.protocol+" "+c.length, func(t *testing.T) {
			headers := map[string]string{":method": "POST", "x-gateway-protocol": c.protocol}
			switch c.length {
			case none:
			case chunked:
				headers["x-gateway-body"] = "chunked"
			default:
				headers["content-length"] = c.length
			}
			// Each charge is written twice, for an IPv4 and an IPv6 client.
			if got, want := chargesOf(t, tree, c.route, headers), []int{c.want, c.want}; !slices.Equal(got, want) {
				t.Errorf("charged %v, want %v", got, want)
			}
		})
	}
	t.Run("a route with no limit", func(t *testing.T) {
		if got := chargesOf(t, tree, "web", map[string]string{":method": "POST", "x-gateway-body": "chunked"}); got != nil {
			t.Errorf("charged %v, want nothing", got)
		}
	})
}

// chargesOf returns what the budget's filter in tree takes for a request with headers to the route heldRoute finds for
// route: a number for each of the filter's rate_limits whose metadata key the route carries and whose header matchers
// all match, in Envoy's reading of the forms the filter writes (route_components.proto, HeaderMatcher).
func chargesOf(t *testing.T, tree any, route string, headers map[string]string) []int {
	t.Helper()
	metadata := valueAt(heldRoute(t, tree, route), "metadata", "filter_metadata", "proxyfile.held_bodies")
	filters := listAt(t, tree, filtersAt...)
	i := slices.IndexFunc(filters, func(f any) bool { return valueAt(f, "name") == "held_bodies" })
	if i < 0 {
		t.Fatal("no filter held_bodies")
	}
	var charged []int
	for _, limit := range listAt(t, filters[i], "typed_config", "rate_limits") {
		key, _ := valueAt(limit, "actions", 0, "metadata", "metadata_key", "path", 0, "key").(string)
		if valueAt(metadata, key) == nil {
			continue
		}
		matches := !slices.ContainsFunc(listAt(t, limit, "actions", 1, "header_value_match", "headers"), func(m any) bool {
			return !headerMatches(t, m, headers)
		})
		if !matches {
			continue
		}
		if number, ok := valueAt(limit, "hits_addend", "number").(int); ok {
			charged = append(charged, number)
			continue
		}
		if got := valueAt(limit, "hits_addend", "format"); got != "%REQ(content-length)%" {
			t.Fatalf("a charge of %v", got)
		}
		length, err := strconv.Atoi(headers["content-length"])
		if err != nil {
			t.Fatalf("a charge by the length of a request that declares %q", headers["content-length"])
		}
		charged = append(charged, length)
	}
	return charged
}

func headerMatches(t *testing.T, matcher any, headers map[string]string) bool {
	t.Helper()
	name, _ := valueAt(matcher, "name").(string)
	value, present := headers[name]
	inverted := valueAt(matcher, "invert_match") == true
	switch {
	case valueAt(matcher, "present_match") == true:
		return present != inverted
	case !present && valueAt(matcher, "treat_missing_header_as_empty") != true:
		return false
	}
	if exact, ok := valueAt(matcher, "string_match", "exact").(string); ok {
		return (value == exact) != inverted
	}
	start, startOK := valueAt(matcher, "range_match", "start").(int)
	end, endOK := valueAt(matcher, "range_match", "end").(int)
	if !startOK || !endOK {
		t.Fatalf("a matcher of a form this test does not read: %v", matcher)
	}
	n, err := strconv.Atoi(value)
	return (err == nil && start <= n && n < end) != inverted
}

// heldRoute is the route of the first virtual host of tree named name or, for a method, whose name its rpc entry's other
// methods share, the one that sends the path name to a service: the routes before it refuse forms of the call.
func heldRoute(t *testing.T, tree any, name string) any {
	t.Helper()
	routes := listAt(t, tree, slices.Concat(hostsAt, []any{0, "routes"})...)
	i := slices.IndexFunc(routes, func(r any) bool {
		return valueAt(r, "name") == name || valueAt(r, "match", "path") == name && valueAt(r, "route") != nil
	})
	if i < 0 {
		t.Fatalf("no route %q", name)
	}
	return routes[i]
}

// A covered route keeps Envoy's default of 15 s when the file writes no timeouts.request. The battery's rows measure a
// written one and none, and no row of it waits 15 s.
func TestHeldBodiesKeepTheDefaultRequestTimeout(t *testing.T) {
	proxyfile := bytes.Replace([]byte(heldGateway), []byte("timeouts: {request: %s}\n"), nil, 1)
	route := heldRoute(t, renderedTree(t, string(proxyfile)+heldBlock), "upload")
	got := valueAt(route, "typed_per_filter_config", "held_bodies_timeout", "mutations", "request_mutations", 0, "append", "header")
	want := decode(t, []byte(`{key: x-envoy-upstream-rq-timeout-ms, value: "15000"}`))
	if d := firstDifference(want, got, ""); d != "" {
		t.Error(d)
	}
}

// A budget that could never admit one of the routes' requests is refused, at the size, and a limit above what Envoy
// counts for one request at the key.
func TestHeldBodiesRefused(t *testing.T) {
	const gateway = "listen: 8000\nservices:\n  shop: {http: 8080, grpc: 8081}\norigins:\n  all: {hosts: [localhost]}\nroutes:\n"
	pay := func(limit int, size string) string {
		return fmt.Sprintf("%s  - {name: pay, prefix: /pay, to: shop, max_request_bytes: %d}\nenvoy: {held_bodies: {size: %s, refill: 1KiB, time: 60s}}\n",
			gateway, limit, size)
	}
	cases := []struct {
		name, proxyfile string
		want            []string // nil when the file renders
	}{
		{name: "a budget of exactly a route's limit", proxyfile: pay(1048576, "1MiB")},
		{name: "a budget under a route's limit", proxyfile: pay(1048576, "1023KiB"),
			want: []string{`g.yaml:8:29: envoy.held_bodies.size must be at least 1048576 bytes, the most one request to route "pay" is charged; ` +
				`write a larger size, or a smaller max_request_bytes`}},
		{name: "a budget under the smallest charge", proxyfile: pay(2048, "4KiB"),
			want: []string{`g.yaml:8:29: envoy.held_bodies.size must be at least 8192 bytes, the most one request to route "pay" is charged; ` +
				`write a larger size`}},
		{name: "a budget under what a method without a limit holds",
			proxyfile: gateway + "  - rpc: {to: {\"shop.v1.*\": shop}}\nrpc:\n  methods:\n    - {service: shop.v1.CartService, method: List}\n" +
				"envoy: {held_bodies: {size: 15MiB, refill: 1KiB, time: 60s}}\n",
			want: []string{`g.yaml:11:29: envoy.held_bodies.size must be at least 16MiB: the method shop.v1.CartService/List has no max_request_bytes, ` +
				`so one HTTP/2 request to it can make Envoy hold that much; write a larger size, or max_request_bytes on the method`}},
		{name: "a limit above what Envoy counts for one request", proxyfile: pay(1000000001, "2GiB"),
			want: []string{`g.yaml:8:9: envoy.held_bodies cannot count route "pay": the most one request to it is charged is above what Envoy counts for one request, ` +
				`1000000000 bytes; write a smaller max_request_bytes, or leave envoy.held_bodies out`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), c.proxyfile)
			_, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "envoy.yaml")})
			if got := testsupport.ProblemStringsIn(dir, problems); !slices.Equal(got, c.want) {
				t.Errorf("problems = %q, want %q", got, c.want)
			}
		})
	}
}

// In a file with no covered route the key changes no byte of the Envoy output. The other two targets read nothing of the
// envoy block, which TestReadLeavesTheEnvoyBlockToEnvoy holds for this key too.
func TestHeldBodiesWithNoCoveredRouteRenderAsWithout(t *testing.T) {
	without := limitProxyfile(false, false)
	with := string(bytes.Replace([]byte(without), []byte("envoy: {"), []byte("envoy: {held_bodies: {size: 1KiB, refill: 1KiB, time: 1s}, "), 1))
	if with == without {
		t.Fatal("the key was not added")
	}
	if want, got := renderedEnvoy(t, without), renderedEnvoy(t, with); !bytes.Equal(got, want) {
		line, before, after := testsupport.FirstDifferentLine(want, got)
		t.Errorf("envoy.yaml differs first on line %d:\n  without: %s\n  with:    %s", line, before, after)
	}
}
