package read

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"

	"github.com/kitecorp/proxyfile/v2/internal/model"
	"github.com/kitecorp/proxyfile/v2/internal/origins"
)

// rules holds the checks no single key can fail: a name that must match a declaration, two entries that clash, and
// a key that means nothing beside another.
type rules struct {
	model.Problems
	g *model.Gateway
}

func meaning(g *model.Gateway) []model.Problem {
	r := rules{g: g}
	r.routes()
	if g.Auth != nil {
		r.service("auth:", g.Auth.Service, model.HTTP)
	}
	// envoy --mode validate generates no network traffic (its command-line documentation says so), so it accepts two
	// listeners on one port; the gateway fails only when it starts.
	if g.Admin != nil && g.Admin.Number == g.Listen.Number {
		r.Add(g.Admin.Pos, "listen and admin are the same port %d", g.Admin.Number)
	}
	// Envoy would accept a gateway with no service or no route and answer 404 to every request.
	if len(g.Services) == 0 {
		r.Add(g.ServicesPos, "no service is declared")
	}
	if len(g.Routes) == 0 {
		r.Add(g.RoutesPos, "the routes list is empty")
	}
	// Every reference to a service needs a port of its protocol (service below refuses one without), so nothing can
	// send a request to a service that declares none.
	for _, service := range g.Services {
		if len(service.Ports) == 0 {
			r.Add(service.Pos, "service %q declares no port", service.Name)
		}
		r.hash(service)
		r.health(service)
	}
	return r.Sorted()
}

// health refuses a check with nothing to check, a check of a port the service does not have, and a timeout no shorter
// than the interval. The defaults count: a written interval of 1s is refused against the default timeout of 2s, and
// the message then points at the interval, the one of the two that was written.
func (r *rules) health(service model.Service) {
	h := service.Health
	if h == nil {
		return
	}
	if h.Path == nil && h.GRPC == nil {
		r.Add(h.Pos, "service %q: health needs path or grpc", service.Name)
	}
	if _, ok := service.Port(model.HTTP); h.Path != nil && !ok {
		r.Add(h.Path.Pos, "service %q: health.path needs an http port", service.Name)
	}
	if _, ok := service.Port(model.GRPC); h.GRPC != nil && !ok {
		r.Add(h.GRPC.Pos, "service %q: health.grpc needs a grpc port", service.Name)
	}
	if h.Timeout.Millis >= h.Interval.Millis {
		r.Add(cmp.Or(h.Timeout.Pos, h.Interval.Pos), "service %q: health.timeout %s must be shorter than health.interval %s",
			service.Name, model.FormatSeconds(h.Timeout.Millis), model.FormatSeconds(h.Interval.Millis))
	}
}

// hash refuses balance hash without hash, which would leave the hash policy empty, and hash beside any other balance,
// which no proxy would read.
func (r *rules) hash(service model.Service) {
	hashing := service.Balance.Value == "hash"
	switch {
	case hashing && service.Hash == nil:
		r.Add(service.Balance.Pos, "service %q: balance hash needs hash", service.Name)
	case !hashing && service.Hash != nil:
		r.Add(service.Hash.Pos, "service %q: hash is written, but balance is not hash", service.Name)
	}
}

func (r *rules) routes() {
	first := r.g.RPCEntry()
	var plain []*model.Route
	for i := range r.g.Routes {
		route := &r.g.Routes[i]
		if route.RPC == nil {
			r.route(route, plain)
			plain = append(plain, route)
			continue
		}
		if route != first {
			r.Add(route.Pos, "the routes have more than one rpc entry (the first is %s)", first.Pos.Where())
		}
		// With no target the entry sends no RPC method anywhere, the same mistake as a routes list with nothing in it.
		if len(route.RPC.Targets) == 0 {
			r.Add(route.RPC.ToPos, "rpc: the to mapping is empty")
		}
		for _, target := range route.RPC.Targets {
			r.service("rpc:", target.Service, model.GRPC)
		}
	}
}

