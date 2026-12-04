// Stub plays every backend of examples/full, its auth check, its DNS resolver and its tracing collector, and the keys
// server of the battery's tokens, for the conformance battery. It uses the standard library only, so the battery adds
// nothing to go.mod and nothing to the released program.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"
)

const usage = `usage: stub serve -service <name> -instance <id> -ports <port>[,<port>...] [-state <dir>] [-hang <duration>]
       stub hold -port <port>
       stub dns -listen <addr> <name>=<ipv4>...
       stub collector
       stub keys -listen <addr> -certificate <file> -key <file> -set <file>
       stub fetch <url>`

func main() {
	if len(os.Args) < 2 {
		usageError("no command")
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "hold":
		hold(os.Args[2:])
	case "dns":
		dns(os.Args[2:])
	case "collector":
		collector(os.Args[2:])
	case "keys":
		keys(os.Args[2:])
	case "fetch":
		fetch(os.Args[2:])
	default:
		usageError(fmt.Sprintf("unknown command %q", os.Args[1]))
	}
}

// usageError exits 2, the code the flag package exits with on a flag it cannot read, so every wrong command line
// ends the same way.
func usageError(problem string) {
	fmt.Fprintf(os.Stderr, "stub: %s\n%s\n", problem, usage)
	os.Exit(2)
}

// serve answers on every port of one backend with the same handler, until a signal tells it to refuse connections.
func serve(args []string) {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	service := flags.String("service", "", "the service the echo names: shop, catalog or accounts")
	instance := flags.String("instance", "", "the instance the echo names, such as shop-1")
	ports := flags.String("ports", "", "the ports to answer on, separated by commas")
	state := flags.String("state", "/state", "the folder every backend shares, which remembers each x-stub-fail-first key")
	// 3s is twice the full example's auth.timeout of 1500ms, and three times the 1s the gateway waits for an origin
	// check, so the proxy gives up on a check that hangs.
	hang := flags.Duration("hang", 3*time.Second,
		"how long the auth check waits before it answers the token hang, and the origin check the origin https://late.example")
	flags.Parse(args)
	if *service == "" || *instance == "" || *ports == "" || flags.NArg() > 0 {
		usageError("serve needs -service, -instance and -ports, and nothing after them")
	}
	handler := &backend{service: *service, instance: *instance, state: *state, hang: *hang}
	// One port answers HTTP/1.1 and HTTP/2 without TLS, because the full example sends HTTP and gRPC to the same
	// port of accounts.
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	errs := make(chan error)
	listen := func() []*http.Server {
		var servers []*http.Server
		for _, port := range strings.Split(*ports, ",") {
			server := &http.Server{Addr: ":" + port, Handler: handler, Protocols: &protocols}
			// Only a signal closes a server, so one that returns for another reason has failed, and a backend
			// missing a port must not go on.
			go func() {
				if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
					errs <- err
				}
			}()
			servers = append(servers, server)
		}
		return servers
	}
	servers := listen()
	fmt.Fprintf(os.Stderr, "stub %s/%s on %s\n", *service, *instance, *ports)
	// A row that needs a backend to refuse connections, as one that is down does, signals the container:
	// refuseSignal closes every port and every open connection, so the kernel refuses the next connection with a
	// reset, and acceptSignal opens the ports again. A closed http.Server cannot serve again, so acceptSignal starts
	// new ones.
	signals := make(chan os.Signal, 1)
	if refuseSignal != nil {
		signal.Notify(signals, refuseSignal, acceptSignal)
	}
	for {
		select {
		case err := <-errs:
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		case s := <-signals:
			switch {
			case s == refuseSignal && servers != nil:
				for _, server := range servers {
					server.Close()
				}
				servers = nil
				fmt.Fprintf(os.Stderr, "stub %s/%s refuses connections\n", *service, *instance)
			case s == acceptSignal && servers == nil:
				servers = listen()
				fmt.Fprintf(os.Stderr, "stub %s/%s on %s again\n", *service, *instance, *ports)
			}
		}
	}
}

// hold plays a service that takes no connection: it listens on port and never accepts, and first fills the
// listener's queue with connections of its own, so the kernel drops the opening packet of every connection after
// them and a client's connect waits until its own time runs out, as one to an address that answers nothing does
// (Linux drops a SYN while a listener's queue of accepted connections is full, tcp_conn_request in
// net/ipv4/tcp_input.c). The battery runs it with net.core.somaxconn at 1, so the queue holds two (the kernel takes
// one past the backlog) and fills at once; a dial that times out is the sign it is full.
func hold(args []string) {
	flags := flag.NewFlagSet("hold", flag.ExitOnError)
	port := flags.String("port", "", "the port that takes no connection")
	flags.Parse(args)
	if *port == "" || flags.NArg() > 0 {
		usageError("hold needs -port, and nothing after it")
	}
	listener, err := net.Listen("tcp", ":"+*port)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var queued []net.Conn
	for {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+*port, 500*time.Millisecond)
		if err != nil {
			break
		}
		queued = append(queued, conn)
		// A queue this long is not the one the battery sets up, and filling it would hold a file for each.
		if len(queued) > 64 {
			fmt.Fprintf(os.Stderr, "stub: the queue of %s held %d connections and did not fill; run hold with net.core.somaxconn at 1\n", *port, len(queued))
			os.Exit(1)
		}
	}
	fmt.Fprintf(os.Stderr, "stub holds %s, its queue full with %d connections\n", *port, len(queued))
	// The listener and the queued connections stay open until the container stops; waiting on a signal keeps the
	// program running without a goroutine to wake it.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	<-stop
	listener.Close()
}

// dns answers the queries the proxy's resolver sends, from the records on the command line.
func dns(args []string) {
	flags := flag.NewFlagSet("dns", flag.ExitOnError)
	listen := flags.String("listen", ":53", "the UDP address to answer on")
	flags.Parse(args)
	records := map[string]net.IP{}
	for _, record := range flags.Args() {
		name, address, _ := strings.Cut(record, "=")
		ip := net.ParseIP(address).To4()
		if name == "" || ip == nil {
			usageError(fmt.Sprintf("dns record %q is not <name>=<ipv4>", record))
		}
		records[strings.ToLower(name)] = ip
	}
	conn, err := net.ListenPacket("udp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "dns on %s answering %s\n", *listen, strings.Join(flags.Args(), " "))
	resolve(conn, records)
}

// fetch prints the status and body of one GET and exits 0 only on 200. The battery runs it inside the proxy's
// network namespace to ask whether the proxy is ready, because the proxy's image has no shell and its admin
// listener answers on 127.0.0.1 only.
func fetch(args []string) {
	if len(args) != 1 {
		usageError("fetch needs one URL")
	}
	// A timeout keeps one stalled try from using up the battery's whole wait for the proxy.
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("%d %s", resp.StatusCode, body)
	if resp.StatusCode != http.StatusOK {
		os.Exit(1)
	}
}
