package conformance

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// echo is the stub's echo, read from the body or from field 1 of a gRPC message. encoding/json matches the stub's
// lower-case field names to these without tags. readEcho writes the bytes of each header HeaderBytes holds into
// Headers, so a row compares the bytes the service received.
type echo struct {
	Service, Instance, Port, Proto, Method, Path, Host string
	Attempt                                            int
	Headers, HeaderBytes                               map[string]string
	Body                                               string
	Trailers                                           map[string]string
	BodyBytes                                          int64 // shop's gRPC stub's count of the body bytes it read, when asked
}

// result is what came back for one request.
type result struct {
	status          int
	err             error // set when no answer came (a TLS refusal, a closed connection)
	header, trailer http.Header
	body            string // the answer's body as read, which answer.ownBody compares
	echo            *echo  // nil when no stub wrote the answer
	// stubError is set when the answer is a stub's own to a request its HTTP server could not read, which no handler
	// sees, so it carries no echo: Go's net/http server writes it with Content-Type: text/plain; charset=utf-8 and a
	// body that starts with the status code and its text, such as 400 Bad Request (conn.serve in net/http/server.go,
	// lines 2087 to 2124 of go1.27.4). It tells a request the proxy passed on, which the service could not read, from
	// the proxy's own refusal of it, which would otherwise read alike: a 4xx with no echo.
	stubError bool
	// first, for a request with then, is the status of the answer to the first request on the connection.
	first   int
	elapsed time.Duration
	// logs are the proxy's log lines for the request, read only for a row that compares them (logLines).
	logs map[string][]map[string]string
	// unread is set when an answer came that this reader cannot read, such as a :status coded with Huffman, which the
	// raw HTTP/2 reader does not decode: no row may take it for any answer, a refusal included (compare).
	unread string
}

// newClients makes the battery's clients: HTTP/1.1 and HTTP/2 with the client certificate the clients CA signed,
// HTTP/1.1 without one, HTTP/1.1 with the certificate another CA signed, and HTTP/1.1 with an expired one the clients
// CA signed. Each connects to listener whatever host a request names, and asks for the TLS server name a browser
// would (serverNameFor), so a request's Host header can name any environment's host. With plain, for a listener of a
// file that writes no tls, they speak plain HTTP instead, the HTTP/2 one with prior knowledge, as a gRPC client does;
// no certificate is sent, so the last three are HTTP/1.1 clients like the first, and only a file that writes tls runs
// the rows that use them.
func newClients(t testing.TB, files tlsFiles, plain bool, listener string) (http1, http2, http1NoCertificate, http1OtherCA, http1Expired *http.Client) {
	client := func(h2 bool, certificate *tls.Certificate) *http.Client {
		var protocols http.Protocols
		protocols.SetHTTP1(!h2)
		transport := &http.Transport{Protocols: &protocols, DialContext: toListener(listener)}
		if plain {
			protocols.SetUnencryptedHTTP2(h2)
		} else {
			protocols.SetHTTP2(h2)
			transport.TLSClientConfig = clientTLS(t, files, certificate)
		}
		return &http.Client{Transport: transport, Timeout: 20 * time.Second}
	}
	return client(false, &files.client), client(true, &files.client), client(false, nil), client(false, &files.otherCA),
		client(false, &files.expired)
}

// toListener dials listener whatever address a request's URL names: the URL names the host whose TLS server name a
// client asks for (sendOn), and every request goes to the proxy's one listener.
func toListener(listener string) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 20 * time.Second}).DialContext(ctx, network, listener)
	}
}

// serverNameFor is the TLS server name a client asks for when it sends r: r.serverName when the row names one, and
// otherwise r's host without its port, as a browser asks for the host it sends. nginx answers 421 to a request whose
// Host names another host than the server name, when it asks for client certificates (tls.clients.ca), so a row
// that asked for one name with another's Host would read that refusal and nothing of what it sends. An empty host, a
// host that is an IP address, for which a client asks for no server name, and one that holds a character other than a
// letter, a digit, a dot or a hyphen ask for localhost, the name the battery's server certificate carries.
func serverNameFor(r request) string {
	if r.serverName != "" {
		return r.serverName
	}
	host := r.host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if host == "" || net.ParseIP(host) != nil || strings.Trim(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-") != "" {
		return "localhost"
	}
	return host
}

