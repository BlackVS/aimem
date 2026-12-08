// Package codexapp is aimem's client of Codex's app-server control socket
// (docs/MESSAGES.md, "The waiter in Codex"). It knows three calls and
// nothing else: `initialize` with its `initialized` notification,
// `thread/read` for one thread, and `turn/start` with one text item in
// that thread. It sends no approval, sandbox, permission, model or
// directory field, and it never resumes, subscribes to or changes a
// thread.
//
// The socket is a WebSocket over a Unix socket, as Codex's
// app-server-transport crate serves it (codex-rs, tag rust-v0.172.0).
// The client speaks the smallest part of WebSocket it needs: one
// handshake, masked text frames out, text frames in, pings answered.
package codexapp

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// ErrForm is an answer the client does not know the form of: a Codex
// whose protocol changed, or something else on the socket.
var ErrForm = errors.New("an answer in a form aimem does not know")

// The thread statuses Codex gives (ThreadStatus, tagged by "type").
const (
	Idle        = "idle"
	Active      = "active"
	NotLoaded   = "notLoaded"
	SystemError = "systemError"
)

// knownStatus are the status types of the known form; any other is
// ErrForm, so a status Codex adds later never reads as one aimem knows.
var knownStatus = map[string]bool{Idle: true, Active: true, NotLoaded: true, SystemError: true}

// maxMessage bounds one message read from the socket.
const maxMessage = 8 << 20

// Conn is one connection to the socket.
type Conn struct {
	c      net.Conn
	r      *bufio.Reader
	nextID int
	// Version is the app server's version from initialize's userAgent:
	// the text after the first "/" up to the first space.
	Version string
}

// Dial connects to the socket at path and initializes the connection as
// client name at version clientVersion. The deadline bounds everything
// the connection does.
func Dial(path, clientVersion string, deadline time.Time) (*Conn, error) {
	c, err := net.DialTimeout("unix", path, time.Until(deadline))
	if err != nil {
		return nil, err
	}
	c.SetDeadline(deadline)
	conn := &Conn{c: c, r: bufio.NewReader(c), nextID: 1}
	if err := conn.handshake(); err != nil {
		c.Close()
		return nil, err
	}
	res, err := conn.call("initialize", map[string]any{
		"clientInfo": map[string]any{"name": "aimem", "version": clientVersion},
	})
	if err != nil {
		c.Close()
		return nil, err
	}
	ua, ok := str(res, "userAgent")
	if !ok {
		c.Close()
		return nil, fmt.Errorf("%w: initialize gave no userAgent", ErrForm)
	}
	conn.Version = version(ua)
	if err := conn.send(map[string]any{"method": "initialized"}); err != nil {
		c.Close()
		return nil, err
	}
	return conn, nil
}

// version is the text after the first "/" of a userAgent, up to a space:
// the prefix names the first client of the server, not Codex (the lab,
// app server 0.174.0).
func version(ua string) string {
	_, v, ok := strings.Cut(ua, "/")
	if !ok {
		return ""
	}
	v, _, _ = strings.Cut(v, " ")
	return v
}

// Close ends the connection.
func (c *Conn) Close() error { return c.c.Close() }

// ThreadStatus reads the status of one thread: Idle, Active, NotLoaded or
// SystemError. It reads no turns. An answer whose thread is another one,
// or whose status is missing or of another type, is ErrForm; fields the
// client does not read are ignored.
func (c *Conn) ThreadStatus(thread string) (string, error) {
	res, err := c.call("thread/read", map[string]any{"threadId": thread})
	if err != nil {
		return "", err
	}
	th, ok := member(res, "thread")
	if !ok {
		return "", fmt.Errorf("%w: thread/read gave no thread", ErrForm)
	}
	id, okID := str(th, "id")
	status, okSt := member(th, "status")
	if !okID || !okSt {
		return "", fmt.Errorf("%w: thread/read gave no thread with an id and a status", ErrForm)
	}
	typ, ok := str(status, "type")
	switch {
	case id != thread:
		return "", fmt.Errorf("%w: thread/read answered for another thread", ErrForm)
	case !ok || !knownStatus[typ]:
		return "", fmt.Errorf("%w: thread/read gave a status of another type", ErrForm)
	}
	return typ, nil
}

// StartTurn starts a turn in thread with one text item, and nothing else.
func (c *Conn) StartTurn(thread, text string) error {
	res, err := c.call("turn/start", map[string]any{
		"threadId": thread,
		"input":    []any{map[string]any{"type": "text", "text": text}},
	})
	if err != nil {
		return err
	}
	if _, ok := member(res, "turn"); !ok {
		return fmt.Errorf("%w: turn/start gave no turn object", ErrForm)
	}
	return nil
}

