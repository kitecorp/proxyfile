package render

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kitecorp/proxyfile/v2/internal/testsupport"
)

// A plain route may limit the body a caller sends it, routes[].max_request_bytes: the largest body, in bytes as the
// proxy receives it, the route passes to its service. The Envoy output turns on the buffer filter on that route with the
// value as written, with no gRPC prefix added, and refuses no form of request beyond the 413 of a body over it. These
// tests hold the file's parts; what Envoy answers with them (a body of exactly the limit served whole, one byte more
// refused, by its length or chunked, and a body sent with content-encoding passed on as sent) is the conformance
// battery's scenario "a route's request limit" (conformance/scenarios_test.go), run on Envoy 1.40.2.

// The route that writes the key turns the filter on with its value exactly, in each form of the file, and a route that
// writes none leaves it off. The listener lists the filter once, turned off, with that value, and since the file has
// none of the filters that wait for an answer, right before the router.
func TestRouteRequestLimitTurnsTheFilterOnForItsRoute(t *testing.T) {
	routes := `
- name: uploads
  buffer: {"@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute, buffer: {max_request_bytes: 2048}}
`
	entry := `
name: envoy.filters.http.buffer
disabled: true
typed_config:
  "@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.Buffer
  max_request_bytes: 2048
`
	wantFilters := []string{"envoy.filters.http.header_mutation", "envoy.filters.http.rbac", "envoy.filters.http.cors", bufferFilter,
		"envoy.filters.http.router"}
	for _, form := range []struct{ file, proxyfile string }{
		{file: "g.yaml", proxyfile: routeLimitYAML(2048)},
		{file: "Proxyfile", proxyfile: routeLimitHOCON(2048)},
	} {
		t.Run(form.file, func(t *testing.T) {
			tree := decode(t, renderedEnvoyFrom(t, form.file, form.proxyfile))
			hosts := listAt(t, tree, hostsAt...)
			if len(hosts) == 0 {
				t.Fatal("envoy.yaml has no virtual host")
			}
			for _, host := range hosts {
				if d := firstDifference(decode(t, []byte(routes)), namedLimitedRoutes(t, host), ""); d != "" {
					t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
				}
			}
			filters := listAt(t, tree, filtersAt...)
			if got := filterNames(filters); !slices.Equal(got, wantFilters) {
				t.Fatalf("the filters are %q, want %q", got, wantFilters)
			}
			if d := firstDifference(decode(t, []byte(entry)), filters[3], ""); d != "" {
				t.Error(d)
			}
		})
	}
}

// The listener's one entry holds the smallest value any route turns the filter on with: a method's limit and the 5
// bytes of the gRPC prefix, or a plain route's limit as written. Each route keeps its own value, the method's route its
// limit and 5, the plain route its limit alone.
func TestRouteRequestLimitBesideAMethodsLimit(t *testing.T) {
	cases := []struct {
		name                 string
		routeLimit, listener int
	}{
		// 2,050 is under the method's 2,053 and over its 2,048, so a plain route given the 5 bytes too would read 2,055.
		{name: "the plain route's limit is the smaller", routeLimit: 2050, listener: 2050},
		{name: "the method's limit and its prefix are the smaller", routeLimit: 4096, listener: 2053},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tree := renderedTree(t, withMethodLimit(c.routeLimit))
			routes := fmt.Sprintf(`
- name: app-rpc
  buffer: {"@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute, buffer: {max_request_bytes: 2053}}
- name: uploads
  buffer: {"@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute, buffer: {max_request_bytes: %d}}
`, c.routeLimit)
			for _, host := range listAt(t, tree, hostsAt...) {
				if d := firstDifference(decode(t, []byte(routes)), namedLimitedRoutes(t, host), ""); d != "" {
					t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
				}
			}
			var listener []any
			for _, filter := range listAt(t, tree, filtersAt...) {
				if valueAt(filter, "name") == bufferFilter {
					listener = append(listener, valueAt(filter, "typed_config", "max_request_bytes"))
				}
			}
			if want := []any{c.listener}; !slices.Equal(listener, want) {
				t.Errorf("the listener's buffer entries hold max_request_bytes %v, want %v", listener, want)
			}
		})
	}
}

