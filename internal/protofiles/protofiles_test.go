package protofiles

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kitecorp/proxyfile/v2/internal/model"
	"github.com/kitecorp/proxyfile/v2/internal/rpc"
	"github.com/kitecorp/proxyfile/v2/internal/testsupport"
)

// Each row compiles a tree under testdata. The roots are written at g.yaml:8:23 and g.yaml:8:30, and the option at
// g.yaml:8:39, as rpc.proto's flow form puts them.
func TestMethods(t *testing.T) {
	forms := []string{"testdata/forms"}
	cases := []struct {
		name   string
		roots  []string
		option string
		// want is each method as its path, action, reports and position, then each problem; a row expects methods
		// or problems.
		want []string
	}{
		{name: "routed methods, sorted by path", roots: forms, option: "o.v1.route", want: []string{
			`/o.v1.S/Open action "" reports [] at testdata/forms/o/v1/s.proto:12:3`,
			`/o.v1.S/Read action "read" reports ["export"] at testdata/forms/o/v1/s.proto:8:3`,
		}},
		{name: "a message without reports, with another field", roots: forms, option: "o.v1.bare", want: []string{
			`/o.v1.S/Read action "own" reports [] at testdata/forms/o/v1/s.proto:8:3`,
		}},
		{name: "an option no method carries", roots: forms, option: "o.v1.unused"},
		{name: "a root's own descriptor.proto", roots: []string{"testdata/owncopy"}, option: "o.v1.route", want: []string{
			`/o.v1.S/Read action "read" reports [] at testdata/owncopy/o/v1/s.proto:16:3`,
		}},
		// testdata/linked is a symbolic link to forms: a root may be one, as a checkout's link to another often is.
		{name: "a root that is a symbolic link", roots: []string{"testdata/linked"}, option: "o.v1.route", want: []string{
			`/o.v1.S/Open action "" reports [] at testdata/linked/o/v1/s.proto:12:3`,
			`/o.v1.S/Read action "read" reports ["export"] at testdata/linked/o/v1/s.proto:8:3`,
		}},
		// A root is quoted, as every value a problem writes, so a root whose directory's name holds a newline is still
		// one line.
		{name: "a root that cannot be read", roots: []string{"testdata/missing"}, option: "o.v1.route", want: []string{
			`g.yaml:8:23: the root "testdata/missing" cannot be read: no such file or directory`,
		}},
		{name: "a root that cannot be read, with a newline in its name", roots: []string{"testdata/zq\nqz"}, option: "o.v1.route", want: []string{
			`g.yaml:8:23: the root "testdata/zq\nqz" cannot be read: no such file or directory`,
		}},
		{name: "a root that is not a directory", roots: []string{"testdata/forms/o/v1/s.proto"}, option: "o.v1.route", want: []string{
			`g.yaml:8:23: the root "testdata/forms/o/v1/s.proto" is not a directory`,
		}},
		{name: "a root with no .proto file", roots: []string{"testdata/empty"}, option: "o.v1.route", want: []string{
			`g.yaml:8:23: the root "testdata/empty" holds no .proto file`,
		}},
		{name: "one import path under two roots", roots: []string{"testdata/two/first", "testdata/two/second"}, option: "o.v1.route", want: []string{
			`testdata/two/second/a/v1/s.proto: the import path "a/v1/s.proto" is also under the root "testdata/two/first", which comes first in rpc.proto.roots`,
		}},
		{name: "a syntax error", roots: []string{"testdata/syntax"}, option: "o.v1.route", want: []string{
			"testdata/syntax/a/v1/s.proto:5:1: syntax error: expecting ';'",
		}},
		// d/v1/loose.proto imports a file no root holds too, but it declares no service and no service file imports
		// it, so it is not compiled and its import is not named.
		{name: "imports that name no file", roots: []string{"testdata/imports"}, option: "o.v1.route", want: []string{
			`testdata/imports/a/v1/s.proto:5:8: the import "google/rpc/error_details.proto" is under no root of rpc.proto.roots and is not a standard google/protobuf file`,
			`testdata/imports/a/v1/s.proto:7:8: the import "c/v1/missing.proto" is under no root of rpc.proto.roots and is not a standard google/protobuf file`,
			`testdata/imports/b/v1/types.proto:5:8: the import "nowhere/y.proto" is under no root of rpc.proto.roots and is not a standard google/protobuf file`,
		}},
		{name: "an unknown type", roots: []string{"testdata/unknown"}, option: "o.v1.route", want: []string{
			"testdata/unknown/a/v1/s.proto:6:9: method a.v1.S.M: unknown request type Missing",
		}},
		// An option's action or report that holds a control character other than tab is refused at its method, each value
		// once, as a key or a value of the proxyfile is; Tab, whose action holds a tab, is routed.
		{name: "a control character in an action or a report", roots: []string{"testdata/control"}, option: "o.v1.route", want: []string{
			`testdata/control/o/v1/s.proto:18:3: the action "a\nb" contains a newline; no key or value may hold a control character other than tab`,
			`testdata/control/o/v1/s.proto:21:3: the action "a\rb" contains a carriage return; no key or value may hold a control character other than tab`,
			`testdata/control/o/v1/s.proto:24:3: the action "a\x00b" contains NUL; no key or value may hold a control character other than tab`,
			`testdata/control/o/v1/s.proto:27:3: the report "c\x01d" contains the control character U+0001; no key or value may hold a control character other than tab`,
		}},
		{name: "a method declared twice", roots: []string{"testdata/twice"}, option: "o.v1.route", want: []string{
			`testdata/twice/a/v1/s.proto:7:7: symbol "a.v1.S.M" already defined at a/v1/s.proto:6:7`,
		}},
		{name: "no compiled file defines the option", roots: forms, option: "o.v1.rout", want: []string{
			"g.yaml:8:39: no compiled file defines the option o.v1.rout; the compiled files are those under the roots that declare a service, and the files they import",
		}},
		{name: "a message, not an option", roots: forms, option: "o.v1.Route", want: []string{
			"g.yaml:8:39: o.v1.Route is a message, not an option",
		}},
		{name: "a field, not an option", roots: forms, option: "o.v1.Route.action", want: []string{
			"g.yaml:8:39: o.v1.Route.action is a field, not an option",
		}},
		{name: "not a method option", roots: forms, option: "o.v1.message_route", want: []string{
			"g.yaml:8:39: the option o.v1.message_route extends google.protobuf.MessageOptions, not google.protobuf.MethodOptions",
		}},
		{name: "a string", roots: forms, option: "o.v1.text", want: []string{
			"g.yaml:8:39: the option o.v1.text holds a string, not one message",
		}},
		{name: "a list of messages", roots: forms, option: "o.v1.routes", want: []string{
			"g.yaml:8:39: the option o.v1.routes holds a list of messages, not one",
		}},
		// A kind that starts with u is read "you", so it takes a; bytes is plural already.
		{name: "a uint32", roots: forms, option: "o.v1.count", want: []string{
			"g.yaml:8:39: the option o.v1.count holds a uint32, not one message",
		}},
		{name: "an int64", roots: forms, option: "o.v1.size", want: []string{
			"g.yaml:8:39: the option o.v1.size holds an int64, not one message",
		}},
		{name: "a list of bytes", roots: forms, option: "o.v1.blobs", want: []string{
			"g.yaml:8:39: the option o.v1.blobs holds a list of bytes, not one message",
		}},
		{name: "no action", roots: forms, option: "o.v1.no_action", want: []string{
			"g.yaml:8:39: the option's message o.v1.NoAction has no field action that holds one string",
		}},
		{name: "reports not a list of strings", roots: forms, option: "o.v1.bad_reports", want: []string{
			"g.yaml:8:39: the field reports of the option's message o.v1.BadReports is not a list of strings",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var roots []Root
			for i, dir := range c.roots {
				roots = append(roots, Root{Dir: dir, Pos: model.Pos{File: "g.yaml", Line: 8, Column: 23 + 7*i}})
			}
			methods, _, problems := Methods(Source{Roots: roots, Option: c.option, OptionPos: model.Pos{File: "g.yaml", Line: 8, Column: 39}})
			if methods != nil && problems != nil {
				t.Errorf("Methods returned methods %v next to problems", methods)
			}
			var got []string
			for _, m := range methods {
				got = append(got, fmt.Sprintf("/%s/%s action %q reports %q at %s:%d:%d", m.Service, m.Method, m.Action, m.Reports, m.Pos.File, m.Pos.Line, m.Pos.Column))
			}
			got = append(got, testsupport.ProblemStrings(problems)...)
			if !slices.Equal(got, c.want) {
				t.Errorf("methods and problems = %q, want %q", got, c.want)
			}
		})
	}
}