// object reads a JSON object's members by their exact keys. Go's decoder
// matches a struct's field names without regard to case, so a renamed
// "Type" would be read as "type"; the known form is read only here.
func object(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

// member is the object under key in the object raw.
func member(raw json.RawMessage, key string) (json.RawMessage, bool) {
	m, ok := object(raw)
	if !ok {
		return nil, false
	}
	v, ok := m[key]
	if !ok {
		return nil, false
	}
	if _, ok := object(v); !ok {
		return nil, false
	}
	return v, true
}

// str is the string under key in the object raw.
func str(raw json.RawMessage, key string) (string, bool) {
	m, ok := object(raw)
	if !ok {
		return "", false
	}
	var s string
	if v, ok := m[key]; !ok || json.Unmarshal(v, &s) != nil {
		return "", false
	}
	return s, true
}

// RPCError is an error answer of the server.
type RPCError struct {
	Method string
	Code   int
}

func (e *RPCError) Error() string { return fmt.Sprintf("%s refused (code %d)", e.Method, e.Code) }

// call sends one request and reads until its answer, skipping
// notifications and other messages, and gives the answer's result object.
// The message's members are read by their exact keys.
func (c *Conn) call(method string, params any) (json.RawMessage, error) {
	id := c.nextID
	c.nextID++
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		data, err := c.read()
		if err != nil {
			return nil, err
		}
		msg, ok := object(data)
		if !ok {
			return nil, fmt.Errorf("%w: a message that is not a JSON object", ErrForm)
		}
		var got int
		if _, isReq := msg["method"]; isReq || json.Unmarshal(msg["id"], &got) != nil || got != id {
			// A notification, or a request of the server's, whose ids
			// are the server's own and may equal ours.
			continue
		}
		if e, ok := msg["error"]; ok {
			var code struct {
				Code int `json:"code"`
			}
			json.Unmarshal(e, &code)
			return nil, &RPCError{Method: method, Code: code.Code}
		}
		res, ok := msg["result"]
		if !ok {
			return nil, fmt.Errorf("%w: %s gave no result", ErrForm, method)
		}
		if _, ok := object(res); !ok {
			return nil, fmt.Errorf("%w: %s gave a result that is not an object", ErrForm, method)
		}
		return res, nil
	}
}

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func (c *Conn) handshake() error {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	key := base64.StdEncoding.EncodeToString(raw[:])
	req := "GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := io.WriteString(c.c, req); err != nil {
		return err
	}
	resp, err := http.ReadResponse(c.r, nil)
	if err != nil {
		return fmt.Errorf("%w: the handshake: %v", ErrForm, err)
	}
	resp.Body.Close()
	sum := sha1.Sum([]byte(key + wsGUID))
	if resp.StatusCode != http.StatusSwitchingProtocols ||
		resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		return fmt.Errorf("%w: the handshake was answered %d", ErrForm, resp.StatusCode)
	}
	return nil
}

func (c *Conn) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.frame(0x1, data)
}

// frame writes one masked frame, as a client must.
func (c *Conn) frame(op byte, data []byte) error {
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	head := []byte{0x80 | op}
	switch n := len(data); {
	case n < 126:
		head = append(head, 0x80|byte(n))
	case n < 1<<16:
		head = append(head, 0x80|126, byte(n>>8), byte(n))
	default:
		head = append(head, 0x80|127)
		head = binary.BigEndian.AppendUint64(head, uint64(n))
	}
	head = append(head, mask[:]...)
	body := make([]byte, len(data))
	for i, b := range data {
		body[i] = b ^ mask[i%4]
	}
	_, err := c.c.Write(append(head, body...))
	return err
}

// read reads one text message, joining fragments and answering pings.
func (c *Conn) read() ([]byte, error) {
	var msg []byte
	for {
		var h [2]byte
		if _, err := io.ReadFull(c.r, h[:]); err != nil {
			return nil, err
		}
		fin, op, masked := h[0]&0x80 != 0, h[0]&0x0F, h[1]&0x80 != 0
		n := uint64(h[1] & 0x7F)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > maxMessage || uint64(len(msg))+n > maxMessage {
			return nil, fmt.Errorf("%w: a message over %d bytes", ErrForm, maxMessage)
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.r, mask[:]); err != nil {
				return nil, err
			}
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(c.r, payload); err != nil {
			return nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		switch op {
		case 0x8:
			return nil, io.EOF
		case 0x9:
			if err := c.frame(0xA, payload); err != nil {
				return nil, err
			}
			continue
		case 0xA:
			continue
		case 0x0, 0x1, 0x2:
			msg = append(msg, payload...)
			if fin {
				return msg, nil
			}
		default:
			return nil, fmt.Errorf("%w: frame type %d", ErrForm, op)
		}
	}
}
