package render

import (
	"bytes"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kitecorp/proxyfile/v2/internal/testsupport"
)

// An environment may put a browser origin that none of its origins and patterns holds to a check of its own,
// origins.<environment name>.ask_unlisted, asking it the environment's question: a gateway whose customers bring their
// own domains cannot list them all. The Envoy output gains one HTTP filter, a second ext_authz before CORS, which asks
// the service and path ask_unlisted names, sends the Origin and the question, and refuses an origin it could not ask
// about; it runs on that environment's routes but the refused one, and nowhere else, and adds no route
// (TestAskUnlistedAddsNoRoute). Every other filter, every route and every other environment are written as they are
// without the key. What Envoy answers
// with it, a preflight and a request admitted with Access-Control-Allow-Origin, a refusal 403, a listed origin never
// asked, is the conformance battery's scenario "an origin no list holds" (conformance/scenarios_test.go), run on
// Envoy 1.40.2: this test holds the file's parts, the battery what they do.
func TestAskUnlisted(t *testing.T) {
	// Without the key a file renders the bytes it rendered before the key existed, but for the lines that count a client
	// of a rate limit by client: examples/full's YAML form, every key but a few, as the version before the key rendered
	// it, with those lines as they are written now. -update never rewrites these two files, where it rewrites
	// examples/full once the example takes the key.
	t.Run("without the key, the file renders the bytes it rendered before the key", func(t *testing.T) {
		dir := t.TempDir()
		files, problems := render(Request{Proxyfile: filepath.Join("testdata", "full-before-ask-unlisted.yaml"),
			Out: filepath.Join(dir, "envoy.yaml")})
		if problems != nil {
			t.Fatalf("render problems = %q, want none", testsupport.ProblemStrings(problems))
		}
		want := testsupport.ReadFile(t, filepath.Join("testdata", "full-before-ask-unlisted.envoy.yaml"))
		if !bytes.Equal(files[0].Bytes, want) {
			line, before, now := testsupport.FirstDifferentLine(want, files[0].Bytes)
			t.Errorf("envoy.yaml differs first on line %d:\n  before the key: %s\n  rendered:       %s", line, before, now)
		}
	})

	manager := []any{"static_resources", "listeners", 0, "filter_chains", 0, "filters", 0, "typed_config"}
	filtersAt := slices.Concat(manager, []any{"http_filters"})
	hostsAt := slices.Concat(manager, []any{"route_config", "virtual_hosts"})
	without := renderedTree(t, unlistedProxyfile(false))
	with := renderedTree(t, unlistedProxyfile(true))
	withoutFilters, withFilters := listAt(t, without, filtersAt...), listAt(t, with, filtersAt...)

	// The filter the key adds is the one whose removal leaves the filters of the file without the key, each as written
	// there and in its order.
	added := -1
	for i := range withFilters {
		if firstDifference(withoutFilters, slices.Delete(slices.Clone(withFilters), i, i+1), "") == "" {
			added = i
			break
		}
	}
	if added < 0 {
		t.Fatalf("the filters with ask_unlisted are %v, want those without it, %v, each as written there, and one more",
			names(withFilters), names(withoutFilters))
	}
	filter := withFilters[added]
	name, _ := valueAt(filter, "name").(string)
	check := extAuthz(filter)
	if check == nil {
		t.Fatalf("the filter ask_unlisted adds, %q, is not ext_authz: %v", name, filter)
	}
	withoutHosts, withHosts := listAt(t, without, hostsAt...), listAt(t, with, hostsAt...)
	if len(withHosts) != 2 || valueAt(withHosts[0], "name") != "live" || valueAt(withHosts[1], "name") != "test" {
		t.Fatalf("the virtual hosts are %v, want live and test", names(withHosts))
	}
	live, test := withHosts[0], withHosts[1]
	liveRoutes := listAt(t, live, "routes")
	// A route the key would add to live matches on the Origin header, which none of the file's own routes reads: v2.3.0
	// added a copy of each route that took only an origin no list holds, and the key adds none now. They are told apart
	// here, so that such a copy is never read as one of live's own routes.
	var extra, own []any
	for _, route := range liveRoutes {
		if matchesOrigin(route) {
			extra = append(extra, route)
		} else {
			own = append(own, route)
		}
	}

	t.Run("the check sits before CORS", func(t *testing.T) {
		cors := slices.IndexFunc(withFilters, func(f any) bool { return valueAt(f, "name") == "envoy.filters.http.cors" })
		if cors < 0 || added > cors {
			t.Errorf("the filters are %v; want the check, %q, before envoy.filters.http.cors", names(withFilters), name)
		}
	})

	t.Run("the check asks the service and path ask_unlisted names, about the Origin", func(t *testing.T) {
		if got := valueAt(check, "http_service", "server_uri", "cluster"); got != "gatekeeper_http" {
			t.Errorf("server_uri.cluster = %v, want gatekeeper_http", got)
		}
		if got := valueAt(check, "http_service", "path_override"); got != "/origin" {
			t.Errorf("path_override = %v, want /origin", got)
		}
		if patterns, _ := valueAt(check, "allowed_headers", "patterns").([]any); !slices.ContainsFunc(patterns, exactly("origin")) {
			t.Errorf("allowed_headers.patterns = %v, want one that is {exact: origin}", patterns)
		}
	})

	// A check that cannot be asked admits no origin. That a 5xx and no answer in time are refused is the battery's to
	// show (its rows of a check that answers 503 and one that answers late); this pins the setting that would let such
	// a request through.
	t.Run("the check is not written to let a request through when it fails", func(t *testing.T) {
		if got := valueAt(check, "failure_mode_allow"); got == true {
			t.Errorf("failure_mode_allow = %v, want false or not written", got)
		}
	})

	// The question reaches the check in x-gateway-question, set over any copy a client sent: by the check's own
	// headers_to_add, or, as an RPC route's question travels, by each added route's header mutation, which the check's
	// allowed_headers lets through. The second counts only where there are added routes to carry it.
	t.Run("the check is asked the environment's question", func(t *testing.T) {
		headersToAdd, _ := valueAt(check, "http_service", "authorization_request", "headers_to_add").([]any)
		byCheck := slices.ContainsFunc(headersToAdd, func(h any) bool {
			return reflect.DeepEqual(h, map[string]any{"key": "x-gateway-question", "value": "browser-origin"})
		})
		patterns, _ := valueAt(check, "allowed_headers", "patterns").([]any)
		byRoutes := len(extra) > 0 && slices.ContainsFunc(patterns, exactly("x-gateway-question"))
		want := map[string]any{"append": map[string]any{"header": map[string]any{"key": "x-gateway-question", "value": "browser-origin"},
			"append_action": "OVERWRITE_IF_EXISTS_OR_ADD"}}
		for _, route := range extra {
			mutations, _ := valueAt(route, "typed_per_filter_config", "envoy.filters.http.header_mutation", "mutations",
				"request_mutations").([]any)
			byRoutes = byRoutes && slices.ContainsFunc(mutations, func(m any) bool { return reflect.DeepEqual(m, want) })
		}
		if !byCheck && !byRoutes {
			t.Errorf("the check's headers_to_add = %v and its allowed_headers.patterns = %v; want x-gateway-question: "+
				"browser-origin in headers_to_add, or {exact: x-gateway-question} beside each added route's mutation %v",
				headersToAdd, patterns, want)
		}
	})

	// The refused route answers a path before any route an origin could take (route-refused.yaml), and RBAC refuses an
	// origin no list holds before it, unasked, as without the key; so the check runs on each of live's other routes,
	// where the Origin it is gated on decides whether it is asked.
	t.Run("the check runs on live's routes but the refused one, and nowhere else", func(t *testing.T) {
		off := valueAt(filter, "disabled") == true
		routeConfig := valueAt(with, slices.Concat(manager, []any{"route_config"})...)
		// withHosts[0] is live.
		for i, host := range withHosts {
			for _, route := range listAt(t, host, "routes") {
				want := i == 0 && valueAt(route, "name") != "refused:dot-segment-with-parameter"
				if got := runsOn(off, routeConfig, host, route, name); got != want {
					t.Errorf("virtual host %v, route %v: the check runs = %t, want %t", valueAt(host, "name"),
						valueAt(route, "name"), got, want)
				}
			}
		}
	})

	t.Run("every other route and environment is written as without the key", func(t *testing.T) {
		if d := firstDifference(withoutHosts[1], stripHost(test, name), "test"); d != "" {
			t.Errorf("the environment that writes no ask_unlisted: %s", d)
		}
		var kept []any
		for _, route := range own {
			kept = append(kept, strip(route, name))
		}
		if d := firstDifference(valueAt(withoutHosts[0], "routes"), kept, "live.routes"); d != "" {
			t.Errorf("live's routes but those ask_unlisted adds: %s", d)
		}
		if d := firstDifference(valueAt(without, "static_resources", "clusters"), valueAt(with, "static_resources", "clusters"),
			"clusters"); d != "" {
			t.Errorf("the clusters: %s", d)
		}
	})
}

