// Package rpc reads the RPC methods, from the proxyfile's rpc.methods or from a methods file, gives each method the
// service the proxyfile's rpc entry maps it to, and writes the RPC table: the routes as JSON, one object per line.
package rpc

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kitecorp/proxyfile/v2/internal/format"
	"github.com/kitecorp/proxyfile/v2/internal/input"
	"github.com/kitecorp/proxyfile/v2/internal/model"
	"github.com/kitecorp/proxyfile/v2/internal/quote"
	"github.com/kitecorp/proxyfile/v2/internal/tree"
)

// Method is one entry of the methods, as written in either place.
type Method struct {
	Service, Method, Action string    // Action is "" when not written
	Reports                 []string  // nil when not written, and when written as []
	MaxRequestBytes         uint32    // 0 when not written: the method has no request limit
	Pos                     model.Pos // the entry's mapping
}

// Route is a method with the service it goes to.
type Route struct {
	Method
	Target  *model.Service
	Cluster string // Target.Cluster(model.GRPC)
	Name    string // the target's RouteName
}

// Path is the path a gRPC call of the method carries, which its route matches exactly.
func (r Route) Path() string {
	return grpcPath(r.Method)
}

func grpcPath(m Method) string {
	return "/" + m.Service + "/" + m.Method
}

// ReadMethods reads the methods file at path, which is JSON read as YAML so that a problem names its line. It returns
// the methods and the tree the format check accepted, in which render.Read finds the keys its target refuses, or the
// problems of the first step that finds any: reading the file, its syntax, a key or a value that holds a control
// character, then the format check. Every rule of the methods is Resolve's, those that need no proxyfile included (a
// report holding a comma, a method listed twice), so one run names the problems of both kinds.
func ReadMethods(path string) ([]Method, *tree.Node, []model.Problem) {
	root, problems := input.Checked(path, format.Methods)
	if problems != nil {
		return nil, nil, problems
	}
	return MethodsOf(root), root, nil
}

// MethodsOf reads a list of methods the format check accepted, from a methods file or from the proxyfile's
// rpc.methods, in written order. It returns nil for an empty list.
func MethodsOf(list *tree.Node) []Method {
	var methods []Method
	for _, item := range list.Items {
		methods = append(methods, Method{
			Service: item.Get("service").Text,
			Method:  item.Get("method").Text,
			Action:  item.GetText("action"),
			Reports: texts(item.Get("reports")),
			// The check admitted a whole number from 1 to model.LargestRequestLimit, which fits a uint32, so the
			// error is never set; a key that was not written is 0.
			MaxRequestBytes: requestLimit(item.Get("max_request_bytes")),
			Pos:             item.Pos,
		})
	}
	return methods
}

// requestLimit reads a method's max_request_bytes the format check accepted, 0 for a key that was not written. It is a
// copy of number in internal/read/decode.go, narrowed to the uint32 a limit fits in, because this package cannot
// import that one: internal/read imports rpc to read rpc.methods.
func requestLimit(n *tree.Node) uint32 {
	if n == nil {
		return 0
	}
	limit, _ := strconv.ParseUint(n.Text, 10, 32)
	return uint32(limit)
}

// texts is nil for a list that was not written and for an empty one, so a reader sees no difference between the two.
func texts(list *tree.Node) []string {
	if list == nil {
		return nil
	}
	var values []string
	for _, item := range list.Items {
		values = append(values, item.Text)
	}
	return values
}