// A plain route's limit turns on the buffer filter for the route and leaves the route's token filter and auth check as
// the route writes them: a limited route that does not write auth: off keeps both on, so its per-route configuration is
// the buffer entry alone, and a limited route that writes auth: off turns both off beside the buffer entry. The two
// share the route's one typed_per_filter_config, so a limit that turned the checks off with it would pass every
// request to that route unchecked. What Envoy answers on such a route is the conformance battery's scenario "a route's
// request limit" on conformance/testdata/route-limit.yaml.
func TestRouteRequestLimitLeavesTheRoutesOwnFiltersOn(t *testing.T) {
	tree := renderedTree(t, `listen: 8000
services:
  app: {http: 3000}
  accounts: {http: 7070}
auth:
  ask: accounts /check
  timeout: 1s
  enabled: true
  when_unavailable: deny
  jwt: {issuer: "https://login.example.com", audiences: [api.example.com], keys: "https://login.example.com/jwks.json"}
origins:
  all: {hosts: [localhost]}
routes:
  - {name: uploads, path: /uploads, method: POST, to: app, max_request_bytes: 2048}
  - {name: hooks, path: /hooks, method: POST, to: app, auth: off, max_request_bytes: 1024}
  - {name: app, prefix: /, to: app}
`)
	want := decode(t, []byte(`
uploads:
  envoy.filters.http.buffer:
    "@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute
    buffer: {max_request_bytes: 2048}
hooks:
  envoy.filters.http.buffer:
    "@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute
    buffer: {max_request_bytes: 1024}
  envoy.filters.http.jwt_authn:
    "@type": type.googleapis.com/envoy.extensions.filters.http.jwt_authn.v3.PerRouteConfig
    disabled: true
  envoy.filters.http.ext_authz:
    "@type": type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthzPerRoute
    disabled: true
`))
	hosts := listAt(t, tree, hostsAt...)
	if len(hosts) == 0 {
		t.Fatal("envoy.yaml has no virtual host")
	}
	for _, host := range hosts {
		got := map[string]any{}
		for _, route := range listAt(t, host, "routes") {
			if name := valueAt(route, "name"); name == "uploads" || name == "hooks" {
				got[name.(string)] = valueAt(route, "typed_per_filter_config")
			}
		}
		if d := firstDifference(want, got, ""); d != "" {
			t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
		}
	}
}

// The largest limit a plain route may set is 4294967295, the largest uint32, which Envoy reads the value as: a plain
// route adds no prefix. It renders as that whole number on the route and on the listener, so a value that wrapped past
// the uint32 or was written as a float such as 4.294967295e+09 fails.
func TestRouteRequestLimitLargestValueRenders(t *testing.T) {
	tree := renderedTree(t, routeLimitYAML(4294967295))
	routes := `
- name: uploads
  buffer: {"@type": type.googleapis.com/envoy.extensions.filters.http.buffer.v3.BufferPerRoute, buffer: {max_request_bytes: 4294967295}}
`
	for _, host := range listAt(t, tree, hostsAt...) {
		if d := firstDifference(decode(t, []byte(routes)), namedLimitedRoutes(t, host), ""); d != "" {
			t.Errorf("virtual host %v: %s", valueAt(host, "name"), d)
		}
	}
	var listener []any
	for _, filter := range listAt(t, tree, filtersAt...) {
		if valueAt(filter, "name") == bufferFilter {
			listener = append(listener, valueAt(filter, "typed_config", "max_request_bytes"))
		}
	}
	if want := []any{4294967295}; !slices.Equal(listener, want) {
		t.Errorf("the listener's buffer entries hold max_request_bytes %v, want %v", listener, want)
	}
}

