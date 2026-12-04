package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// keysDelay is how long the keys server waits before it answers a fetch, a fixed sleep well under the 2 s the Envoy
// output gives the token filter's fetch of its keys (filter-jwt-authn.yaml), so the fetch succeeds: the rows of a
// method's request limit on request-limit-keys.yaml show what a request within and over the limit gets while the proxy
// waits for the keys.
const keysDelay = 200 * time.Millisecond

// keys serves the signing keys of the battery's tokens, a JSON Web Key Set the battery writes for each run, over
// HTTPS at /jwks.json, for a file whose auth.jwt.keys is a URL (conformance/testdata/request-limit-keys.yaml). It runs
// in the proxy's network namespace, at the URL's 127.0.0.1, with the server certificate the battery makes, which names
// 127.0.0.1 and is the CA bundle auth.jwt.ca names. Every answer comes keysDelay after the request. It says it is
// listening only once its port is open, so the battery waits for that line before the rows that need the keys.
func keys(args []string) {
	flags := flag.NewFlagSet("keys", flag.ExitOnError)
	listen := flags.String("listen", "", "the TCP address to answer on")
	certificate := flags.String("certificate", "", "the PEM file of the server certificate")
	key := flags.String("key", "", "the PEM file of the certificate's key")
	set := flags.String("set", "", "the JSON Web Key Set file to serve")
	flags.Parse(args)
	if *listen == "" || *certificate == "" || *key == "" || *set == "" || flags.NArg() > 0 {
		usageError("keys needs -listen, -certificate, -key and -set, and nothing after them")
	}
	pair, err := tls.LoadX509KeyPair(*certificate, *key)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "stub keys on %s\n", *listen)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jwks.json" {
			http.NotFound(w, r)
			return
		}
		if !wait(r, keysDelay) {
			return
		}
		data, err := os.ReadFile(*set)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("content-type", "application/json")
		w.Write(data)
	})
	server := &http.Server{Handler: handler}
	if err := server.Serve(tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{pair}})); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
