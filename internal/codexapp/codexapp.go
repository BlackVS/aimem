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
	"bytes"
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
	"unicode/utf8"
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
	ua, ok := res.str("userAgent")
	if !ok {
		c.Close()
		return nil, fmt.Errorf("%w: initialize gave no userAgent string", ErrForm)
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
	th, ok := res.obj("thread")
	if !ok {
		return "", fmt.Errorf("%w: thread/read gave no thread object", ErrForm)
	}
	id, okID := th.str("id")
	status, okSt := th.obj("status")
	if !okID || !okSt {
		return "", fmt.Errorf("%w: thread/read gave no thread with an id string and a status object", ErrForm)
	}
	typ, ok := status.str("type")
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
	if _, ok := res.obj("turn"); !ok {
		return fmt.Errorf("%w: turn/start gave no turn object", ErrForm)
	}
	return nil
}

// Every member the client reads is read by one of the helpers below, one
// per kind of JSON value, and each accepts only its own kind: a value of
// another kind, null included, is never read as the known form. Members
// are found by their exact keys (Go's decoder would match a struct field
// without regard to case). The table of every member against every kind
// is in codexapp_test.go.

// object is a JSON object's members by their exact keys.
type object map[string]json.RawMessage

// jsonValue is raw when it is exactly one JSON value in valid UTF-8,
// checked as it stands, without JSON's own whitespace around it. Nothing
// is trimmed before the check: a byte JSON does not count as whitespace
// (a form feed, a vertical tab, a NUL) makes the whole value unknown, and
// so does a byte that is not valid UTF-8, which Go's JSON scanner accepts
// inside a string, also in a member the client does not read.
func jsonValue(raw []byte) ([]byte, bool) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, false
	}
	return bytes.Trim(raw, " \t\r\n"), true
}

// asObject reads a JSON object. An object that names one key twice is not
// read: which of the two counts is a guess.
func asObject(raw []byte) (object, bool) {
	raw, ok := jsonValue(raw)
	if !ok || raw[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	o := object{}
	for dec.More() {
		t, err := dec.Token()
		k, isKey := t.(string)
		if err != nil || !isKey {
			return nil, false
		}
		if _, dup := o[k]; dup {
			return nil, false
		}
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return nil, false
		}
		o[k] = v
	}
	return o, true
}

// asString reads a JSON string.
func asString(raw []byte) (string, bool) {
	raw, ok := jsonValue(raw)
	var s string
	if !ok || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// asInt reads a JSON number that is an integer.
func asInt(raw []byte) (int64, bool) {
	raw, ok := jsonValue(raw)
	if !ok || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var n json.Number
	if dec.Decode(&n) != nil {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

func (o object) obj(key string) (object, bool) {
	v, ok := o[key]
	if !ok {
		return nil, false
	}
	return asObject(v)
}

func (o object) str(key string) (string, bool) {
	v, ok := o[key]
	if !ok {
		return "", false
	}
	return asString(v)
}

func (o object) int(key string) (int64, bool) {
	v, ok := o[key]
	if !ok {
		return 0, false
	}
	return asInt(v)
}

// RPCError is an error answer of the server: an error object with a
// numeric code, which is the only answer read as a refusal.
type RPCError struct {
	Method string
	Code   int64
}

func (e *RPCError) Error() string { return fmt.Sprintf("%s refused (code %d)", e.Method, e.Code) }

// call sends one request and reads until its answer, skipping
// notifications and other messages, and gives the answer's result object.
// A message that carries a method is the server's (a notification or a
// request, whose id is the server's own and may equal ours); one whose id
// is not our id as an integer is not our answer. Our answer is a refusal
// only as an error object with a numeric code; any other form, an error
// and a result together included, is ErrForm.
func (c *Conn) call(method string, params any) (object, error) {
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
		msg, ok := asObject(data)
		if !ok {
			return nil, fmt.Errorf("%w: a message that is not a JSON object", ErrForm)
		}
		if _, isServers := msg["method"]; isServers {
			continue
		}
		if got, ok := msg.int("id"); !ok || got != int64(id) {
			continue
		}
		_, hasErr := msg["error"]
		_, hasRes := msg["result"]
		switch {
		case hasErr && hasRes:
			return nil, fmt.Errorf("%w: %s gave an error and a result", ErrForm, method)
		case hasErr:
			e, ok := msg.obj("error")
			if !ok {
				return nil, fmt.Errorf("%w: %s gave an error that is not an object", ErrForm, method)
			}
			code, ok := e.int("code")
			if !ok {
				return nil, fmt.Errorf("%w: %s gave an error without a numeric code", ErrForm, method)
			}
			return nil, &RPCError{Method: method, Code: code}
		}
		res, ok := msg.obj("result")
		if !ok {
			return nil, fmt.Errorf("%w: %s gave no result object", ErrForm, method)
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
