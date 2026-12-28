package envoy

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/kitecorp/proxyfile/v2/internal/generator"
	"github.com/kitecorp/proxyfile/v2/internal/model"
	"github.com/kitecorp/proxyfile/v2/internal/rpc"
)

// smallestCharge is what a covered request takes from its client's budget at least: a request costs Envoy its headers
// and its own state beside its body, so a request with no body is not free.
const smallestCharge = 8 << 10

// largestCharge is the most Envoy takes as one charge (route_components.proto, RateLimit.HitsAddend.number). A
// formatted charge above it takes nothing at all.
const largestCharge = 1_000_000_000

// The most Envoy holds of a body on a route no buffer filter limits, both Envoy's defaults, which no fragment changes.
// Over HTTP/1.1 it is the listener's per_connection_buffer_limit_bytes (listener_impl.cc). Over HTTP/2 it is the
// stream's window, initial_stream_window_size (http2/codec_impl.cc, per_stream_buffer_limit_; envoy/http/codec.h,
// DEFAULT_INITIAL_STREAM_WINDOW_SIZE). Read in the sources of Envoy 1.38.0 and 1.40.2.
const (
	heldOverHTTP1 = 1 << 20
	heldOverHTTP2 = 16 << 20
)

// heldMarks are the request headers the early header mutation marks a request with for the budget: whether its body is
// chunked, which Envoy forgets before the filters, and its protocol. A client's copies are removed first, and the
// router removes the marks before the service.
var heldMarks = []model.Header{{Name: "x-gateway-body"}, {Name: "x-gateway-protocol"}}

// holding is how much of one request's body Envoy can hold on a covered route: the route's own limit whatever the
// protocol, or Envoy's own limits on a route without one. The zero value is a route the budget does not cover.
type holding struct {
	HTTP1, HTTP2 int64
}

func (h holding) covered() bool { return h.HTTP1 > 0 }

// key names the holding in the route's metadata, where the filter's rate_limits find the charges that apply to it.
func (h holding) key() string {
	if h.HTTP1 != h.HTTP2 {
		return "no_limit"
	}
	return fmt.Sprintf("limit_%d", h.HTTP1)
}

// limited is the holding of a route the buffer filter holds to limit. A limit below the smallest charge is charged
// the smallest, so every such route shares one holding.
func limited(limit int64) holding {
	most := max(limit, smallestCharge)
	return holding{HTTP1: most, HTTP2: most}
}

// routeHolding and rpcHolding are the holding of a plain route and of an RPC method's route. A plain route holds whole
// bodies only with max_request_bytes; an RPC route also when the Connect bridge is on, which holds a Connect unary
// call's body until it ends.
func routeHolding(g *model.Gateway, route *model.Route) holding {
	if g.Envoy.HeldBodies == nil || route.MaxRequestBytes == 0 {
		return holding{}
	}
	return limited(route.MaxRequestBytes)
}

func rpcHolding(g *model.Gateway, r rpc.Route) holding {
	switch limit := requestLimit(r); {
	case g.Envoy.HeldBodies == nil:
		return holding{}
	case limit > 0:
		return limited(limit)
	case g.Envoy.ConnectBridge:
		return holding{HTTP1: heldOverHTTP1, HTTP2: heldOverHTTP2}
	default:
		return holding{}
	}
}

// heldNamespace is the namespace of the route metadata that names a covered route's holding, beside the gateway's own.
func heldNamespace(namespace string) string {
	return namespace + ".held_bodies"
}

// heldMetadata is the data of that metadata, nil on a route the budget does not cover.
func heldMetadata(g *model.Gateway, h holding) data {
	if !h.covered() {
		return nil
	}
	return data{"Namespace": heldNamespace(g.Envoy.Namespace), "Key": h.key()}
}

// charge is one rule of the budget: on the routes whose metadata holds Key under Namespace, a request every one of
// Headers matches takes Bytes, or its declared length when Bytes is 0.
type charge struct {
	Namespace, Key string
	Headers        []headerMatch
	Bytes          int64
}

// headerMatch is one condition on a request header: its value is Exact, or a whole number from Start up to but not
// including End, or, with neither, the header is there. Invert turns it round. An inverted range does not match a
// request without the header.
type headerMatch struct {
	Name, Exact string
	Start, End  int64
	Invert      bool
}