// Resolve gives each method one target: an exact service name first, else the matching pattern with the longest
// text, else "*". Ranking exact names first settles the one tie length alone cannot (a.b.C against a.b.*); two
// different patterns that both match a service never have the same length, so the written order never matters.
//
// g is a gateway read.Proxyfile returned, whose rules have made every target name a declared service with a gRPC
// port. Resolve returns either the routes, sorted by path, or every problem it finds, sorted; a route written before
// the rpc entry is checked against the routes once they are found (limitsTaken).
func Resolve(g *model.Gateway, methods []Method) ([]Route, []model.Problem) {
	var problems model.Problems
	entry := g.RPCEntry()
	if entry == nil {
		problems.Add(g.RoutesPos, "RPC methods are given, but the routes have no rpc entry")
	}
	// Only looked up, never ranged: the routes are sorted below.
	first := map[string]model.Pos{}
	var routes []Route
	for _, method := range methods {
		path := grpcPath(method)
		if pos, seen := first[path]; seen {
			problems.Add(method.Pos, "the method %s/%s is listed twice (first %s)", method.Service, method.Method, pos.Where())
		} else {
			first[path] = method.Pos
		}
		// The route sends the reports to the check as one header value, joined by commas, so a report holding a comma
		// would arrive as two. A control character, which a header value may not hold either, is refused where the
		// methods are read: by the reader of every file, and by protofiles.Methods for the .proto files.
		for _, report := range method.Reports {
			if strings.Contains(report, ",") {
				problems.Add(method.Pos, "the report %q of %s/%s contains a comma, the separator of x-gateway-reports",
					report, method.Service, method.Method)
			}
		}
		if entry == nil {
			continue
		}
		target := targetOf(entry.RPC.Targets, method.Service)
		if target == nil {
			problems.Add(method.Pos, "no rpc mapping matches %s", method.Service)
			continue
		}
		service := g.Service(target.Service.Value)
		routes = append(routes, Route{Method: method, Target: service, Cluster: service.Cluster(model.GRPC), Name: target.RouteName})
	}
	if problems := problems.Sorted(); problems != nil {
		return nil, problems
	}
	// No two routes share a path, because a method listed twice is refused above.
	slices.SortFunc(routes, func(a, b Route) int { return strings.Compare(a.Path(), b.Path()) })
	if problems := limitsTaken(g, entry, routes); problems != nil {
		return nil, problems
	}
	return routes, nil
}

// limitsTaken refuses each route written before the rpc entry that takes the path of a method with a request limit.
// The limit is held by the method's own route alone, and a proxy tries the routes in the order written and uses the
// first that matches (Envoy 1.40.2, route_components.proto, VirtualHost.routes), so such a route would serve every call
// to the method with no limit. A route's other conditions, its method among them, are not read: a call can meet them.
// Each route is named once, with the first such method by path.
func limitsTaken(g *model.Gateway, entry *model.Route, routes []Route) []model.Problem {
	var problems model.Problems
	for i := range g.Routes {
		route := &g.Routes[i]
		if route == entry {
			break
		}
		j := slices.IndexFunc(routes, func(r Route) bool { return r.MaxRequestBytes > 0 && takes(route, r.Path()) })
		if j >= 0 {
			problems.Add(route.Pos, "route %q is written before the rpc entry and takes the path of %s/%s, so that "+
				"method's max_request_bytes would not apply; write the route after the rpc entry",
				route.Name.Value, routes[j].Service, routes[j].Method.Method)
		}
	}
	return problems.Sorted()
}

// takes reports whether route matches path as Envoy matches it (route_components.proto, RouteMatch): a prefix the path
// starts with, a path equal to it, or a pattern that matches the whole path. read's rules refused a pattern that does
// not compile.
func takes(route *model.Route, path string) bool {
	switch route.Match {
	case model.Prefix:
		return strings.HasPrefix(path, route.Value.Value)
	case model.Path:
		return path == route.Value.Value
	default:
		return regexp.MustCompile(`^(?:` + route.Value.Value + `)$`).MatchString(path)
	}
}

// targetOf tries the targets in the written order and keeps the best that matches service, or returns nil.
func targetOf(targets []model.RPCTarget, service string) *model.RPCTarget {
	var best *model.RPCTarget
	for i := range targets {
		target := &targets[i]
		if matches(target.Pattern, service) && (best == nil || better(target.Pattern, best.Pattern)) {
			best = target
		}
	}
	return best
}