// An environment's check of an origin no list holds is written once for the environment, not once for each route.
// v2.3.0 wrote a copy of every route for it, each copy carrying one inverted Origin matcher for each origin the
// environment admits: a file of 242 routes in each of three virtual hosts, with 8 to 20 listed origins in each
// environment, grew from 777 KB to 3.09 MB, and the Envoy that loaded it held 40.6 MiB where it had held 11.5 MiB. With
// the key, each virtual host holds the routes it holds without it, and the output grows by the same bytes whatever the
// number of routes, no more than askUnlistedGrowth. That Envoy still asks exactly the origins no list holds is the
// conformance battery's scenario "an origin no list holds".
func TestAskUnlistedAddsNoRoute(t *testing.T) {
	hostsAt := []any{"static_resources", "listeners", 0, "filter_chains", 0, "filters", 0, "typed_config", "route_config",
		"virtual_hosts"}
	growth := map[int]int{}
	for _, routes := range []int{50, 100} {
		t.Run(fmt.Sprintf("%d routes in each virtual host", routes), func(t *testing.T) {
			without := renderedEnvoy(t, manyRoutesProxyfile(false, routes))
			with := renderedEnvoy(t, manyRoutesProxyfile(true, routes))
			growth[routes] = len(with) - len(without)
			// Each virtual host holds the refused route, then the file's routes (TestRefusedRouteComesFirst).
			want := []int{routes + 1, routes + 1, routes + 1}
			if got := routeCounts(t, decode(t, without), hostsAt); !slices.Equal(got, want) {
				t.Errorf("without ask_unlisted, the virtual hosts hold %v routes, want %v", got, want)
			}
			if got := routeCounts(t, decode(t, with), hostsAt); !slices.Equal(got, want) {
				t.Errorf("with ask_unlisted, the virtual hosts hold %v routes, want %v, as without it", got, want)
			}
			if growth[routes] > askUnlistedGrowth {
				t.Errorf("ask_unlisted adds %d bytes to the output, want at most %d", growth[routes], askUnlistedGrowth)
			}
		})
	}
	if len(growth) == 2 && growth[100] != growth[50] {
		t.Errorf("ask_unlisted adds %d bytes with 100 routes in each virtual host and %d with 50, want the same",
			growth[100], growth[50])
	}
}

