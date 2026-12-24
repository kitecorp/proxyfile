package render

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kitecorp/proxyfile/v2/internal/testsupport"
)

// sitesProxyfile is a gateway for two sites: partner serves the methods of one rpc service alone and writes two
// headers, and shop serves every route and writes one of them, with a check of its own for an origin no list holds.
// The environment third writes neither key.
const sitesProxyfile = `listen: 8000
services:
  web: {http: 3000, grpc: 5000}
  accounts: {http: 7070}
auth: {ask: accounts /check, timeout: 1s, enabled: true, when_unavailable: deny, send: [x-country]}
origins:
  shop:
    hosts: [shop.example]
    ask_unlisted: accounts /origin
    headers: {x-site: shop}
  partner:
    hosts: [partner.example]
    services: [accounts.v1.ProfileService]
    headers: {x-site: partner, x-region: "eu west"}
  third:
    hosts: [third.example]
routes:
  - {name: files, prefix: /files/, to: web}
  - rpc: {to: {"*": web}}
  - {name: web, prefix: /, to: web}
rpc:
  methods:
    - {service: shop.v1.CartService, method: GetCart}
    - {service: accounts.v1.ProfileService, method: GetProfile, action: read}
    - {service: accounts.v1.ProfileService, method: SetName, max_request_bytes: 100}
`

var connectionManager = []any{"static_resources", "listeners", 0, "filter_chains", 0, "filters", 0, "typed_config"}

// An environment that writes services holds, after the refused route every virtual host starts with, the routes of
// those services' methods as every other environment holds them, the routes a request limit adds among them, and no
// plain route, so Envoy answers 404 to any other path.
func TestEnvironmentServices(t *testing.T) {
	hosts := listAt(t, valueAt(renderedTree(t, sitesProxyfile), connectionManager...), "route_config", "virtual_hosts")
	taken := func(host any) []string {
		var list []string
		for _, route := range listAt(t, host, "routes") {
			match := valueAt(route, "match")
			for _, kind := range []string{"path", "prefix"} {
				if value, ok := valueAt(match, kind).(string); ok {
					list = append(list, kind+" "+value)
				}
			}
			if valueAt(match, "safe_regex") != nil {
				list = append(list, "dot segment")
			}
		}
		return slices.Compact(list)
	}
	profile := []string{"path /accounts.v1.ProfileService/GetProfile", "path /accounts.v1.ProfileService/SetName"}
	every := slices.Concat([]string{"dot segment", "prefix /files/"}, profile, []string{"path /shop.v1.CartService/GetCart", "prefix /"})
	for i, want := range [][]string{every, slices.Concat([]string{"dot segment"}, profile), every} {
		if got := taken(hosts[i]); !slices.Equal(got, want) {
			t.Errorf("virtual host %v takes %q, want %q", valueAt(hosts[i], "name"), got, want)
		}
	}
	shopRoutes := listAt(t, hosts[0], "routes")
	if d := firstDifference(shopRoutes[2:len(shopRoutes)-2], listAt(t, hosts[1], "routes")[1:], "routes"); d != "" {
		t.Errorf("partner's rpc routes differ from shop's: %s", d)
	}
}

// Each header an environment writes is removed from every client's request first, is written by the header mutation
// filter on the environment's virtual host alone, and is among the headers each check is sent.
func TestEnvironmentHeaders(t *testing.T) {
	manager := valueAt(renderedTree(t, sitesProxyfile), connectionManager...)
	var removed []any
	for _, mutation := range listAt(t, manager, "early_header_mutation_extensions", 0, "typed_config", "mutations") {
		removed = append(removed, valueAt(mutation, "remove"))
	}
	if want := []any{"x-gateway-action", "x-gateway-reports", "x-site", "x-region", "x-envoy-auth-failure-mode-allowed"}; !slices.Equal(removed, want) {
		t.Errorf("the headers removed from every client = %v, want %v", removed, want)
	}

	written := map[string]string{}
	for _, host := range listAt(t, manager, "route_config", "virtual_hosts") {
		mutations, _ := valueAt(host, "typed_per_filter_config", "envoy.filters.http.header_mutation", "mutations", "request_mutations").([]any)
		var lines []string
		for _, mutation := range mutations {
			lines = append(lines, fmt.Sprintf("%v=%v %v", valueAt(mutation, "append", "header", "key"),
				valueAt(mutation, "append", "header", "value"), valueAt(mutation, "append", "append_action")))
		}
		written[valueAt(host, "name").(string)] = strings.Join(lines, ", ")
	}
	if want := map[string]string{"shop": "x-site=shop OVERWRITE_IF_EXISTS_OR_ADD", "third": "",
		"partner": "x-site=partner OVERWRITE_IF_EXISTS_OR_ADD, x-region=eu west OVERWRITE_IF_EXISTS_OR_ADD"}; !reflect.DeepEqual(written, want) {
		t.Errorf("the headers written by virtual host = %q, want %q", written, want)
	}

	sent := map[string][]any{}
	for _, filter := range listAt(t, manager, "http_filters") {
		if check := extAuthz(filter); check != nil {
			for _, pattern := range listAt(t, check, "allowed_headers", "patterns") {
				name := valueAt(filter, "name").(string)
				sent[name] = append(sent[name], valueAt(pattern, "exact"))
			}
		}
	}
	if want := map[string][]any{"ask_unlisted:shop": {"origin", "x-site"},
		"envoy.filters.http.ext_authz": {"x-country", "x-site", "x-region", "x-gateway-action", "x-gateway-reports"}}; !reflect.DeepEqual(sent, want) {
		t.Errorf("the headers each check is sent = %v, want %v", sent, want)
	}
}

