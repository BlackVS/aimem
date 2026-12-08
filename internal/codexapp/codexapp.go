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
	var init struct {
		UserAgent *string `json:"userAgent"`
	}
	if err := conn.call("initialize", map[string]any{
		"clientInfo": map[string]any{"name": "aimem", "version": clientVersion},
	}, &init); err != nil {
		c.Close()
		return nil, err
	}
	if init.UserAgent == nil {
		c.Close()
		return nil, fmt.Errorf("%w: initialize gave no userAgent", ErrForm)
	}
	conn.Version = version(*init.UserAgent)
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
	var res struct {
		Thread *struct {
			ID     *string `json:"id"`
			Status *struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err := c.call("thread/read", map[string]any{"threadId": thread}, &res); err != nil {
		return "", err
	}
	switch {
	case res.Thread == nil || res.Thread.ID == nil || res.Thread.Status == nil:
		return "", fmt.Errorf("%w: thread/read gave no thread with an id and a status", ErrForm)
	case *res.Thread.ID != thread:
		return "", fmt.Errorf("%w: thread/read answered for another thread", ErrForm)
	case !knownStatus[res.Thread.Status.Type]:
		return "", fmt.Errorf("%w: thread/read gave a status of another type", ErrForm)
	}
	return res.Thread.Status.Type, nil
}

// StartTurn starts a turn in thread with one text item, and nothing else.
func (c *Conn) StartTurn(thread, text string) error {
	var res struct {
		Turn *json.RawMessage `json:"turn"`
	}
	if err := c.call("turn/start", map[string]any{
		"threadId": thread,
		"input":    []any{map[string]any{"type": "text", "text": text}},
	}, &res); err != nil {
		return err
	}
	if res.Turn == nil {
		return fmt.Errorf("%w: turn/start gave no turn", ErrForm)
	}
	return nil
}

// RPCError is an error answer of the server.
type RPCError struct {
	Method string
	Code   int
}

func (e *RPCError) Error() string { return fmt.Sprintf("%s refused (code %d)", e.Method, e.Code) }

// call sends one request and reads until its answer, skipping
// notifications and other messages.
func (c *Conn) call(method string, params any, out any) error {
	id := c.nextID
	c.nextID++
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		data, err := c.read()
		if err != nil {
			return err
		}
		var msg struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &msg) != nil {
			return fmt.Errorf("%w: a message that is not JSON", ErrForm)
		}
		if msg.ID == nil || *msg.ID != id || msg.Method != "" {
			// A notification, or a request of the server's, whose ids
			// are the server's own and may equal ours.
			continue
		}
		if msg.Error != nil {
			return &RPCError{Method: method, Code: msg.Error.Code}
		}
		if len(msg.Result) == 0 || json.Unmarshal(msg.Result, out) != nil {
			return fmt.Errorf("%w: %s gave no result", ErrForm, method)
		}
		return nil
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