// A method's request limit is the field max_request_bytes of the option's message, read as the reports are: from a
// message that has the field, on a method that sets it, and 0 on a method that leaves it out. The field must hold one
// uint32, as the methods file's key holds a whole number, so a message whose field holds anything else is refused at
// the option key, where the option's form is checked. The root is written at g.yaml:8:23 and the option at
// g.yaml:8:39, as in TestMethods.
func TestProtoOptionLimit(t *testing.T) {
	cases := []struct {
		name, root string
		path       string // the method whose limit the row reads
		// want is the method's limit, as "max_request_bytes N", or the problems.
		want []string
	}{
		{name: "a method that sets the limit", root: "testdata/limit", path: "/shop.v1.CartService/AddItem",
			want: []string{"max_request_bytes 2048"}},
		{name: "a method that leaves it out", root: "testdata/limit", path: "/shop.v1.CartService/GetCart",
			want: []string{"max_request_bytes 0"}},
		{name: "a field that holds a string", root: "testdata/limittext", path: "/shop.v1.CartService/AddItem", want: []string{
			"g.yaml:8:39: the field max_request_bytes of the option's message shop.v1.Route is not one uint32",
		}},
		// The buffer filter holds a request until it ends, so on a method that takes a stream of requests the limit
		// would count the whole stream, and the service would read no message until the client ends it. Such a method
		// is refused at its own line when it sets the limit; one that streams its answers is read as a unary one.
		{name: "a client-streaming method that sets the limit", root: "testdata/limitclientstream", path: "/shop.v1.CartService/AddItem",
			want: []string{"testdata/limitclientstream/shop/v1/cart.proto:21:3: the field max_request_bytes of the option's message " +
				"shop.v1.Route must be 0 on shop.v1.CartService/Upload, which takes a stream of requests; it sets 2048"}},
		{name: "a server-streaming method that sets the limit", root: "testdata/limitstreams", path: "/shop.v1.CartService/Watch",
			want: []string{"max_request_bytes 2048"}},
		{name: "a client-streaming method that leaves it out", root: "testdata/limitstreams", path: "/shop.v1.CartService/Sync",
			want: []string{"max_request_bytes 0"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			methods, _, problems := Methods(Source{Roots: []Root{{Dir: c.root, Pos: model.Pos{File: "g.yaml", Line: 8, Column: 23}}},
				Option: "shop.v1.route", OptionPos: model.Pos{File: "g.yaml", Line: 8, Column: 39}})
			if methods != nil && problems != nil {
				t.Errorf("Methods returned methods %v next to problems", methods)
			}
			got := testsupport.ProblemStrings(problems)
			for _, m := range methods {
				if "/"+m.Service+"/"+m.Method == c.path {
					got = append(got, fmt.Sprintf("max_request_bytes %d", limitOf(t, m)))
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("the limit or the problems = %q, want %q", got, c.want)
			}
		})
	}
}

// limitOf is m's request limit as the RPC table writes it for m's route, or 0 when the table writes none: a limit read
// from a .proto option is the one the routes carry, and the table is where a route's limit is written out.
func limitOf(t *testing.T, m rpc.Method) uint64 {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal(rpc.Table([]rpc.Route{{Method: m}}), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("the RPC table of %s/%s does not read back as one row: %v", m.Service, m.Method, err)
	}
	limit, _ := rows[0]["max_request_bytes"].(float64)
	return uint64(limit)
}

// A root that is a symbolic link whose target is missing cannot be read, as a missing directory cannot: the proxyfile's
// reader compares it with the other roots by the text of its path and leaves it to this problem.
func TestMethodsRootLinkToNothing(t *testing.T) {
	link := filepath.Join(t.TempDir(), "broken")
	if err := os.Symlink("missing", link); err != nil {
		t.Fatal(err)
	}
	_, _, problems := Methods(Source{Roots: []Root{{Dir: link, Pos: model.Pos{File: "g.yaml", Line: 8, Column: 23}}}, Option: "o.v1.route"})
	want := []string{"g.yaml:8:23: the root " + strconv.Quote(link) + " cannot be read: no such file or directory"}
	if got := testsupport.ProblemStrings(problems); !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}
}

// protocompile names the other place of a symbol declared twice by its import path, as it is, so a .proto file whose
// name holds a newline would print the problem on two lines; the problem quotes the file and escapes the message.
func TestMethodsFileNameWithANewline(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	testsupport.WriteFile(t, filepath.Join(dir, "a", "v1", "x\ny.proto"),
		"syntax = \"proto3\";\npackage a.v1;\nmessage E {}\nmessage E {}\nservice S { rpc M(E) returns (E); }\n")
	_, _, problems := Methods(Source{Roots: []Root{{Dir: dir, Pos: model.Pos{File: "g.yaml", Line: 8, Column: 23}}}, Option: "o.v1.route"})
	got := testsupport.ProblemStrings(problems)
	for i := range got {
		got[i] = strings.ReplaceAll(got[i], dir, "<dir>")
	}
	want := []string{`"<dir>/a/v1/x\ny.proto":4:9: symbol "a.v1.E" already defined at a/v1/x\ny.proto:3:9`}
	if !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}
}