// clientTLS is the TLS of the battery's clients: it trusts the server certificate alone, checked against localhost,
// the name it carries, whatever server name the client asks for, and presents certificate, or none when it is nil.
// crypto/tls checks a certificate against the server name it asks for, so the check is the battery's own
// (VerifyConnection) and crypto/tls's is turned off. The certificate is presented by a callback, which crypto/tls never
// second-guesses. With Certificates instead, crypto/tls sends no certificate whose issuer is missing from the CAs the
// server names, so the one another CA signed would not be sent, and its row would repeat the no-certificate row.
func clientTLS(t testing.TB, files tlsFiles, certificate *tls.Certificate) *tls.Config {
	server, err := os.ReadFile(filepath.Join(files.tls, "certificate.pem"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(server) {
		t.Fatalf("%s holds no certificate", filepath.Join(files.tls, "certificate.pem"))
	}
	config := &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return fmt.Errorf("the listener sent no certificate")
		}
		_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, DNSName: "localhost"})
		return err
	}}
	if certificate != nil {
		config.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return certificate, nil }
	}
	return config
}

// send sends r to the proxy's listener and reads the whole answer, trailers included: by hand when r is raw (sendRaw),
// and otherwise through the client for its protocol. A header value that holds withToken carries the run's token there.
func (w *world) send(r request) result {
	r = w.tokened(r)
	if r.raw {
		if r.noCertificate || r.otherCA || r.expired || r.forgedMark || r.proto == "grpc" {
			panic(fmt.Sprintf("the battery sends a raw request with the client certificate and no forged mark over http/1.1 or h2, not %+v", r))
		}
		return w.sendRaw(r)
	}
	if r.plain {
		// net/http's clients speak TLS to a file with tls, so plain HTTP to its port is sent by hand.
		panic(fmt.Sprintf("the battery sends plain HTTP to a listener with tls as a raw request only, not %+v", r))
	}
	return w.sendOn(w.client(r), r)
}

// sendOn sends r, which is no raw request, through client.
func (w *world) sendOn(client *http.Client, r request) result {
	var body io.Reader
	switch {
	case r.proto == "grpc" && r.body != "":
		panic(fmt.Sprintf("the battery sends a gRPC call with the empty message alone, not %+v", r))
	case r.proto == "grpc":
		// The empty message: no compression flag and a length of 0.
		body = bytes.NewReader([]byte{0, 0, 0, 0, 0})
	case r.body != "":
		// net/http frames a body of known length by it, a Content-Length line over HTTP/1.1 and a content-length field
		// with DATA frames over HTTP/2.
		body = strings.NewReader(r.body)
	}
	// The URL names the server name the client asks for, which a TLS client takes from it; every client dials the
	// listener whatever the URL names (toListener).
	url := "https://" + net.JoinHostPort(serverNameFor(r), "443")
	if w.plain {
		url = "http://" + w.listener
	}
	req, err := http.NewRequest(r.method, url, body)
	if err != nil {
		// A method net/http refuses is a mistake in the scenario data, as an unknown protocol is (client).
		panic(fmt.Sprintf("the battery cannot send %q: %v", r.method, err))
	}
	// Opaque sends the path exactly as written, so a scenario can send a path a proxy must normalise.
	req.URL.Opaque = r.path
	req.Host = r.host
	if r.proto == "grpc" {
		req.Header.Set("content-type", "application/grpc")
		req.Header.Set("te", "trailers")
	}
	for name, value := range r.headers {
		req.Header.Set(name, value)
	}
	if r.forgedMark {
		// The world's own mark, so each proxy is sent a copy of the header it writes itself.
		req.Header.Set(w.mark, "true")
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return result{err: err, elapsed: time.Since(start)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	got := result{status: resp.StatusCode, header: resp.Header, trailer: resp.Trailer, elapsed: time.Since(start)}
	if err != nil {
		// An answer cut off before its end is no answer a row can judge.
		got.err = fmt.Errorf("reading the answer: %w", err)
		return got
	}
	got.body = string(data)
	got.echo = readEcho(resp.Header.Get("content-type"), data)
	got.stubError = resp.Header.Get("content-type") == "text/plain; charset=utf-8" &&
		strings.HasPrefix(string(data), fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode)))
	return got
}

