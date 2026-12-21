// Package fakefpm is a deliberately tiny FastCGI responder used by the tests
// and by CI smoke runs. It speaks just enough of the protocol to exercise
// FrankenJHP's client and process supervision without needing Node or JHP:
//
//	BEGIN_REQUEST → PARAMS → STDIN → STDOUT + END_REQUEST
//
// The body echoes the CGI parameters it received (`fake-fpm <SCRIPT_NAME>
// params=<n>`), which is what the smoke tests assert on.
package fakefpm

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
)

// FastCGI record types and protocol bits used here.
const (
	typeBeginRequest = 1
	typeEndRequest   = 3
	typeParams       = 4
	typeStdin        = 5
	typeStdout       = 6

	keepConnFlag = 1
	requestOK    = 0
)

// Server is a running responder.
type Server struct {
	ln     net.Listener
	wg     sync.WaitGroup
	closed chan struct{}
	once   sync.Once
}

// Start listens on network/address ("unix" + path, or "tcp" + host:port) and
// serves requests until Close. Use ":0" to let the OS pick a port.
func Start(network, address string) (*Server, error) {
	if network == "unix" {
		_ = os.Remove(address)
	}
	ln, err := net.Listen(network, address)
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, closed: make(chan struct{})}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Addr returns the address the server is listening on.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Close stops accepting and waits for in-flight connections.
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		close(s.closed)
		err = s.ln.Close()
	})
	s.wg.Wait()
	return err
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.closed:
				return
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(conn)
		}()
	}
}

func (s *Server) serve(conn net.Conn) {
	defer conn.Close()
	for {
		keep, err := s.handle(conn)
		if err != nil || !keep {
			return
		}
	}
}

// handle reads one request and writes its response. It reports whether the
// connection may be reused (the client set FCGI_KEEP_CONN).
func (s *Server) handle(conn net.Conn) (bool, error) {
	keep := false
	params := map[string]string{}
	var stdid uint16
	var stdin []byte

	for {
		var header [8]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			return false, err
		}
		typ := header[1]
		reqID := binary.BigEndian.Uint16(header[2:4])
		length := int(binary.BigEndian.Uint16(header[4:6]))
		padding := int(header[6])
		body := make([]byte, length+padding)
		if _, err := io.ReadFull(conn, body); err != nil {
			return false, err
		}
		body = body[:length]

		switch typ {
		case typeBeginRequest:
			stdid = reqID
			keep = len(body) > 2 && body[2]&keepConnFlag != 0
		case typeParams:
			if len(body) == 0 {
				continue
			}
			decodePairs(body, params)
		case typeStdin:
			if len(body) == 0 {
				if err := writeResponse(conn, stdid, params, stdin, keep); err != nil {
					return false, err
				}
				return keep, nil
			}
			stdin = append(stdin, body...)
		}
	}
}

func writeResponse(conn net.Conn, reqID uint16, params map[string]string, stdin []byte, keep bool) error {
	script := params["SCRIPT_NAME"]
	if script == "" {
		script = "/"
	}
	payload := fmt.Sprintf(
		"Status: 200 OK\r\nContent-Type: text/plain; charset=utf-8\r\nX-Fake-FPM: 1\r\n\r\nfake-fpm %s params=%d stdin=%d proto=%s\n",
		script, len(params), len(stdin), params["SERVER_PROTOCOL"],
	)
	if err := writeRecord(conn, typeStdout, reqID, []byte(payload)); err != nil {
		return err
	}
	if err := writeRecord(conn, typeStdout, reqID, nil); err != nil {
		return err
	}
	end := make([]byte, 8)
	binary.BigEndian.PutUint32(end[0:4], 0) // appStatus
	end[4] = requestOK
	return writeRecord(conn, typeEndRequest, reqID, end)
}

func writeRecord(w io.Writer, typ byte, reqID uint16, content []byte) error {
	header := make([]byte, 8)
	header[0] = 1 // version
	header[1] = typ
	binary.BigEndian.PutUint16(header[2:4], reqID)
	binary.BigEndian.PutUint16(header[4:6], uint16(len(content)))
	if _, err := w.Write(header); err != nil {
		return err
	}
	if len(content) == 0 {
		return nil
	}
	_, err := w.Write(content)
	return err
}

func decodePairs(buf []byte, out map[string]string) {
	readLen := func(b []byte) (int, int) {
		if len(b) == 0 {
			return 0, 0
		}
		if b[0] < 128 {
			return int(b[0]), 1
		}
		if len(b) < 4 {
			return 0, 0
		}
		return int(binary.BigEndian.Uint32(b[:4]) & 0x7fffffff), 4
	}
	offset := 0
	for offset < len(buf) {
		nameLen, n := readLen(buf[offset:])
		offset += n
		valueLen, v := readLen(buf[offset:])
		offset += v
		if offset+nameLen+valueLen > len(buf) {
			return
		}
		name := string(buf[offset : offset+nameLen])
		offset += nameLen
		value := string(buf[offset : offset+valueLen])
		offset += valueLen
		if name != "" {
			out[name] = value
		}
	}
}

// ListenArg normalises "unix:/path" / "host:port" into Start's arguments.
func ListenArg(listen string) (network, address string, err error) {
	if strings.HasPrefix(listen, "unix:") {
		return "unix", strings.TrimPrefix(listen, "unix:"), nil
	}
	if listen == "" {
		return "", "", fmt.Errorf("empty listen address")
	}
	return "tcp", listen, nil
}