// The header mutation filter removes each header an environment writes from every request's trailers, once however many
// environments write it, and removes no trailer in a file whose environments write no header.
func TestEnvironmentHeadersRemovedFromTrailers(t *testing.T) {
	noHeaders := strings.NewReplacer("    headers: {x-site: shop}\n", "", "    headers: {x-site: partner, x-region: \"eu west\"}\n", "").
		Replace(sitesProxyfile)
	for _, c := range []struct {
		name, proxyfile string
		want            []any
	}{
		{name: "with headers", proxyfile: sitesProxyfile, want: []any{"x-site", "x-region"}},
		{name: "without headers", proxyfile: noHeaders},
	} {
		t.Run(c.name, func(t *testing.T) {
			filters := listAt(t, valueAt(renderedTree(t, c.proxyfile), connectionManager...), "http_filters")
			i := slices.IndexFunc(filters, func(filter any) bool {
				return valueAt(filter, "name") == "envoy.filters.http.header_mutation"
			})
			if i < 0 {
				t.Fatal("the listener has no header mutation filter")
			}
			mutations, _ := valueAt(filters[i], "typed_config", "mutations", "request_trailers_mutations").([]any)
			var removed []any
			for _, mutation := range mutations {
				removed = append(removed, valueAt(mutation, "remove"))
			}
			if !slices.Equal(removed, c.want) {
				t.Errorf("the trailers removed from every request = %v, want %v", removed, c.want)
			}
		})
	}
}

// A service no routed method has is refused where the environment names it, in the proxyfile and in an origins file, and
// also when the file routes no method at all.
func TestEnvironmentServiceWithNoRoutedMethod(t *testing.T) {
	cases := []struct{ name, proxyfile, origins, want string }{
		{name: "in the proxyfile", proxyfile: strings.Replace(sitesProxyfile, "[accounts.v1.ProfileService]", "[accounts.v1.ProfilService]", 1),
			want: `g.yaml:13:16: environment "partner": no routed method has the service "accounts.v1.ProfilService"`},
		{name: "in an origins file, with no rpc entry",
			proxyfile: "listen: 8000\nservices:\n  web: {http: 3000}\norigins: origins.json\nroutes:\n  - {name: web, prefix: /, to: web}\n",
			origins:   `{"environments": [{"name": "a", "hosts": ["a.example"], "services": ["shop.v1.CartService"]}]}`,
			want:      `origins.json:1:70: environment "a": no routed method has the service "shop.v1.CartService"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), c.proxyfile)
			testsupport.WriteFile(t, filepath.Join(dir, "origins.json"), c.origins)
			_, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "envoy.yaml")})
			if got := testsupport.ProblemStringsIn(dir, problems); !slices.Equal(got, []string{c.want}) {
				t.Errorf("problems = %q, want %q", got, c.want)
			}
		})
	}
}

// nginx and HAProxy refuse both keys by name, where the file writes them: a file rendered without services would serve
// an environment every route, and one without headers would pass a client's own value on.
func TestEnvironmentKeysRefusedByNginxAndHAProxy(t *testing.T) {
	proxyfile := "listen: 8000\nservices:\n  web: {http: 3000, grpc: 5000}\norigins:\n  a:\n    hosts: [a.example]\n" +
		"    services: [shop.v1.CartService]\n    headers: {x-site: a}\nroutes:\n  - rpc: {to: {\"*\": web}}\n" +
		"rpc: {methods: [{service: shop.v1.CartService, method: GetCart}]}\n"
	for _, target := range []struct{ name, generator string }{{"nginx", "nginx"}, {"haproxy", "HAProxy"}} {
		t.Run(target.name, func(t *testing.T) {
			dir := t.TempDir()
			testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), proxyfile)
			files, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "out"), Target: target.name})
			if files != nil {
				t.Errorf("render returned files %q, want none", paths(files))
			}
			refused := func(at, key, instead string) string {
				return at + `: "origins.<environment name>.` + key + `" is refused by --target ` + target.name +
					": not written by this version's " + target.generator + " generator; " + instead + ", or render it for envoy"
			}
			want := []string{
				refused("g.yaml:7:5", "services", "give the environment a file and a gateway of its own"),
				refused("g.yaml:8:5", "headers", "leave headers out"),
				refused("g.yaml:8:15", "headers.<header name>", "leave headers out"),
			}
			if got := testsupport.ProblemStringsIn(dir, problems); !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		})
	}
}