// route checks one plain route against itself and against the plain routes written before it.
func (r *rules) route(route *model.Route, earlier []*model.Route) {
	name := route.Name.Value
	r.service(fmt.Sprintf("route %q:", name), route.To, model.HTTP)
	if name == "rpc" {
		r.Add(route.Name.Pos, "a route may not be named rpc: that name marks the place of the RPC routes")
	}
	// A route's name is what the request log writes for its requests (route: "%ROUTE_NAME%" in
	// internal/envoy/fragments/log-request.yaml), so two routes with one name could not be told apart there.
	if i := slices.IndexFunc(earlier, func(e *model.Route) bool { return e.Name.Value == name }); i >= 0 {
		r.Add(route.Name.Pos, "route %q is declared twice (the first is %s)", name, earlier[i].Name.Pos.Where())
	}
	// Routes are tried in the order written, so a later route with the same match is never reached.
	sameMatch := func(e *model.Route) bool {
		return e.Match == route.Match && e.Value.Value == route.Value.Value && e.Method == route.Method
	}
	if i := slices.IndexFunc(earlier, sameMatch); i >= 0 {
		r.Add(route.Pos, "route %q matches what route %q %s matches", name, earlier[i].Name.Value, earlier[i].Pos.Where())
	}
	// auth: off turns off the check and the token check, so it needs one of them: ask or jwt.
	if route.AuthOff != nil && r.g.Auth == nil && r.g.JWT == nil {
		r.Add(route.AuthOff.Pos, "route %q turns auth off, but no auth is declared", name)
	}
	if route.Match != model.Pattern {
		return
	}
	if route.Rewrite != nil {
		r.Add(route.Rewrite.Pos, "route %q: rewrite works with prefix or path, not with pattern", name)
	}
	// Envoy's safe_regex is RE2, whose syntax Go's regexp accepts except for \C.
	if _, err := regexp.Compile(route.Value.Value); err != nil {
		r.Add(route.Value.Pos, "route %q: the pattern does not compile: %v", name, err)
	}
}

// OriginChecks refuses an environment's ask_unlisted that names a service that is not declared or has no http port,
// as auth.ask is refused, and a header of an environment that another key gives a meaning. It reads the origins apart
// from the proxyfile, because an origins file holds them when "origins" names one, and render.Read reads that file
// after the proxyfile.
func OriginChecks(g *model.Gateway, file *origins.File) []model.Problem {
	r := rules{g: g}
	for _, environment := range file.Environments {
		if check := environment.AskUnlisted; check != nil {
			r.service(fmt.Sprintf("environment %q:", environment.Name), check.Service, model.HTTP)
		}
		r.headers(environment)
	}
	return r.Sorted()
}

// headers refuses a header an environment writes that the proxyfile gives another meaning. A client's copy of a written
// header is removed in every environment, so the token of auth.jwt would never arrive, and the auth check, asked only
// of a request with the header auth.only_with_header names, would be asked in no environment but the ones that write
// it. A check's answer and a token's claims are set after the environment's headers, over them. A service whose
// hash.header is written would hash one value for each environment, and send all its requests to one backend. The names
// that have a meaning in every gateway, the question headers among them, are the format's to refuse
// (format.writtenHeaderExcept).
func (r *rules) headers(environment origins.Environment) {
	type taken struct {
		headers []model.Header
		as      string // completes `headers: "<name>" is ...`
	}
	var all []taken
	if r.g.Auth != nil {
		all = append(all, taken{[]model.Header{{Name: r.g.Auth.OnlyWithHeader}}, "the header auth.only_with_header names"},
			taken{r.g.Auth.Accept, "a header auth.accept names"})
	}
	if r.g.JWT != nil {
		var claims []model.Header
		for _, claim := range r.g.JWT.Claims {
			claims = append(claims, model.Header{Name: claim.Header})
		}
		all = append(all, taken{claims, "a header auth.jwt.claims names"},
			taken{[]model.Header{{Name: r.g.JWT.Header}}, "the header that carries the token of auth.jwt"})
	}
	for _, service := range r.g.Services {
		if service.Hash != nil {
			all = append(all, taken{[]model.Header{{Name: service.Hash.Header}},
				fmt.Sprintf("the header services.%s.hash.header names", service.Name)})
		}
	}
	for _, header := range environment.Headers {
		for _, t := range all {
			if slices.ContainsFunc(t.headers, func(e model.Header) bool { return e.Covers(model.Header{Name: header.Name}) }) {
				r.Add(header.Pos, "environment %q: headers: %q is %s", environment.Name, header.Name, t.as)
			}
		}
	}
}

// service reports a reference to a service that is not declared, or that has no port for the protocol the
// reference needs. subject starts the message, naming what refers to the service.
func (r *rules) service(subject string, ref model.Text, protocol model.Protocol) {
	service := r.g.Service(ref.Value)
	if service == nil {
		r.Add(ref.Pos, "%s the service %q is not declared", subject, ref.Value)
		return
	}
	if _, ok := service.Port(protocol); !ok {
		r.Add(ref.Pos, "%s the service %q has no %s port", subject, ref.Value, protocol)
	}
}