// askUnlistedGrowth is the most, in bytes, that the three environments' checks may add to manyRoutesProxyfile's
// output, whatever its number of routes: for each environment, 4 KiB for its check and 1 KiB for each of the 23 origins
// it admits without asking, which the check must tell apart from the rest (its own host, its 20 origins and its 2
// patterns).
const askUnlistedGrowth = 3 * (4<<10 + 23<<10)

// With ask_unlisted, a virtual host's CORS policy holds an origin its environment's check admitted, beside its listed
// ones, with plain string matchers: Envoy's Lua string matcher, the one custom string matcher Envoy 1.40.2 has, is an
// alpha extension, whose API may change in any release, and it keeps a Lua state for each worker outside Envoy's own
// allocator. The CORS filter asks each origin matcher about the text * before it asks about the request's Origin, and
// a matcher that holds * admits every origin (Envoy 1.40.2, cors_filter.cc, isOriginAllowed), so none may hold it.
// None may hold null either, the origin a sandboxed frame or a local file sends: an answer that names it is readable
// by any such page, so an admitted null gets no Access-Control-Allow-Origin.
// That an origin the check admits, and one on the environment's own host, get Access-Control-Allow-Origin is the
// conformance battery's scenario "an origin no list holds".
func TestAskUnlistedCORSMatchers(t *testing.T) {
	tree := renderedTree(t, unlistedProxyfile(true))

	t.Run("no string matcher is Lua", func(t *testing.T) {
		if at := typedAt(tree, luaStringMatcherType, ""); at != nil {
			t.Errorf("the output writes Envoy's Lua string matcher at %q, want it nowhere", at)
		}
	})

	t.Run("no CORS matcher of a virtual host holds * or null, and live's hold an origin no list holds", func(t *testing.T) {
		hosts := listAt(t, tree, "static_resources", "listeners", 0, "filter_chains", 0, "filters", 0, "typed_config",
			"route_config", "virtual_hosts")
		// https://files.acme.example is on no list of the file, so on live only the matcher the key adds may hold it,
		// which makes the check of * read that matcher too.
		const unlisted = "https://files.acme.example"
		for _, host := range hosts {
			name := valueAt(host, "name")
			matchers, _ := valueAt(host, "typed_per_filter_config", "envoy.filters.http.cors", "allow_origin_string_match").([]any)
			holdsUnlisted := false
			for _, matcher := range matchers {
				star, readable := holdsText(matcher, "*")
				switch {
				case !readable:
					t.Errorf("virtual host %v: the CORS matcher %v is none of exact, prefix, suffix, contains and a "+
						"safe_regex RE2 reads, so whether it holds * cannot be read", name, matcher)
				case star:
					t.Errorf("virtual host %v: the CORS matcher %v holds *, so CORS admits every origin", name, matcher)
				}
				if null, _ := holdsText(matcher, "null"); null {
					t.Errorf("virtual host %v: the CORS matcher %v holds null, so a sandboxed frame or a local file reads "+
						"the answers", name, matcher)
				}
				held, _ := holdsText(matcher, unlisted)
				holdsUnlisted = holdsUnlisted || held
			}
			if name == "live" && !holdsUnlisted {
				t.Errorf("virtual host live: no CORS matcher of %v holds %s, an origin the check may admit", matchers, unlisted)
			}
		}
	})
}