// client returns the client for r's protocol. A request the battery has no client for is a mistake in the scenario
// data, and an error would pass a row that wants a refusal, so it panics instead.
func (w *world) client(r request) *http.Client {
	switch {
	case r.offer != nil && (r.noCertificate || r.otherCA || r.expired || r.proto != "http/1.1" || w.plain):
		panic(fmt.Sprintf("the battery sends a TLS offer over http/1.1 to a listener of a file that writes tls, with the client certificate the clients CA signed, not %+v", r))
	case r.offer != nil:
		return w.offering(*r.offer)
	case r.noCertificate && r.otherCA || r.noCertificate && r.expired || r.otherCA && r.expired:
		panic("a request has no client certificate, another CA's or an expired one, not two of them")
	case r.noCertificate && r.proto == "http/1.1":
		return w.http1NoCertificate
	case r.otherCA && r.proto == "http/1.1":
		return w.http1OtherCA
	case r.expired && r.proto == "http/1.1":
		return w.http1Expired
	case r.noCertificate || r.otherCA || r.expired:
		panic(fmt.Sprintf("the battery sends without a client certificate, or with another CA's or an expired one, over http/1.1 only, not %q", r.proto))
	case r.proto == "http/1.1":
		return w.http1
	case r.proto == "h2" || r.proto == "grpc":
		return w.http2
	default:
		panic(fmt.Sprintf("the battery has no client for the protocol %q", r.proto))
	}
}

// offering is an HTTP/1.1 client of its own that offers offer in its TLS handshake, with the TLS of a raw request:
// the client certificate the clients CA signed, and the server certificate alone trusted.
func (w *world) offering(offer tlsOffer) *http.Client {
	config := w.rawTLS.Clone()
	config.NextProtos = nil
	if offer.version != 0 {
		config.MinVersion, config.MaxVersion = offer.version, offer.version
	}
	config.CipherSuites, config.CurvePreferences = offer.ciphers, offer.groups
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	return &http.Client{Transport: &http.Transport{Protocols: &protocols, TLSClientConfig: config, DisableKeepAlives: true,
		DialContext: toListener(w.listener)}, Timeout: 20 * time.Second}
}

// readEcho returns what the stub that wrote the answer received, or nil when no stub wrote it: a stub's echo is a
// JSON object naming its service, sent as field 1 of the message when the answer is gRPC, and so as field 1 of the
// whole body when the answer is a Connect call's in protobuf, which the Connect bridge makes of the stub's gRPC answer
// by taking the message out of its frame.
func readEcho(contentType string, body []byte) *echo {
	switch {
	case strings.HasPrefix(contentType, "application/grpc"):
		body = field1(body)
	case contentType == "application/proto":
		body = messageField1(body)
	}
	var e echo
	if json.Unmarshal(body, &e) != nil || e.Service == "" {
		return nil
	}
	for name, text := range e.HeaderBytes {
		if value, err := hex.DecodeString(text); err == nil {
			e.Headers[name] = string(value)
		}
	}
	return &e
}

// field1 returns the bytes of field 1 of the one message in a gRPC body, or nil. The body is a flag byte, the
// message's length as a big-endian uint32 and the message.
func field1(body []byte) []byte {
	if len(body) < 5 {
		return nil
	}
	length := binary.BigEndian.Uint32(body[1:5])
	message := body[5:]
	if uint64(len(message)) < uint64(length) {
		return nil
	}
	return messageField1(message[:length])
}

// messageField1 returns the bytes of field 1 of message, or nil: the tag 0a, a varint length and the bytes.
func messageField1(message []byte) []byte {
	if len(message) < 2 || message[0] != 0x0a {
		return nil
	}
	size, n := binary.Uvarint(message[1:])
	if n <= 0 || uint64(len(message)-1-n) < size {
		return nil
	}
	return message[1+n : 1+n+int(size)]
}