// The format check admits three forms of pattern: "*", a package followed by ".*", and a full service name.
func matches(pattern, service string) bool {
	switch {
	case pattern == "*":
		return true
	case strings.HasSuffix(pattern, ".*"):
		return strings.HasPrefix(service, strings.TrimSuffix(pattern, "*"))
	default:
		return pattern == service
	}
}

// better reports whether pattern a ranks above pattern b, both matching one service: a full service name above
// any pattern, then the longer text.
func better(a, b string) bool {
	if aExact, bExact := !strings.HasSuffix(a, "*"), !strings.HasSuffix(b, "*"); aExact != bExact {
		return aExact
	}
	return len(a) > len(b)
}

// Table writes the routes, in the order given, as a JSON array with one object per line, so a diff of two tables
// shows one line for each route that changed. Resolve sorts the routes by path, so the table's order does not depend
// on the order the methods are written in. max_request_bytes is written, between reports and cluster, only for a
// method with a limit, so a table whose methods set none holds the bytes it held before the key.
//
// Each string is written by quote.JSON, whose result equals what Jackson's writeValueAsString writes for any text
// with no control character and no U+2028 or U+2029: Go escapes those two always and writes \u00XX in lower case,
// Jackson leaves the two as they are and writes upper case. Both write <, > and & as they are.
func Table(routes []Route) []byte {
	if len(routes) == 0 {
		return []byte("[]\n")
	}
	lines := make([]string, len(routes))
	for i, route := range routes {
		reports := make([]string, len(route.Reports))
		for j, report := range route.Reports {
			reports[j] = quote.JSON(report)
		}
		var limit string
		if route.MaxRequestBytes > 0 {
			limit = fmt.Sprintf(`, "max_request_bytes": %d`, route.MaxRequestBytes)
		}
		lines[i] = fmt.Sprintf(`  {"service": %s, "method": %s, "action": %s, "reports": [%s]%s, "cluster": %s}`,
			quote.JSON(route.Service), quote.JSON(route.Method.Method), quote.JSON(route.Action),
			strings.Join(reports, ", "), limit, quote.JSON(route.Cluster))
	}
	return []byte("[\n" + strings.Join(lines, ",\n") + "\n]\n")
}

// Tree is methods as the tree a methods file of the same methods reads as: a list of maps, one per method, with
// service and method, action only when not "", reports only when not nil, and max_request_bytes only when not 0,
// every key and value at the method's position. Methods read from .proto options are in no file of the format, and
// format.Refusals reads a tree, so render.Read refuses through it the keys its target refuses among them: a target
// that cannot carry a request limit refuses one read from a .proto option, as it refuses one in a methods file.
func Tree(methods []Method) *tree.Node {
	list := &tree.Node{Kind: tree.List}
	for _, m := range methods {
		item := &tree.Node{Kind: tree.Map, Pos: m.Pos}
		add := func(key string, value *tree.Node) {
			value.Pos = m.Pos
			item.Entries = append(item.Entries, tree.Entry{Key: key, KeyPos: m.Pos, Value: value})
		}
		add("service", &tree.Node{Kind: tree.Scalar, Text: m.Service})
		add("method", &tree.Node{Kind: tree.Scalar, Text: m.Method})
		if m.Action != "" {
			add("action", &tree.Node{Kind: tree.Scalar, Text: m.Action})
		}
		if m.Reports != nil {
			reports := &tree.Node{Kind: tree.List}
			for _, report := range m.Reports {
				reports.Items = append(reports.Items, &tree.Node{Kind: tree.Scalar, Text: report, Pos: m.Pos})
			}
			add("reports", reports)
		}
		if m.MaxRequestBytes > 0 {
			add("max_request_bytes", &tree.Node{Kind: tree.Scalar, Text: strconv.FormatUint(uint64(m.MaxRequestBytes), 10)})
		}
		list.Items = append(list.Items, item)
	}
	return list
}