// luaStringMatcherType is the type of Envoy's Lua string matcher (envoy.string_matcher.lua).
const luaStringMatcherType = "type.googleapis.com/envoy.extensions.string_matcher.lua.v3.Lua"

// typedAt returns the path of each node under tree, at path, whose @type is typeURL.
func typedAt(tree any, typeURL, path string) []string {
	var found []string
	switch node := tree.(type) {
	case map[string]any:
		if node["@type"] == typeURL {
			found = append(found, path)
		}
		for _, key := range slices.Sorted(maps.Keys(node)) {
			found = append(found, typedAt(node[key], typeURL, join(path, key))...)
		}
	case []any:
		for i, item := range node {
			found = append(found, typedAt(item, typeURL, fmt.Sprintf("%s[%d]", path, i))...)
		}
	}
	return found
}

// holdsText reports whether an Envoy StringMatcher holds text (string.proto): exact, prefix, suffix and contains, each
// without case under ignore_case, and safe_regex, an RE2 that must match the whole text, which Go's regexp reads in
// the same syntax. readable is false for any other matcher, such as a custom one, and for a regex Go cannot read.
func holdsText(matcher any, text string) (holds, readable bool) {
	m, ok := matcher.(map[string]any)
	if !ok {
		return false, false
	}
	fold := func(s string) string { return s }
	if m["ignore_case"] == true {
		fold = strings.ToLower
	}
	if regex, ok := valueAt(m, "safe_regex", "regex").(string); ok {
		compiled, err := regexp.Compile("^(?:" + regex + ")$")
		if err != nil {
			return false, false
		}
		return compiled.MatchString(text), true
	}
	for kind, holds := range map[string]func(string, string) bool{"exact": func(a, b string) bool { return a == b },
		"prefix": strings.HasPrefix, "suffix": strings.HasSuffix, "contains": strings.Contains} {
		if value, ok := m[kind].(string); ok {
			return holds(fold(text), fold(value)), true
		}
	}
	return false, false
}

