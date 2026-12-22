package frankenjhp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FastCGI record types (FastCGI spec, section 3.3).
const (
	fcgiBeginRequest = 1
	fcgiAbortRequest = 2
	fcgiEndRequest   = 3
	fcgiParams       = 4
	fcgiStdin        = 5
	fcgiStdout       = 6
	fcgiStderr       = 7

	fcgiResponder = 1
	fcgiKeepConn  = 1

	fcgiRequestComplete = 0

	fcgiVersion = 1
	// Records carry a uint16 length; anything larger must be split.
	maxRecordPayload = 0xffff
)

// fcgiResponse is what a FastCGI application returned for one request.
type fcgiResponse struct {
	Status  int
	Headers http.Header
	Body    []byte
	Stderr  []byte
}

// ErrFPMUnavailable means the socket accepted a request but nothing answered —
// the runtime is restarting, or it died.
var ErrFPMUnavailable = errors.New("jhp-fpm is not accepting requests")

// fcgiClient talks to one jhp-fpm endpoint. Connections are pooled because a
// FastCGI connection can serve many requests when FCGI_KEEP_CONN is set; reusing
// them is what keeps the per-request cost near zero (FrankenPHP keeps a live
// thread per request, we keep a live socket).
type fcgiClient struct {
	network string // "unix" or "tcp"
	address string
	timeout time.Duration

	mu   sync.Mutex
	idle []net.Conn
	max  int
}

func newFCGIClient(network, address string, max int, timeout time.Duration) *fcgiClient {
	if max <= 0 {
		max = 8
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &fcgiClient{network: network, address: address, max: max, timeout: timeout}
}

// SetEndpoint repoints the client at a new endpoint, dropping pooled
// connections to the old one: a watched restart may pick another port.
func (c *fcgiClient) SetEndpoint(network, address string) {
	if address == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.network == network && c.address == address {
		return
	}
	for _, conn := range c.idle {
		_ = conn.Close()
	}
	c.idle = nil
	c.network, c.address = network, address
}

func (c *fcgiClient) get(ctx context.Context) (conn net.Conn, reused bool, err error) {
	c.mu.Lock()
	if n := len(c.idle); n > 0 {
		conn := c.idle[n-1]
		c.idle = c.idle[:n-1]
		c.mu.Unlock()
		return conn, true, nil
	}
	c.mu.Unlock()

	conn, err = c.dial(ctx)
	return conn, false, err
}

// dial always opens a fresh connection.
func (c *fcgiClient) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, c.network, c.address)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFPMUnavailable, err)
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	return conn, nil
}