// charges is the rules of one holding, whose routes name it under namespace. Exactly one of them matches any request
// Envoy lets reach the filters.
func (h holding) charges(namespace string) []charge {
	const length = "content-length"
	present := func(name string) headerMatch { return headerMatch{Name: name} }
	absent := func(name string) headerMatch { return headerMatch{Name: name, Invert: true} }
	declares := func(from, to int64) headerMatch { return headerMatch{Name: length, Start: from, End: to + 1} }
	// Envoy refuses a length that is no whole number, so one outside 0 to most is one above most.
	above := func(most int64) headerMatch { return headerMatch{Name: length, End: most + 1, Invert: true} }
	chunked := heldMarks[0].Name
	http2 := headerMatch{Name: heldMarks[1].Name, Exact: "HTTP/2"}
	notHTTP2 := http2
	notHTTP2.Invert = true

	var list []charge
	add := func(bytes int64, headers ...headerMatch) {
		list = append(list, charge{Namespace: namespace, Key: h.key(), Headers: headers, Bytes: bytes})
	}
	if h == limited(0) {
		// Every request takes the smallest charge, whatever its length.
		add(smallestCharge, present(":method"))
		return list
	}
	// Over HTTP/1.1 a request with neither a length nor a chunked body has no body. Over HTTP/2 one without a length may
	// have one, and its headers do not say.
	add(smallestCharge, absent(length), absent(chunked), notHTTP2)
	add(h.HTTP1, present(chunked))
	add(h.HTTP2, absent(length), http2)
	add(smallestCharge, declares(0, smallestCharge))
	add(0, declares(smallestCharge+1, h.HTTP1))
	if h.HTTP1 == h.HTTP2 {
		add(h.HTTP1, above(h.HTTP1))
		return list
	}
	add(h.HTTP1, above(h.HTTP1), notHTTP2)
	add(0, declares(h.HTTP1+1, h.HTTP2), http2)
	add(h.HTTP2, above(h.HTTP2), http2)
	return list
}

// coveredRoute is a route the budget covers, with the words a problem names it by.
type coveredRoute struct {
	holding
	name string
}

func coveredRoutes(in generator.Input) []coveredRoute {
	var list []coveredRoute
	for i := range in.Gateway.Routes {
		route := &in.Gateway.Routes[i]
		if h := routeHolding(in.Gateway, route); h.covered() {
			list = append(list, coveredRoute{h, fmt.Sprintf("route %q", route.Name.Value)})
		}
	}
	for _, r := range in.RPC {
		if h := rpcHolding(in.Gateway, r); h.covered() {
			list = append(list, coveredRoute{h, fmt.Sprintf("the method %s/%s", r.Service, r.Method.Method)})
		}
	}
	return list
}

// heldBodies is the data of the budget's filter, nil when the file does not write envoy.held_bodies or no route holds
// whole bodies. It refuses a file in which the budget cannot do what the key says: a route whose largest charge Envoy
// does not take, or one whose largest charge is above the whole budget, which would answer such a request 429 forever.
func heldBodies(in generator.Input) (data, error) {
	budget := in.Gateway.Envoy.HeldBodies
	routes := coveredRoutes(in)
	if len(routes) == 0 {
		return nil, nil
	}
	largest := slices.MaxFunc(routes, func(a, b coveredRoute) int { return cmp.Compare(a.HTTP2, b.HTTP2) })
	var problems model.Problems
	switch {
	case largest.HTTP2 > largestCharge:
		problems.Add(budget.Pos, "envoy.held_bodies cannot count %s: the most one request to it is charged is above what "+
			"Envoy counts for one request, %d bytes; write a smaller max_request_bytes, or leave envoy.held_bodies out",
			largest.name, largestCharge)
	case largest.HTTP2 > budget.Size.Bytes && largest.HTTP1 != largest.HTTP2:
		problems.Add(budget.Size.Pos, "envoy.held_bodies.size must be at least %dMiB: %s has no max_request_bytes, so one "+
			"HTTP/2 request to it can make Envoy hold that much; write a larger size, or max_request_bytes on the method",
			largest.HTTP2>>20, largest.name)
	case largest.HTTP2 > budget.Size.Bytes:
		// No charge is below smallestCharge, so at that charge a smaller limit changes nothing.
		smaller := ", or a smaller max_request_bytes"
		if largest.HTTP2 == smallestCharge {
			smaller = ""
		}
		problems.Add(budget.Size.Pos, "envoy.held_bodies.size must be at least %d bytes, the most one request to %s is "+
			"charged; write a larger size%s", largest.HTTP2, largest.name, smaller)
	}
	if list := problems.Sorted(); list != nil {
		return nil, generator.Refused{Problems: list}
	}
	namespace := heldNamespace(in.Gateway.Envoy.Namespace)
	var charges []charge
	var written []holding
	for _, route := range routes {
		if !slices.Contains(written, route.holding) {
			written = append(written, route.holding)
			charges = append(charges, route.charges(namespace)...)
		}
	}
	return data{"Clients": in.Gateway.Envoy.RateLimitClients, "Charges": charges, "Size": budget.Size.Bytes,
		"Refill": budget.Refill.Bytes}, nil
}

// envoyRequestMillis is how long Envoy lets a service take on a route that writes no timeout (route_components.proto,
// RouteAction.timeout).
const envoyRequestMillis = 15000

// heldTimeouts is the copies of the filter that keeps timeouts.request on the covered routes, none without one.
func heldTimeouts(in generator.Input, shared data) []data {
	if len(coveredRoutes(in)) == 0 {
		return nil
	}
	return []data{shared}
}

// heldTimeout is a covered route's entry for that filter, none on a route the budget does not cover. timeouts.request:
// none has 0 milliseconds, which the router reads as no limit.
func (b *builder) heldTimeout(g *model.Gateway, h holding) []splice {
	if !h.covered() {
		return nil
	}
	millis := int64(envoyRequestMillis)
	if g.Timeouts.Request != nil {
		millis = g.Timeouts.Request.Millis
	}
	return []splice{{"held_timeout", b.fill("route-held-timeout.yaml", data{"Millis": millis})}}
}