// An origin the check admits takes the route a listed origin takes, with the auth check as that route writes it,
// because live keeps one list of routes, as written and in their order: Envoy takes the first route that matches.
// v2.3.0 put a copy of each route ahead of the routes for such an origin; here an auth-off / comes after /account/, so
// a copy of / ahead of /account/ would send an admitted origin's /account/x to the public route with the auth check
// off. No copy is written now, so live's routes are those of the file without the key.
func TestAskUnlistedKeepsTheRouteOrder(t *testing.T) {
	routes := "routes:\n  - {name: files, prefix: /files/, to: app}\n  - {name: app, prefix: /, to: app}\n"
	proxyfile := unlistedProxyfile(true)
	if !strings.HasSuffix(proxyfile, routes) {
		t.Fatalf("unlistedProxyfile does not end with the routes %q to replace", routes)
	}
	proxyfile = strings.TrimSuffix(proxyfile, routes) +
		"routes:\n  - {name: account, prefix: /account/, to: accounts}\n  - {name: public, prefix: /, to: app, auth: off}\n"
	hosts := listAt(t, renderedTree(t, proxyfile),
		"static_resources", "listeners", 0, "filter_chains", 0, "filters", 0, "typed_config", "route_config", "virtual_hosts")
	if got := valueAt(hosts[0], "name"); got != "live" {
		t.Fatalf("the first virtual host is %v, want live", got)
	}
	// Each route as its name, its prefix, whether it takes only an origin no list holds, and whether the auth check is
	// off on it.
	var got []string
	for _, route := range listAt(t, hosts[0], "routes") {
		prefix, _ := valueAt(route, "match", "prefix").(string)
		line := strings.TrimSpace(fmt.Sprintf("%v %s", valueAt(route, "name"), prefix))
		if matchesOrigin(route) {
			line += ", a copy"
		}
		if valueAt(route, "typed_per_filter_config", "envoy.filters.http.ext_authz", "disabled") == true {
			line += ", auth off"
		}
		got = append(got, line)
	}
	want := []string{
		"refused:dot-segment-with-parameter",
		"account /account/",
		"public /, auth off",
	}
	if !slices.Equal(got, want) {
		t.Errorf("live's routes are %q, want %q", got, want)
	}
}

// nginx and HAProxy cannot carry the check of an origin no list holds, so each refuses the file by the two keys, where
// they are written, as docs/portability.md requires of a key a target cannot carry; the text after the colon is what
// that proxy offers instead, which this test leaves to the declaration.
func TestAskUnlistedRefusedByNginxAndHAProxy(t *testing.T) {
	refusal := regexp.MustCompile(`^(g\.yaml:[0-9]+:[0-9]+): "([^"]+)" is refused by --target ([a-z]+): (.+)$`)
	for _, target := range []string{"nginx", "haproxy"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), unlistedProxyfile(true))
			files, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "out"), Target: target})
			if files != nil {
				t.Errorf("render returned files %q next to problems", paths(files))
			}
			var got []string
			for _, problem := range testsupport.ProblemStringsIn(dir, problems) {
				parts := refusal.FindStringSubmatch(problem)
				if parts == nil {
					got = append(got, "not a refusal: "+problem)
					continue
				}
				got = append(got, strings.Join(parts[1:4], " "))
			}
			want := []string{
				"g.yaml:11:5 origins.<environment name>.ask_unlisted " + target,
				"g.yaml:12:5 origins.<environment name>.question " + target,
			}
			if !slices.Equal(got, want) {
				t.Errorf("problems = %q\nread as %q, want %q", testsupport.ProblemStringsIn(dir, problems), got, want)
			}
		})
	}
}

