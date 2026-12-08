// Package codexapptest is a fake of Codex's app-server control socket for
// tests: a Unix socket that speaks WebSocket and answers initialize,
// thread/read and turn/start as configured, recording every request.
package codexapptest

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Request is one message the fake received.
type Request struct {
	Method string
	Params map[string]any
}

// Server is the fake. Set its fields before a client connects; Requests
// and Turns may be read at any time.
type Server struct {
	Path string // the socket's path

	mu        sync.Mutex
	userAgent string
	status    string            // thread/read's status type; "" answers an error
	raw       map[string]string // a method answered with this raw result instead
	refuse    map[string]bool   // a method answered with an error
	msgs      map[string]string // a method answered with this whole message ("" sends none)
	asks      bool              // send a request of the server's with the client's id before each answer
	reqs      []Request
	ln        net.Listener
}

// New starts a fake at a short path in a temporary directory (Unix socket
// paths are short) and stops it when the test ends.
func New(t *testing.T) *Server {
	t.Helper()
	dir, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return NewAt(t, filepath.Join(dir, "s.sock"))
}

// NewAt starts a fake at path, whose directory exists; the caller removes
// it.
func NewAt(t *testing.T, path string) *Server {
	t.Helper()
	s := &Server{Path: path, userAgent: "someclient/0.174.0 (Linux; x86_64)", status: "idle", raw: map[string]string{}, refuse: map[string]bool{}, msgs: map[string]string{}}
	ln, err := net.Listen("unix", s.Path)
	if err != nil {
		t.Skip("no Unix sockets here: ", err)
	}
	s.ln = ln
	t.Cleanup(func() { ln.Close() })
	go s.serve()
	return s
}

// SetStatus sets thread/read's status type; "" makes it answer an error.
func (s *Server) SetStatus(st string) { s.mu.Lock(); s.status = st; s.mu.Unlock() }

// SetUserAgent sets initialize's userAgent.
func (s *Server) SetUserAgent(ua string) { s.mu.Lock(); s.userAgent = ua; s.mu.Unlock() }

// SetRaw answers method with a raw result.
func (s *Server) SetRaw(method, result string) { s.mu.Lock(); s.raw[method] = result; s.mu.Unlock() }

// AskFirst makes the fake send, before each answer, a request of its own
// that carries the same id as the client's request.
func (s *Server) AskFirst() { s.mu.Lock(); s.asks = true; s.mu.Unlock() }

// SetMessage answers method with msg, a whole message in which "{{id}}"
// stands for the request's id and "{{thread}}" for its threadId; an empty
// msg sends no answer.
func (s *Server) SetMessage(method, msg string) { s.mu.Lock(); s.msgs[method] = msg; s.mu.Unlock() }

// ClearMessage answers method as the fake does by default again.
func (s *Server) ClearMessage(method string) { s.mu.Lock(); delete(s.msgs, method); s.mu.Unlock() }

// Refuse answers method with an error.
func (s *Server) Refuse(method string) { s.mu.Lock(); s.refuse[method] = true; s.mu.Unlock() }

// Requests is every message received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// Methods is the method of every message received so far.
func (s *Server) Methods() []string {
	var out []string
	for _, r := range s.Requests() {
		out = append(out, r.Method)
	}
	return out
}

func (s *Server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.conn(c)
	}
}

func (s *Server) conn(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	req, err := http.ReadRequest(r)
	if err != nil {
		return
	}
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+
		base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")
	for {
		data, err := readFrame(r)
		if err != nil {
			return
		}
		var m struct {
			ID     *int           `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(data, &m) != nil {
			return
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, Request{Method: m.Method, Params: m.Params})
		ua, st, raw, refuse, asks := s.userAgent, s.status, s.raw[m.Method], s.refuse[m.Method], s.asks
		msg, whole := s.msgs[m.Method]
		s.mu.Unlock()
		if m.ID == nil {
			continue
		}
		// A notification first, as Codex sends them unasked.
		writeFrame(c, []byte(`{"method":"thread/status/changed","params":{"threadId":"other","status":{"type":"idle"}}}`))
		if asks {
			writeFrame(c, []byte(`{"id":`+itoa(*m.ID)+`,"method":"item/tool/requestUserInput","params":{}}`))
		}
		if whole {
			if msg != "" {
				thread, _ := m.Params["threadId"].(string)
				msg = strings.ReplaceAll(msg, "{{thread}}", thread)
				writeFrame(c, []byte(strings.ReplaceAll(msg, "{{id}}", itoa(*m.ID))))
			}
			continue
		}
		var result string
		switch {
		case refuse:
			writeFrame(c, []byte(`{"id":`+itoa(*m.ID)+`,"error":{"code":-32603,"message":"refused"}}`))
			continue
		case raw != "":
			result = raw
		case m.Method == "initialize":
			b, _ := json.Marshal(map[string]any{"userAgent": ua, "codexHome": "/x", "platformFamily": "unix", "platformOs": "linux"})
			result = string(b)
		case m.Method == "thread/read" && st == "":
			writeFrame(c, []byte(`{"id":`+itoa(*m.ID)+`,"error":{"code":-32600,"message":"no such thread"}}`))
			continue
		case m.Method == "thread/read":
			id, _ := json.Marshal(m.Params["threadId"])
			result = `{"thread":{"id":` + string(id) + `,"preview":"","status":{"type":"` + st + `"}},"readState":{}}`
		case m.Method == "turn/start":
			result = `{"turn":{"id":"u1","status":"inProgress"}}`
		default:
			writeFrame(c, []byte(`{"id":`+itoa(*m.ID)+`,"error":{"code":-32601,"message":"unknown method"}}`))
			continue
		}
		writeFrame(c, []byte(`{"id":`+itoa(*m.ID)+`,"result":`+result+`}`))
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func writeFrame(w io.Writer, data []byte) {
	head := []byte{0x81}
	switch n := len(data); {
	case n < 126:
		head = append(head, byte(n))
	case n < 1<<16:
		head = append(head, 126, byte(n>>8), byte(n))
	default:
		head = append(head, 127)
		head = binary.BigEndian.AppendUint64(head, uint64(n))
	}
	w.Write(append(head, data...))
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := uint64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	var mask [4]byte
	if h[1]&0x80 != 0 {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return nil, err
		}
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, err
	}
	for i := range p {
		p[i] ^= mask[i%4]
	}
	return p, nil
}