func (c *fcgiClient) put(conn net.Conn) {
	c.mu.Lock()
	if len(c.idle) < c.max {
		c.idle = append(c.idle, conn)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	_ = conn.Close()
}

// Close drops every idle connection (used on reload/shutdown).
func (c *fcgiClient) Close() {
	c.mu.Lock()
	idle := c.idle
	c.idle = nil
	c.mu.Unlock()
	for _, conn := range idle {
		_ = conn.Close()
	}
}

// Do sends one request and reads the full response.
func (c *fcgiClient) Do(ctx context.Context, params map[string]string, body []byte) (*fcgiResponse, error) {
	conn, reused, err := c.get(ctx)
	if err != nil {
		return nil, err
	}

	resp, clean, err := c.exchange(ctx, conn, params, body)
	if err == nil && clean {
		c.put(conn)
		return resp, nil
	}
	_ = conn.Close()
	if err == nil {
		// The request succeeded but the connection cannot be reused.
		return resp, nil
	}

	// A pooled connection can be closed by the runtime between requests — idle
	// timeout, restart, crash — and the write then succeeds into a dead socket.
	// One retry on a fresh connection is the difference between a working reload
	// and a 502 for whichever request arrives first. Timeouts are excluded: the
	// request may already have run, and replaying it is worse than failing.
	if !reused || isTimeout(err) {
		return nil, err
	}
	conn, err = c.dial(ctx)
	if err != nil {
		return nil, err
	}
	resp, _, err = c.exchange(ctx, conn, params, body)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	c.put(conn)
	return resp, nil
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// exchange runs one request/response pair. The returned bool reports whether the
// connection is clean enough to keep (no unread bytes past END_REQUEST).
func (c *fcgiClient) exchange(ctx context.Context, conn net.Conn, params map[string]string, body []byte) (*fcgiResponse, bool, error) {
	deadline := time.Now().Add(c.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, false, err
	}
	resp, clean, err := c.roundTrip(conn, params, body)
	if err != nil {
		return nil, false, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, false, err
	}
	return resp, clean, nil
}

func (c *fcgiClient) roundTrip(conn net.Conn, params map[string]string, body []byte) (*fcgiResponse, bool, error) {
	const requestID = 1
	bw := bufio.NewWriter(conn)

	// BEGIN_REQUEST: responder role, keep the connection alive.
	begin := make([]byte, 8)
	binary.BigEndian.PutUint16(begin[0:2], fcgiResponder)
	begin[2] = fcgiKeepConn
	if err := writeRecord(bw, fcgiBeginRequest, requestID, begin); err != nil {
		return nil, false, err
	}

	// PARAMS: encoded name/value pairs, terminated by an empty record.
	pairs := encodePairs(params)
	for len(pairs) > 0 {
		n := len(pairs)
		if n > maxRecordPayload {
			n = maxRecordPayload
		}
		if err := writeRecord(bw, fcgiParams, requestID, pairs[:n]); err != nil {
			return nil, false, err
		}
		pairs = pairs[n:]
	}
	if err := writeRecord(bw, fcgiParams, requestID, nil); err != nil {
		return nil, false, err
	}

	// STDIN: the request body, terminated by an empty record.
	for offset := 0; offset < len(body); {
		n := len(body) - offset
		if n > maxRecordPayload {
			n = maxRecordPayload
		}
		if err := writeRecord(bw, fcgiStdin, requestID, body[offset:offset+n]); err != nil {
			return nil, false, err
		}
		offset += n
	}
	if err := writeRecord(bw, fcgiStdin, requestID, nil); err != nil {
		return nil, false, err
	}
	if err := bw.Flush(); err != nil {
		return nil, false, err
	}

	resp := &fcgiResponse{Status: http.StatusOK, Headers: http.Header{}}
	var stdout bytes.Buffer
	br := bufio.NewReader(conn)

	for {
		typ, id, content, err := readRecord(br)
		if err != nil {
			return nil, false, fmt.Errorf("reading FastCGI record: %w", err)
		}
		if id != requestID {
			continue
		}
		switch typ {
		case fcgiStdout:
			if len(content) == 0 {
				continue
			}
			stdout.Write(content)
		case fcgiStderr:
			resp.Stderr = append(resp.Stderr, content...)
		case fcgiEndRequest:
			appStatus, protocolStatus := uint32(0), byte(0)
			if len(content) >= 5 {
				appStatus = binary.BigEndian.Uint32(content[0:4])
				protocolStatus = content[4]
			}
			if protocolStatus != fcgiRequestComplete {
				return nil, false, fmt.Errorf("jhp-fpm ended the request with protocol status %d", protocolStatus)
			}
			if stdout.Len() > 0 {
				if err := parseCGIResponse(stdout.Bytes(), resp); err != nil {
					return nil, false, err
				}
			} else if appStatus != 0 {
				// The runtime failed before writing any response. Returning a 200
				// with an empty body would hide it, so surface it instead.
				return nil, false, fmt.Errorf("jhp-fpm ended the request with application status %d: %s",
					appStatus, strings.TrimSpace(string(resp.Stderr)))
			}
			// Unread bytes mean the framing is out of step; do not reuse the conn.
			return resp, br.Buffered() == 0, nil
		}
	}
}

func writeRecord(w io.Writer, typ, requestID byte, content []byte) error {
	padding := (8 - len(content)%8) % 8
	header := make([]byte, 8)
	header[0] = fcgiVersion
	header[1] = typ
	binary.BigEndian.PutUint16(header[2:4], uint16(requestID))
	binary.BigEndian.PutUint16(header[4:6], uint16(len(content)))
	header[6] = byte(padding)
	if _, err := w.Write(header); err != nil {
		return err
	}
	if len(content) > 0 {
		if _, err := w.Write(content); err != nil {
			return err
		}
	}
	if padding > 0 {
		if _, err := w.Write(make([]byte, padding)); err != nil {
			return err
		}
	}
	return nil
}

func readRecord(r *bufio.Reader) (typ byte, requestID uint16, content []byte, err error) {
	header := make([]byte, 8)
	if _, err = io.ReadFull(r, header); err != nil {
		return 0, 0, nil, err
	}
	if header[0] != fcgiVersion {
		return 0, 0, nil, fmt.Errorf("unexpected FastCGI version %d", header[0])
	}
	typ = header[1]
	requestID = binary.BigEndian.Uint16(header[2:4])
	length := binary.BigEndian.Uint16(header[4:6])
	padding := int(header[6])
	if length > 0 {
		content = make([]byte, length)
		if _, err = io.ReadFull(r, content); err != nil {
			return 0, 0, nil, err
		}
	}
	if padding > 0 {
		if _, err = io.CopyN(io.Discard, r, int64(padding)); err != nil {
			return 0, 0, nil, err
		}
	}
	return typ, requestID, content, nil
}

// encodePairs writes FastCGI name-value pairs: a length is one byte when below
// 128 and four bytes (high bit set) otherwise.
func encodePairs(params map[string]string) []byte {
	var buf bytes.Buffer
	var length [4]byte
	writeLen := func(n int) {
		if n < 128 {
			buf.WriteByte(byte(n))
			return
		}
		binary.BigEndian.PutUint32(length[:], uint32(n)|0x80000000)
		buf.Write(length[:])
	}
	// Stable order keeps logs/diffs readable; FastCGI itself does not care.
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sortStrings(keys)
	for _, key := range keys {
		value := params[key]
		writeLen(len(key))
		writeLen(len(value))
		buf.WriteString(key)
		buf.WriteString(value)
	}
	return buf.Bytes()
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// parseCGIResponse splits a CGI response into status, headers and body. jhp-fpm
// emits `Status: 200 OK` plus ordinary headers, CRLF separated.
func parseCGIResponse(raw []byte, resp *fcgiResponse) error {
	if resp.Headers == nil {
		resp.Headers = http.Header{}
	}
	sep := []byte("\r\n\r\n")
	idx := bytes.Index(raw, sep)
	if idx == -1 {
		sep = []byte("\n\n")
		idx = bytes.Index(raw, sep)
	}
	if idx == -1 {
		// No header block at all: treat everything as the body.
		resp.Body = raw
		return nil
	}
	head := raw[:idx]
	resp.Body = raw[idx+len(sep):]

	scanner := bufio.NewScanner(bytes.NewReader(head))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if strings.EqualFold(name, "Status") {
			code := value
			if space := strings.IndexByte(code, ' '); space != -1 {
				code = code[:space]
			}
			if n, err := strconv.Atoi(code); err == nil {
				resp.Status = n
			}
			continue
		}
		resp.Headers.Add(name, value)
	}
	return scanner.Err()
}