// unlistedProxyfile is a gateway with the auth check and two environments, live and test, each admitting one origin
// by its list, and two routes. With ask, live puts an origin its lists do not hold to gatekeeper /origin, asking
// browser-origin, on lines 11 and 12; test never does.
func unlistedProxyfile(ask bool) string {
	var b strings.Builder
	b.WriteString("listen: 8000\nservices:\n  app: {http: 3000}\n  accounts: {http: 7070}\n  gatekeeper: {http: 7080}\n")
	b.WriteString("auth: {ask: accounts /check, timeout: 1s, enabled: true, when_unavailable: allow}\n")
	b.WriteString("origins:\n  live:\n    hosts: [api.example.com]\n    origins: [\"https://www.example.com\"]\n")
	if ask {
		b.WriteString("    ask_unlisted: gatekeeper /origin\n    question: browser-origin\n")
	}
	b.WriteString("  test:\n    hosts: [api.test.example.com]\n    origins: [\"https://test.example.com\"]\n")
	b.WriteString("routes:\n  - {name: files, prefix: /files/, to: app}\n  - {name: app, prefix: /, to: app}\n")
	return b.String()
}

// manyRoutesProxyfile is a gateway with the auth check, three environments, one, two and three, each on a host of its
// own and admitting 20 origins and 2 patterns by its lists, and the given number of routes, each at a prefix of its
// own. With ask, each environment puts an origin its lists do not hold to gatekeeper /origin, asking browser-origin.
func manyRoutesProxyfile(ask bool, routes int) string {
	var b strings.Builder
	b.WriteString("listen: 8000\nservices:\n  app: {http: 3000}\n  accounts: {http: 7070}\n  gatekeeper: {http: 7080}\n")
	b.WriteString("auth: {ask: accounts /check, timeout: 1s, enabled: true, when_unavailable: allow}\n")
	b.WriteString("origins:\n")
	for _, environment := range []string{"one", "two", "three"} {
		fmt.Fprintf(&b, "  %s:\n    hosts: [api.%s.example]\n    origins:\n", environment, environment)
		// The reader wants the origins sorted, so the number is written with two digits.
		for i := range 20 {
			fmt.Fprintf(&b, "      - \"https://shop-%02d.%s.example\"\n", i, environment)
		}
		fmt.Fprintf(&b, "    patterns: [\"https://*.partner-a.%[1]s.example\", \"https://*.partner-b.%[1]s.example\"]\n",
			environment)
		if ask {
			b.WriteString("    ask_unlisted: gatekeeper /origin\n    question: browser-origin\n")
		}
	}
	b.WriteString("routes:\n")
	for i := range routes {
		fmt.Fprintf(&b, "  - {name: r%d, prefix: /r%d/, to: app}\n", i, i)
	}
	return b.String()
}

// routeCounts is the number of routes each virtual host of an Envoy tree holds, in the hosts' order.
func routeCounts(t *testing.T, tree any, hostsAt []any) []int {
	t.Helper()
	var counts []int
	for _, host := range listAt(t, tree, hostsAt...) {
		counts = append(counts, len(listAt(t, host, "routes")))
	}
	return counts
}

// renderedTree renders proxyfile, written to g.yaml in a folder of its own, for envoy and returns the decoded tree.
func renderedTree(t *testing.T, proxyfile string) any {
	t.Helper()
	return decode(t, renderedEnvoy(t, proxyfile))
}

