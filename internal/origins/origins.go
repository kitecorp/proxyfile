// Package origins reads the browser origins: the CORS settings every environment shares and, for each environment,
// its hosts, the browser origins it admits, the rpc services it serves and the headers written on its requests. They
// are written in the proxyfile, or in an origins file it names.
package origins

import (
	"regexp"
	"slices"
	"strings"

	"github.com/kitecorp/proxyfile/v2/internal/format"
	"github.com/kitecorp/proxyfile/v2/internal/input"
	"github.com/kitecorp/proxyfile/v2/internal/model"
	"github.com/kitecorp/proxyfile/v2/internal/tree"
)

// File is the origins after reading, from either place, with every rule below checked.
type File struct {
	CORS         CORS
	Environments []Environment // written order
}

// CORS is the cors key: each value "" when not written. KeyPos is where each written key is, by its path
// (cors.max_age), which a generator names a value's refusal by, so that it points at the value's own key: in block
// style the cors mapping starts on its first key's line, another key's for every value but the first. KeyPos is nil
// when cors is not written.
type CORS struct {
	AllowMethods, AllowHeaders, ExposeHeaders, MaxAge string
	KeyPos                                            map[string]model.Pos
}

type Environment struct {
	Name                     string
	Hosts, Origins, Patterns []string     // nil when not written or empty
	AskUnlisted              *Check       // nil when ask_unlisted is not written
	Services                 []model.Text // the rpc services it serves, by full name; nil when not written: it serves every route
	Headers                  []Header     // written order; nil when not written or empty
	Pos                      model.Pos    // the environment's mapping in an origins file; its key in the proxyfile
}

// Header is one entry of an environment's headers: a request header the gateway writes on its requests.
type Header struct {
	Name, Value string
	Pos         model.Pos // the header's name
}

// Check is an environment's ask_unlisted: the service and the path asked about a browser origin that the environment's
// lists and hosts do not admit, and the question it is asked.
type Check struct {
	Service  model.Text // at the position of ask_unlisted's value, which the rule of a declared service names
	Path     string
	Question string // "" when question is not written
}

// Listed says whether the environment admits origins by a list, origins or patterns: only such an environment answers
// a browser with CORS headers, so each generator writes those lines for it alone.
func (e Environment) Listed() bool {
	return len(e.Origins) > 0 || len(e.Patterns) > 0
}

// list is the rule of one list of an environment: each value has the form valid admits, and the values are sorted
// in byte order with none twice, so each value has one place, and adding or removing one moves no other.
type list struct {
	key, value string // the list's key and one value of it, as the messages name them
	valid      func(string) bool
	expect     string // completes `the <value> "<text>" is not ...`
}

var (
	// Envoy lowers each domain before it stores it (RouteMatcher in source/common/router/config_impl.cc), so two
	// hosts that differ only in case would be one domain written twice there; admitting lower case only makes the
	// check's comparison the same as Envoy's.
	hostForm = regexp.MustCompile(`^[a-z0-9.-]+$`)
	// A browser sends Origin as scheme://host[:port] with no path (the HTML standard's serialization of an origin), so
	// an origin with a path would never match. Case would not stop a match, because the generator writes each origin's
	// matcher with ignore_case: true; lower case keeps one spelling of each origin, so the order rule sees the same
	// origin written twice.
	originForm  = regexp.MustCompile(`^https?://[a-z0-9.-]+(:[0-9]{1,5})?$`)
	patternForm = regexp.MustCompile(`^https?://[a-z0-9.*-]+(:([0-9]{1,5}|\*))?$`)

	hostList   = list{key: "hosts", value: "host", valid: hostForm.MatchString, expect: "a lower-case host name without a port"}
	originList = list{key: "origins", value: "origin", valid: originForm.MatchString, expect: "scheme://host[:port] in lower case"}
	// A value without a * belongs in origins, which compares it exactly.
	patternList = list{key: "patterns", value: "pattern", expect: "scheme://host[:port] with a *",
		valid: func(p string) bool { return strings.Contains(p, "*") && patternForm.MatchString(p) }}
)

// Read reads the origins file at path, which is JSON read as YAML so that a problem names its line. It returns the
// origins and the tree the format check accepted, in which render.Read finds the keys its target refuses, or the
// problems of the first step that finds any: reading the file, its syntax, the format check, then the rules below.
func Read(path string) (*File, *tree.Node, []model.Problem) {
	root, problems := input.Checked(path, format.Origins)
	if problems != nil {
		return nil, nil, problems
	}
	holder := root.Get("environments")
	var list []writtenEnvironment
	for _, item := range holder.Items {
		name := item.Get("name")
		list = append(list, writtenEnvironment{name: name.Text, namePos: name.Pos, pos: item.Pos, item: item})
	}
	file, problems := read(root.Get("cors"), holder, "the file names no environment", list)
	if problems != nil {
		return nil, nil, problems
	}
	return file, root, nil
}

