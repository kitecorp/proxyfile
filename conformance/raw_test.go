package conformance

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// sendRaw sends r by hand, for what net/http will not send: a header name outside RFC 9110's token characters, which
// both its clients refuse, a request line with other than one space between its parts, a header value that holds a
// line break, and a trailer of any name. Over http/1.1 it writes the request line, r.line when set and otherwise the
// method, the path and HTTP/1.1 with one space between them, then Host and each header in the order of their names,
// then, with r.body or r.trailers, Transfer-Encoding: chunked and the body as one chunk ended by the trailers, or with
// r.unframed the body as it is, its second half r.pause later, and r.then after it, and reads the answer with net/http's reader. Over h2 it writes the connection preface, an empty SETTINGS frame and one
// HEADERS frame of the same fields, each a literal HPACK field with no index and no Huffman coding, then the body as a
// DATA frame and the trailers as a second HEADERS frame, and reads frames until the stream ends. A closed or reset connection, or a
// GOAWAY, before the answer is an error, as a client sees a proxy that refused the request so. The connection is the
// clients' own (TLS with the client certificate, or plain), opened for this request alone, and plain with r.plain. With
// r.halfClose it closes its side once the request is written (closeWrite).
func (w *world) sendRaw(r request) result {
	if r.pause != 0 && (r.proto != "http/1.1" || !r.unframed) {
		// A pause inside any other body is a mistake in the scenario data, which panics, as send does.
		panic(fmt.Sprintf("the battery pauses inside an unframed http/1.1 body only, not %+v", r))
	}
	if r.scheme != "" && r.proto != "h2" {
		panic(fmt.Sprintf("the battery sends a :scheme of its own over h2 only, not %+v", r))
	}
	if r.then != "" && (r.proto != "http/1.1" || !r.unframed || r.pause != 0 || r.halfClose) {
		panic(fmt.Sprintf("the battery sends a second request after an unframed http/1.1 body with no pause or half-close only, not %+v", r))
	}
	if r.plain && (r.proto != "http/1.1" || w.plain) {
		panic(fmt.Sprintf("the battery sends plain HTTP over http/1.1 to a listener with tls only, not %+v", r))
	}
	start := time.Now()
	fail := func(err error) result { return result{err: err, elapsed: time.Since(start)} }
	var conn net.Conn
	var err error
	if r.plain {
		conn, err = (&net.Dialer{Timeout: 20 * time.Second}).Dial("tcp", w.listener)
	} else {
		conn, err = w.dialRaw(r.proto, serverNameFor(r))
	}
	if err != nil {
		return fail(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return fail(err)
	}
	names := slices.Sorted(maps.Keys(r.headers))
	if r.proto == "h2" {
		if r.halfClose {
			// HTTP/2 ends a request with its stream, not with the connection, so this is a mistake in the scenario data.
			panic("the battery half-closes a raw request over http/1.1 only")
		}
		got := w.sendFrames(conn, r, names)
		got.elapsed = time.Since(start)
		return got
	}
	var text strings.Builder
	text.WriteString(rawHead(r))
	switch {
	case r.body == "" && r.trailers == nil:
		text.WriteString("\r\n")
	case r.unframed:
		text.WriteString("\r\n" + r.body + r.then)
	default:
		text.WriteString("Transfer-Encoding: chunked\r\n\r\n")
		if r.body != "" {
			fmt.Fprintf(&text, "%x\r\n%s\r\n", len(r.body), r.body)
		}
		text.WriteString("0\r\n")
		for _, name := range slices.Sorted(maps.Keys(r.trailers)) {
			text.WriteString(name + ": " + r.trailers[name] + "\r\n")
		}
		text.WriteString("\r\n")
	}
	all := text.String()
	rest := all[len(all)-len(r.body)/2:]
	if r.pause == 0 {
		rest = ""
	}
	if _, err := io.WriteString(conn, all[:len(all)-len(rest)]); err != nil {
		return fail(err)
	}
	// The answer is read while the rest waits, so one that comes before it is taken then, and a write of the rest that
	// fails on a connection the proxy closed hides nothing.
	answered := make(chan result, 1)
	// One reader for the connection, so the bytes of a second answer it took with the first are read with the second.
	reader := bufio.NewReader(conn)
	go func() { answered <- readAnswer(reader, start) }()
	if rest != "" {
		select {
		case got := <-answered:
			return got
		case <-time.After(r.pause):
		}
		io.WriteString(conn, rest)
	}
	if r.halfClose {
		if err := closeWrite(conn); err != nil {
			return fail(err)
		}
	}
	got := <-answered
	if r.then == "" || got.err != nil {
		return got
	}
	second := readAnswer(reader, start)
	second.first = got.status
	return second
}

// rawHead is the request line of a raw HTTP/1.1 request and its headers in the order of their names, with no empty line
// after them.
func rawHead(r request) string {
	line := r.line
	if line == "" {
		line = r.method + " " + r.path + " HTTP/1.1"
	}
	var text strings.Builder
	text.WriteString(line + "\r\nHost: " + r.host + "\r\n")
	for _, name := range slices.Sorted(maps.Keys(r.headers)) {
		text.WriteString(name + ": " + r.headers[name] + "\r\n")
	}
	return text.String()
}

// openRequest is a raw HTTP/1.1 request left one byte short of its body on a connection of its own (openUnfinished).
type openRequest struct {
	conn   net.Conn
	reader *bufio.Reader
	last   string // the byte not sent
}

// openUnfinished sends r, a raw unframed http/1.1 request, but for the last byte of its body. It returns once the proxy
// has taken the request: r asks for 100 Continue, which Envoy writes in the turn of its loop that runs the filters on the
// headers, so once it is read the filters have seen the request, and a refusal by one of them is right behind it.
func (w *world) openUnfinished(r request) (*openRequest, error) {
	if r.proto != "http/1.1" || !r.raw || !r.unframed || r.body == "" || r.pause != 0 || r.halfClose || r.then != "" {
		panic(fmt.Sprintf("the battery leaves a raw unframed http/1.1 request with a body unfinished, not %+v", r))
	}
	conn, err := w.dialRaw(r.proto, serverNameFor(r))
	if err != nil {
		return nil, err
	}
	open := &openRequest{conn: conn, reader: bufio.NewReader(conn), last: r.body[len(r.body)-1:]}
	err = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if err == nil {
		_, err = io.WriteString(conn, rawHead(r)+"Expect: 100-continue\r\n\r\n")
	}
	if err == nil {
		var resp *http.Response
		if resp, err = http.ReadResponse(open.reader, nil); err == nil && resp.StatusCode != http.StatusContinue {
			err = fmt.Errorf("answered %d, want 100 Continue", resp.StatusCode)
		}
	}
	if err == nil {
		_, err = io.WriteString(conn, r.body[:len(r.body)-1])
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return open, nil
}

// unanswered reports whether nothing more has come on the connection, neither an answer nor its end.
func (o *openRequest) unanswered() bool {
	o.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, err := o.reader.Peek(1)
	return errors.Is(err, os.ErrDeadlineExceeded)
}

// finish sends the byte left out and reads the answer.
func (o *openRequest) finish() result {
	o.conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(o.conn, o.last); err != nil {
		return result{err: err}
	}
	return readAnswer(o.reader, time.Now())
}

// readAnswer reads an HTTP/1.1 answer from reader with net/http's reader, timed from start.
func readAnswer(reader *bufio.Reader, start time.Time) result {
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		return result{err: err, elapsed: time.Since(start)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	got := result{status: resp.StatusCode, header: resp.Header, trailer: resp.Trailer, elapsed: time.Since(start)}
	if err != nil {
		got.err = fmt.Errorf("reading the answer: %w", err)
		return got
	}
	got.body = string(data)
	got.echo = readEcho(resp.Header.Get("content-type"), data)
	got.stubError = resp.Header.Get("content-type") == "text/plain; charset=utf-8" &&
		strings.HasPrefix(string(data), fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode)))
	return got
}

// dialRaw opens a connection to the proxy's listener as the clients do: plain, or TLS asking for serverName with the
// client certificate the clients CA signed and ALPN asking for h2 or http/1.1, as proto says. A raw request is a
// mistake in the scenario data over any other protocol, as a request the clients cannot send is (client), so it panics.
func (w *world) dialRaw(proto, serverName string) (net.Conn, error) {
	if proto != "http/1.1" && proto != "h2" {
		panic(fmt.Sprintf("the battery sends a raw request over http/1.1 or h2, not %q", proto))
	}
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	if w.plain {
		return dialer.Dial("tcp", w.listener)
	}
	config := w.rawTLS.Clone()
	// The protocol names the battery uses are their ALPN names.
	config.NextProtos = []string{proto}
	config.ServerName = serverName
	conn, err := tls.DialWithDialer(dialer, "tcp", w.listener, config)
	if err != nil {
		return nil, err
	}
	if got := conn.ConnectionState().NegotiatedProtocol; got != config.NextProtos[0] {
		conn.Close()
		return nil, fmt.Errorf("the listener chose ALPN %q, not %q", got, config.NextProtos[0])
	}
	return conn, nil
}

// closeWrite closes the sending side of conn and leaves its reading side open. Over TLS it sends close_notify first,
// which crypto/tls's CloseWrite sends without closing the TCP connection's side (its doc comment), and then the FIN.
func closeWrite(conn net.Conn) error {
	if secure, ok := conn.(*tls.Conn); ok {
		if err := secure.CloseWrite(); err != nil {
			return err
		}
		conn = secure.NetConn()
	}
	plain, ok := conn.(*net.TCPConn)
	if !ok {
		return fmt.Errorf("the battery half-closes a TCP connection, not a %T", conn)
	}
	return plain.CloseWrite()
}

// HTTP/2's frame types and flags this sender reads or writes (RFC 9113, section 6).
const (
	frameData, frameHeaders, frameRSTStream, frameSettings, frameGoAway, frameContinuation = 0x0, 0x1, 0x3, 0x4, 0x7, 0x9
	flagEndStream, flagAck, flagEndHeaders, flagPadded, flagPriority                       = 0x1, 0x1, 0x4, 0x8, 0x20
)

// sendFrames sends r over h2 on conn, its headers in the order of names, and reads the answer of stream 1.
func (w *world) sendFrames(conn net.Conn, r request, names []string) result {
	scheme := "https"
	switch {
	case r.scheme != "":
		scheme = r.scheme
	case w.plain:
		scheme = "http"
	}
	var block []byte
	// field appends a literal field with no index and a new name (RFC 7541, section 6.2.2) to block.
	field := func(name, value string) {
		// 0x00, then each string with its length in a 7-bit prefix and no Huffman coding.
		block = append(block, 0)
		for _, s := range []string{name, value} {
			block = appendHPACKInt(block, 7, 0, len(s))
			block = append(block, s...)
		}
	}
	field(":method", r.method)
	field(":scheme", scheme)
	field(":authority", r.host)
	field(":path", r.path)
	// A value that holds a line break and its name again is two lines over HTTP/1.1, and two fields here.
	for _, name := range names {
		for _, value := range strings.Split(r.headers[name], "\r\n"+name+": ") {
			field(name, value)
		}
	}
	write := func(kind, flags byte, stream uint32, payload []byte) error {
		head := make([]byte, 9, 9+len(payload))
		head[0], head[1], head[2] = byte(len(payload)>>16), byte(len(payload)>>8), byte(len(payload))
		head[3], head[4] = kind, flags
		binary.BigEndian.PutUint32(head[5:], stream)
		_, err := conn.Write(append(head, payload...))
		return err
	}
	if _, err := io.WriteString(conn, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"); err != nil {
		return result{err: err}
	}
	if err := write(frameSettings, 0, 0, nil); err != nil {
		return result{err: err}
	}
	// The stream ends on the last frame the request has: its HEADERS, its body's DATA, or its trailers' HEADERS.
	endHeaders, endData := byte(flagEndStream), byte(flagEndStream)
	if r.body != "" || r.trailers != nil {
		endHeaders = 0
	}
	if r.trailers != nil {
		endData = 0
	}
	if err := write(frameHeaders, endHeaders|flagEndHeaders, 1, block); err != nil {
		return result{err: err}
	}
	if r.body != "" {
		if err := write(frameData, endData, 1, []byte(r.body)); err != nil {
			return result{err: err}
		}
	}
	if r.trailers != nil {
		block = nil
		for _, name := range slices.Sorted(maps.Keys(r.trailers)) {
			field(name, r.trailers[name])
		}
		if err := write(frameHeaders, flagEndStream|flagEndHeaders, 1, block); err != nil {
			return result{err: err}
		}
	}
	var got result
	var headers, body []byte
	reader := bufio.NewReader(conn)
	for {
		head := make([]byte, 9)
		if _, err := io.ReadFull(reader, head); err != nil {
			return result{err: fmt.Errorf("the connection ended before the answer did: %w", err)}
		}
		payload := make([]byte, int(head[0])<<16|int(head[1])<<8|int(head[2]))
		if _, err := io.ReadFull(reader, payload); err != nil {
			return result{err: fmt.Errorf("the connection ended inside a frame: %w", err)}
		}
		kind, flags, stream := head[3], head[4], binary.BigEndian.Uint32(head[5:])&0x7fffffff
		switch {
		case kind == frameSettings && flags&flagAck == 0:
			if err := write(frameSettings, flagAck, 0, nil); err != nil {
				return result{err: err}
			}
		case kind == frameGoAway:
			return result{err: errors.New("the proxy sent GOAWAY")}
		case kind == frameRSTStream && stream == 1:
			return result{err: errors.New("the proxy reset the stream")}
		case (kind == frameHeaders || kind == frameContinuation || kind == frameData) && stream == 1:
			content := payload
			if kind != frameContinuation && flags&flagPadded != 0 && len(content) > 0 {
				pad := int(content[0])
				content = content[1:max(1, len(content)-pad)]
			}
			if kind == frameHeaders && flags&flagPriority != 0 && len(content) >= 5 {
				content = content[5:]
			}
			if kind == frameData {
				body = append(body, content...)
			} else {
				headers = append(headers, content...)
				if flags&flagEndHeaders != 0 && got.status == 0 && got.unread == "" {
					got.status, got.unread = statusOf(headers)
				}
			}
			if kind != frameContinuation && flags&flagEndStream != 0 {
				got.echo = readEcho(r.headers["content-type"], body)
				// The stub's own answer to a request its server could not read (result.stubError) is told by its body
				// alone: this reader reads no content-type, which a proxy codes with Huffman, and neither proxy's own
				// answer starts with the status code and its text.
				got.stubError = got.status != 0 &&
					strings.HasPrefix(string(body), fmt.Sprintf("%d %s", got.status, http.StatusText(got.status)))
				return got
			}
		}
	}
}

// appendHPACKInt appends n as an HPACK integer with a prefix of bits bits, after the high bits first (RFC 7541,
// section 5.1).
func appendHPACKInt(b []byte, bits uint, first byte, n int) []byte {
	limit := 1<<bits - 1
	if n < limit {
		return append(b, first|byte(n))
	}
	b = append(b, first|byte(limit))
	for n -= limit; n >= 128; n >>= 7 {
		b = append(b, byte(n%128)|0x80)
	}
	return append(b, byte(n))
}

// readHPACKInt reads an HPACK integer with a prefix of bits bits from the start of b, and returns it and the bytes it
// took, or 0 bytes when b ends inside it.
func readHPACKInt(b []byte, bits uint) (int, int) {
	if len(b) == 0 {
		return 0, 0
	}
	limit := 1<<bits - 1
	n := int(b[0]) & limit
	if n < limit {
		return n, 1
	}
	for i, shift := 1, 0; i < len(b) && shift < 28; i, shift = i+1, shift+7 {
		n += int(b[i]&0x7f) << shift
		if b[i]&0x80 == 0 {
			return n, i + 1
		}
	}
	return 0, 0
}

// staticStatus is each :status HPACK's static table holds, by its index (RFC 7541, appendix A).
var staticStatus = map[int]int{8: 200, 9: 204, 10: 206, 11: 304, 12: 400, 13: 404, 14: 500}

// statusOf returns the :status a response's header block names, or 0 when it names none this reader can read: an entry
// of the static table, or a literal whose value has no Huffman coding. A status coded with Huffman, as Envoy codes one
// the static table does not hold, such as 502, gives 0 and the reason (result.unread), so the row fails saying that
// it is to be sent through the net/http client, rather than reading 0 as a status.
func statusOf(block []byte) (int, string) {
	for len(block) > 0 {
		b := block[0]
		switch {
		case b&0x80 != 0: // an indexed field
			index, n := readHPACKInt(block, 7)
			if n == 0 {
				return 0, ""
			}
			if status, ok := staticStatus[index]; ok {
				return status, ""
			}
			block = block[n:]
		case b&0xe0 == 0x20: // a change of the dynamic table's size
			_, n := readHPACKInt(block, 5)
			if n == 0 {
				return 0, ""
			}
			block = block[n:]
		default: // a literal field, indexed (01), not indexed (0000) or never indexed (0001)
			bits := uint(4)
			if b&0xc0 == 0x40 {
				bits = 6
			}
			index, n := readHPACKInt(block, bits)
			if n == 0 {
				return 0, ""
			}
			block = block[n:]
			// A name coded with Huffman is never the text :status, so it is skipped as any other field.
			name := ""
			if index == 0 {
				var ok bool
				if name, _, block, ok = readHPACKString(block); !ok {
					return 0, ""
				}
			} else if _, ok := staticStatus[index]; ok {
				name = ":status"
			}
			value, valuePlain, rest, ok := readHPACKString(block)
			if !ok {
				return 0, ""
			}
			block = rest
			if name == ":status" && !valuePlain {
				return 0, "the answer's :status is coded with Huffman, which the raw HTTP/2 reader does not decode: send the row through the net/http client"
			}
			if name == ":status" {
				status, err := strconv.Atoi(value)
				if err != nil {
					return 0, ""
				}
				return status, ""
			}
		}
	}
	return 0, ""
}

// readHPACKString reads an HPACK string from the start of b: its text, whether it has no Huffman coding (the text is
// the coded bytes otherwise), the rest of b, and false when b ends inside it.
func readHPACKString(b []byte) (string, bool, []byte, bool) {
	if len(b) == 0 {
		return "", false, nil, false
	}
	plain := b[0]&0x80 == 0
	length, n := readHPACKInt(b, 7)
	if n == 0 || n+length > len(b) {
		return "", false, nil, false
	}
	return string(b[n : n+length]), plain, b[n+length:], true
}