// renderedEnvoy renders proxyfile, written to g.yaml in a folder of its own, for envoy and returns envoy.yaml's bytes.
func renderedEnvoy(t *testing.T, proxyfile string) []byte {
	t.Helper()
	dir := t.TempDir()
	testsupport.WriteFile(t, filepath.Join(dir, "g.yaml"), proxyfile)
	files, problems := render(Request{Proxyfile: filepath.Join(dir, "g.yaml"), Out: filepath.Join(dir, "envoy.yaml")})
	if problems != nil {
		t.Fatalf("render problems = %q, want none", testsupport.ProblemStringsIn(dir, problems))
	}
	return files[0].Bytes
}

// extAuthzType is the type of ext_authz's settings.
const extAuthzType = "type.googleapis.com/envoy.extensions.filters.http.ext_authz.v3.ExtAuthz"

// extAuthz returns the ext_authz settings of an HTTP filter, its typed_config or, with a matcher around them, the
// matcher's extension_config (filter-ext-authz.yaml writes both forms), or nil when the filter is not ext_authz.
func extAuthz(filter any) map[string]any {
	for _, steps := range [][]any{{"typed_config"}, {"typed_config", "extension_config", "typed_config"}} {
		if settings, ok := valueAt(filter, steps...).(map[string]any); ok && settings["@type"] == extAuthzType {
			return settings
		}
	}
	return nil
}

// exactly matches a string matcher that compares a header's name to name, case by case, as ext_authz's lists write one.
func exactly(name string) func(any) bool {
	return func(pattern any) bool { return reflect.DeepEqual(pattern, map[string]any{"exact": name}) }
}

// matchesOrigin reports whether a route's match reads the Origin header.
func matchesOrigin(route any) bool {
	headers, _ := valueAt(route, "match", "headers").([]any)
	return slices.ContainsFunc(headers, func(h any) bool { return valueAt(h, "name") == "origin" })
}

// runsOn reports whether the HTTP filter named name, disabled by default when off, runs on route: the route's own
// entry for it under typed_per_filter_config decides, or its virtual host's when the route has none, or the route
// table's when neither has one. An entry that says disabled: true, as the route's FilterConfig or as ext_authz's own
// ExtAuthzPerRoute, keeps the check from running, and any other entry is the route-specific configuration that turns
// on a filter disabled by default (Envoy's "Route based filter chain", http_filters.rst); no entry at all leaves the
// filter as the listener writes it.
func runsOn(off bool, routeConfig, host, route any, name string) bool {
	for _, holder := range []any{route, host, routeConfig} {
		if entry := valueAt(holder, "typed_per_filter_config", name); entry != nil {
			return valueAt(entry, "disabled") != true
		}
	}
	return !off
}

// strip returns a copy of a route or a virtual host without its typed_per_filter_config entry for the filter named
// name, and without typed_per_filter_config when nothing else is left in it, so it compares with the same part of a
// file that has no such filter.
func strip(node any, name string) any {
	m, ok := node.(map[string]any)
	if !ok {
		return node
	}
	entries, ok := m["typed_per_filter_config"].(map[string]any)
	if !ok {
		return node
	}
	copied := map[string]any{}
	for key, value := range m {
		copied[key] = value
	}
	kept := map[string]any{}
	for key, value := range entries {
		if key != name {
			kept[key] = value
		}
	}
	delete(copied, "typed_per_filter_config")
	if len(kept) > 0 {
		copied["typed_per_filter_config"] = kept
	}
	return copied
}

// stripHost is strip of a virtual host and of each of its routes.
func stripHost(host any, name string) any {
	stripped, ok := strip(host, name).(map[string]any)
	if !ok {
		return host
	}
	copied := map[string]any{}
	for key, value := range stripped {
		copied[key] = value
	}
	if routes, ok := copied["routes"].([]any); ok {
		var kept []any
		for _, route := range routes {
			kept = append(kept, strip(route, name))
		}
		copied["routes"] = kept
	}
	return copied
}