// Inline reads the origins written in the proxyfile: environments is its origins mapping, which the format check
// accepted, and cors its cors mapping, or nil when not written. Each entry is one environment, named by its key.
func Inline(cors, environments *tree.Node) (*File, []model.Problem) {
	var list []writtenEnvironment
	for _, entry := range environments.Entries {
		list = append(list, writtenEnvironment{name: entry.Key, namePos: entry.KeyPos, pos: entry.KeyPos, item: entry.Value})
	}
	return read(cors, environments, `"origins" names no environment`, list)
}

// writtenEnvironment is one environment as either place writes it: its name, where a problem with the name points,
// where the environment is, and the mapping of its lists.
type writtenEnvironment struct {
	name         string
	namePos, pos model.Pos
	item         *tree.Node
}

// read fills the File from the CORS mapping and the environments, applying every rule below, and returns it or the
// problems, sorted. holder is the node that holds the environments, and none the message when it holds none, which
// each place words for itself.
func read(cors, holder *tree.Node, none string, list []writtenEnvironment) (*File, []model.Problem) {
	r := reader{names: map[string]bool{}, firstWithHost: map[string]int{}}
	var keyPos map[string]model.Pos
	if cors != nil {
		keyPos = map[string]model.Pos{}
		for _, entry := range cors.Entries {
			keyPos["cors."+entry.Key] = entry.KeyPos
		}
	}
	file := &File{
		CORS: CORS{
			AllowMethods:  cors.GetText("allow_methods"),
			AllowHeaders:  cors.GetText("allow_headers"),
			ExposeHeaders: cors.GetText("expose_headers"),
			MaxAge:        cors.GetText("max_age"),
			KeyPos:        keyPos,
		},
		Environments: r.environments(holder, none, list),
	}
	if problems := r.Sorted(); problems != nil {
		return nil, problems
	}
	return file, nil
}

// reader applies the rules while it fills the File, because each problem names the position of a value and the
// File keeps none.
type reader struct {
	model.Problems
	// Both are only looked up, never ranged.
	names         map[string]bool
	firstWithHost map[string]int // the index of the first environment that lists the host
}

func (r *reader) environments(holder *tree.Node, none string, list []writtenEnvironment) []Environment {
	// The generator writes one virtual host per environment, and Envoy's router answers a request no route takes with
	// 404 (source/common/router/router.cc), so origins with no environment would refuse every request.
	if len(list) == 0 {
		r.Add(holder.Pos, "%s", none)
	}
	var environments []Environment
	for i, w := range list {
		name, item, hosts := w.name, w.item, w.item.Get("hosts")
		// The generator names each virtual host after its environment, and Envoy refuses a virtual host with an empty
		// name (min_len 1 on VirtualHost.name) or with no domain (min_items 1 on VirtualHost.domains), both in
		// api/envoy/config/route/v3/route_components.proto. The message about an empty name counts the environment from
		// 1, because there is no name to quote; the environment's other messages quote the empty name. A second
		// environment with no name is not also reported as listed twice.
		switch {
		case name == "":
			r.Add(w.namePos, "environment %d: the name is empty", i+1)
		case r.names[name]:
			r.Add(w.pos, "environment %q is listed twice", name)
		}
		r.names[name] = true
		if len(hosts.Items) == 0 {
			r.Add(hosts.Pos, "environment %q: hosts is empty", name)
		}
		r.hostsOnce(i, name, hosts)
		environments = append(environments, Environment{
			Name:        name,
			Hosts:       r.values(name, item, hostList),
			Origins:     r.values(name, item, originList),
			Patterns:    r.values(name, item, patternList),
			AskUnlisted: r.check(name, item),
			Services:    r.services(name, item),
			Headers:     headers(item),
			Pos:         w.pos,
		})
	}
	return environments
}

// check reads an environment's ask_unlisted with its question, nil when ask_unlisted is not written. A question with
// no check to ask it of is refused, as a key of the auth check is without auth.ask. Whether the service is declared is
// read against the proxyfile's services, which an origins file does not hold (read.OriginChecks).
func (r *reader) check(environment string, item *tree.Node) *Check {
	ask := item.Get("ask_unlisted")
	if ask == nil {
		if question := item.Entry("question"); question != nil {
			r.Add(question.KeyPos, "environment %q: question is written, but ask_unlisted is not", environment)
		}
		return nil
	}
	service, path := model.SplitAsk(ask.Text)
	return &Check{Service: model.Text{Value: service, Pos: ask.Pos}, Path: path, Question: item.GetText("question")}
}