// nginx and HAProxy cannot carry a route's request limit in this version, so each refuses a file whose route writes it,
// by the key and where it is written, with the words of a method's limit, and writes no file: a limit dropped without a
// word would pass a body the route refuses on Envoy.
func TestRouteRequestLimitRefusedByNginxAndHAProxy(t *testing.T) {
	for _, target := range []struct{ name, generator string }{{"nginx", "nginx"}, {"haproxy", "HAProxy"}} {
		t.Run(target.name, func(t *testing.T) {
			dir := t.TempDir()
			testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), routeLimitYAML(2048))
			files, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "out"), Target: target.name})
			if files != nil {
				t.Errorf("render returned files %q, want none", paths(files))
			}
			// The key is on line 7 at column 60.
			want := []string{`g.yaml:7:60: "routes[].max_request_bytes" is refused by --target ` + target.name +
				": not written by this version's " + target.generator + " generator; leave max_request_bytes out, or render it for envoy"}
			if got := testsupport.ProblemStringsIn(dir, problems); !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		})
	}
}

// routeLimitYAML is a gateway with one HTTP service, app, and two plain routes: uploads, a POST to /uploads, whose
// max_request_bytes is limit, the key on line 7 at column 60, and app, the prefix /, which writes none.
func routeLimitYAML(limit int) string {
	return fmt.Sprintf(`listen: 8000
services:
  app: {http: 3000}
origins:
  all: {hosts: [localhost]}
routes:
  - {name: uploads, path: /uploads, method: POST, to: app, max_request_bytes: %d}
  - {name: app, prefix: /, to: app}
`, limit)
}

// routeLimitHOCON is routeLimitYAML written in HOCON.
func routeLimitHOCON(limit int) string {
	return fmt.Sprintf(`listen = 8000
services { app { http = 3000 } }
origins { all { hosts = [localhost] } }
routes = [
  { name = uploads, path = /uploads, method = POST, to = app, max_request_bytes = %d }
  { name = app, prefix = /, to = app }
]
`, limit)
}

// withMethodLimit is routeLimitYAML's two routes after an rpc entry that sends the package shop.v1 to app's gRPC port,
// whose method shop.v1.CartService/AddItem writes max_request_bytes 2048 and whose route is named app-rpc, with the
// limit of uploads routeLimit.
func withMethodLimit(routeLimit int) string {
	proxyfile := strings.Replace(routeLimitYAML(routeLimit), "app: {http: 3000}", "app: {http: 3000, grpc: 5001}", 1)
	proxyfile = strings.Replace(proxyfile, "routes:\n", "routes:\n  - rpc: {to: {\"shop.v1.*\": app}}\n", 1)
	return proxyfile + "rpc:\n  methods:\n    - {service: shop.v1.CartService, method: AddItem, max_request_bytes: 2048}\n"
}

// namedLimitedRoutes is each route of a virtual host that carries the buffer filter's entry, in the routes' order, as
// its name and the entry: a plain route's match need not be a path, as limitedRoutes reads it.
func namedLimitedRoutes(t *testing.T, host any) []any {
	t.Helper()
	var limited []any
	for _, route := range listAt(t, host, "routes") {
		if entry := valueAt(route, "typed_per_filter_config", bufferFilter); entry != nil {
			limited = append(limited, map[string]any{"name": valueAt(route, "name"), "buffer": entry})
		}
	}
	return limited
}

// renderedEnvoyFrom renders proxyfile, written to a file named name in a folder of its own, so the name picks its form,
// for envoy and returns envoy.yaml's bytes.
func renderedEnvoyFrom(t *testing.T, name, proxyfile string) []byte {
	t.Helper()
	dir := t.TempDir()
	testsupport.WriteFile(t, filepath.Join(dir, name), proxyfile)
	files, problems := render(Request{Proxyfile: filepath.Join(dir, name), Out: filepath.Join(dir, "envoy.yaml")})
	if problems != nil {
		t.Fatalf("render problems = %q, want none", testsupport.ProblemStringsIn(dir, problems))
	}
	return files[0].Bytes
}