// services reads the rpc services an environment serves, nil when not written. The format check holds the form of each
// name, and whether a routed method has it is read once the methods are (render.Read). An empty list is refused: such
// an environment would serve nothing, and read as a key that was not written it would serve every route.
func (r *reader) services(environment string, item *tree.Node) []model.Text {
	n := item.Get("services")
	if n == nil {
		return nil
	}
	if len(n.Items) == 0 {
		r.Add(n.Pos, "environment %q: services is empty", environment)
	}
	var services []model.Text
	var names []string
	for _, service := range n.Items {
		services = append(services, model.Text{Value: service.Text, Pos: service.Pos})
		names = append(names, service.Text)
	}
	r.ordered(environment, "services", n.Pos, names)
	return services
}

// headers reads the request headers written on an environment's requests, in the written order. The format check holds
// the form of each name and value.
func headers(item *tree.Node) []Header {
	n := item.Get("headers")
	if n == nil {
		return nil
	}
	var list []Header
	for _, entry := range n.Entries {
		list = append(list, Header{Name: entry.Key, Value: entry.Value.Text, Pos: entry.KeyPos})
	}
	return list
}

// values returns the texts of one list of an environment, after it checks each against the list's form and the
// whole against the list's order.
func (r *reader) values(environment string, item *tree.Node, rule list) []string {
	n := item.Get(rule.key)
	if n == nil {
		return nil
	}
	var texts []string
	for _, value := range n.Items {
		if !rule.valid(value.Text) {
			r.Add(value.Pos, "environment %q: the %s %q is not %s", environment, rule.value, value.Text, rule.expect)
		}
		texts = append(texts, value.Text)
	}
	r.ordered(environment, rule.key, n.Pos, texts)
	return texts
}

// ordered checks the order of the list written as key at pos: its texts are sorted in byte order with none twice.
func (r *reader) ordered(environment, key string, pos model.Pos, texts []string) {
	if !slices.Equal(texts, slices.Compact(slices.Sorted(slices.Values(texts)))) {
		r.Add(pos, "environment %q: the %s are not sorted, or list one twice", environment, key)
	}
}

// Envoy refuses a domain written twice in one route configuration ("Only unique values for domains are permitted",
// source/common/router/config_impl.cc), and the hosts of every environment go into the one route table. A host
// listed twice in one environment is left to the order rule, which refuses a value listed twice, so each mistake
// gets the one message that describes it.
func (r *reader) hostsOnce(environment int, name string, hosts *tree.Node) {
	for _, host := range hosts.Items {
		first, seen := r.firstWithHost[host.Text]
		if !seen {
			r.firstWithHost[host.Text] = environment
		} else if first != environment {
			r.Add(host.Pos, "environment %q: the host %q is in two environments", name, host.Text)
		}
	}
}

// PatternRegex keeps the meaning a Spring allowed-origin-pattern has: every character literal but *, which
// matches any run, dots included.
func PatternRegex(pattern string) string {
	return "^" + strings.Join(quotedParts(pattern), ".*") + "$"
}

// PatternPCRE is the PCRE2 expression of an origin pattern, which takes what PatternRegex takes. PatternRegex reads
// each * as .*, which PCRE2 tries at every length when the text does not match: 64 patterns of two * each stopped
// HAProxy 3.2.26 and 3.4.7 with one Origin of 8 KB, and held a worker of nginx 1.30.6 and 1.31.8 for 17 to 30 s with
// one of 6,321 bytes (measured). A text matches the pattern when it starts with the part before the first *, ends with the
// part after the last, and holds each part between them in order; the first place of each such part leaves the most
// room to the others, so each is matched there by an atomic group, which PCRE2 never tries again elsewhere, and the
// time grows with the Origin's length alone.
func PatternPCRE(pattern string) string {
	parts := quotedParts(pattern)
	written := "^" + parts[0]
	if last := len(parts) - 1; last > 0 {
		for _, part := range parts[1:last] {
			written += "(?>.*?" + part + ")"
		}
		written += ".*" + parts[last]
	}
	return written + "$"
}

// quotedParts is the pattern split at each *, each part quoted: QuoteMeta quotes every character RE2 reads as an
// operator, * among them, so the pattern is split first.
func quotedParts(pattern string) []string {
	parts := strings.Split(pattern, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return parts
}

// SameOriginRegex admits the service's own origin on one of its hosts, on either scheme and any port.
func SameOriginRegex(host string) string {
	return "^https?://" + regexp.QuoteMeta(host) + "(:[0-9]+)?$"
}

// OwnOriginRegex admits only the own origin on one of an environment's hosts: the host on https at the default port,
// which a browser writes with no port (the HTML standard's serialization of an origin). An environment that puts an
// origin no list holds to its check (ask_unlisted) admits only this one without asking, and gives it
// Access-Control-Allow-Origin, which grants a page at that very origin nothing. The host on http or on another port is
// another origin to a browser, so it is asked about as any origin no list holds, and never gains through the key an
// Access-Control-Allow-Origin it did not have without it.
func OwnOriginRegex(host string) string {
	return "^https://" + regexp.QuoteMeta(host) + "$"
}
