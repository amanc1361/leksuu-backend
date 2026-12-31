// Package ws is a tiny, dependency-free WebSocket (RFC 6455) implementation
// built on the standard library. Server side: the upgrade handshake via
// http.Hijacker (live-class signaling, live-voice relay). Client side: Dial
// for outbound provider sockets (OpenAI Realtime / Gemini Live), optionally
// over a caller-supplied raw dialer so traffic can go through the admin
// egress proxy (see shared/aiproxy).
//
// It is deliberately self-contained: the platform runs self-hosted in networks
// where Go module proxies and container registries are blocked, so adding an
// external WebSocket library is undesirable. It implements exactly what the
// platform needs: text/binary frames (fragmentation reassembled), masked
// client frames, ping/pong and close frames with codes. No
// permessage-deflate, no extensions.
package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const acceptMagic = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// Opcodes (RFC 6455 §5.2).
const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// Close codes used by the platform (RFC 6455 §7.4).
const (
	CloseNormal        = 1000
	ClosePolicy        = 1008
	CloseTooLarge      = 1009
	CloseInternalError = 1011
)

const maxMessageBytes = 1 << 20 // 1 MiB default cap per reassembled message.

var (
	ErrNotWebSocket = errors.New("ws: not a websocket upgrade request")
	ErrClosed       = errors.New("ws: connection closed")
	ErrTooLarge     = errors.New("ws: message exceeds limit")
)

// CloseError is returned by ReadMessage when the peer sends a close frame.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("ws: peer closed (%d): %s", e.Code, e.Reason)
	}
	return fmt.Sprintf("ws: peer closed (%d)", e.Code)
}

// MessageType distinguishes text from binary data messages.
type MessageType int

const (
	TextMessage MessageType = iota + 1
	BinaryMessage
)

// AcceptKey computes the Sec-WebSocket-Accept value for a client key.
func AcceptKey(key string) string {
	h := sha1.New()
	io.WriteString(h, key+acceptMagic)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

type Conn struct {
	rwc          net.Conn
	br           *bufio.Reader
	wmu          sync.Mutex // serialises writes
	closed       bool
	mask         bool // client side: outgoing frames must be masked
	readTimeout  time.Duration
	writeTimeout time.Duration
	maxMessage   int
}

// Upgrade performs the RFC 6455 opening handshake and hijacks the connection.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return nil, ErrNotWebSocket
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		return nil, ErrNotWebSocket
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("ws: response writer does not support hijacking")
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + AcceptKey(key) + "\r\n\r\n"
	if _, err := brw.WriteString(resp); err != nil {
		conn.Close()
		return nil, err
	}
	if err := brw.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return newConn(conn, brw.Reader), nil
}

// RawDialer opens the underlying TCP connection for Dial (direct, or through
// an egress proxy). addr is host:port.
type RawDialer func(ctx context.Context, network, addr string) (net.Conn, error)

// Dial connects as a WebSocket client to a ws:// or wss:// URL. dial, when
// non-nil, supplies the raw TCP connection (e.g. aiproxy's proxy dialer);
// TLS for wss:// is layered on top here. header carries extra handshake
// headers (e.g. Authorization) — values are never included in errors, and
// neither is the URL query (provider keys may ride there).
func Dial(ctx context.Context, rawURL string, header http.Header, dial RawDialer) (*Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "ws" && u.Scheme != "wss") {
		return nil, errors.New("ws: invalid websocket URL")
	}
	addr := u.Host
	if u.Port() == "" {
		if u.Scheme == "wss" {
			addr = net.JoinHostPort(u.Hostname(), "443")
		} else {
			addr = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	if dial == nil {
		d := &net.Dialer{Timeout: 15 * time.Second}
		dial = d.DialContext
	}
	raw, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("ws: dial %s: %w", u.Host, err)
	}
	conn := raw
	if u.Scheme == "wss" {
		tlsConn := tls.Client(raw, &tls.Config{
			ServerName: u.Hostname(),
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"},
		})
		if deadline, ok := ctx.Deadline(); ok {
			_ = tlsConn.SetDeadline(deadline)
		}
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, fmt.Errorf("ws: tls handshake with %s: %w", u.Host, err)
		}
		_ = tlsConn.SetDeadline(time.Time{})
		conn = tlsConn
	}
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\n", path)
	fmt.Fprintf(&b, "Host: %s\r\n", u.Host)
	b.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
	fmt.Fprintf(&b, "Sec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", key)
	for name, values := range header {
		for _, v := range values {
			if strings.ContainsAny(name+v, "\r\n") {
				conn.Close()
				return nil, errors.New("ws: invalid handshake header")
			}
			fmt.Fprintf(&b, "%s: %s\r\n", name, v)
		}
	}
	b.WriteString("\r\n")
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := io.WriteString(conn, b.String()); err != nil {
		conn.Close()
		return nil, fmt.Errorf("ws: handshake write to %s: %w", u.Host, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("ws: handshake read from %s: %w", u.Host, err)
	}
	_ = conn.SetDeadline(time.Time{})
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		conn.Close()
		snippet := strings.Join(strings.Fields(string(body)), " ")
		if len(snippet) > 200 {
			snippet = snippet[:200] + "…"
		}
		if snippet != "" {
			return nil, fmt.Errorf("ws: %s refused upgrade: status %d: %s", u.Host, resp.StatusCode, snippet)
		}
		return nil, fmt.Errorf("ws: %s refused upgrade: status %d", u.Host, resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != AcceptKey(key) {
		conn.Close()
		return nil, fmt.Errorf("ws: %s sent a bad Sec-WebSocket-Accept", u.Host)
	}
	c := newConn(conn, br)
	c.mask = true
	return c, nil
}

func newConn(c net.Conn, br *bufio.Reader) *Conn {
	if br == nil {
		br = bufio.NewReader(c)
	}
	return &Conn{rwc: c, br: br, readTimeout: 70 * time.Second, maxMessage: maxMessageBytes}
}

// ReadMessage returns the next complete message, transparently handling
// fragmentation and replying to ping/close control frames. A peer close
// frame yields a *CloseError.
func (c *Conn) ReadMessage() ([]byte, error) {
	_, msg, err := c.ReadMessageTyped()
	return msg, err
}

// ReadMessageTyped is ReadMessage plus the message type (text vs binary).
func (c *Conn) ReadMessageTyped() (MessageType, []byte, error) {
	var msg []byte
	var msgType MessageType
	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		switch opcode {
		case opPing:
			_ = c.writeFrame(opPong, payload)
			continue
		case opPong:
			continue
		case opClose:
			code, reason := CloseNormal, ""
			if len(payload) >= 2 {
				code = int(binary.BigEndian.Uint16(payload[:2]))
				reason = string(payload[2:])
			}
			_ = c.writeFrame(opClose, payload)
			c.Close()
			return 0, nil, &CloseError{Code: code, Reason: reason}
		case opText, opBinary, opContinuation:
			if opcode != opContinuation {
				msgType = TextMessage
				if opcode == opBinary {
					msgType = BinaryMessage
				}
			}
			msg = append(msg, payload...)
			if len(msg) > c.maxMessage {
				c.Close()
				return 0, nil, ErrTooLarge
			}
			if fin {
				return msgType, msg, nil
			}
		}
	}
}

func (c *Conn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	if c.readTimeout > 0 {
		_ = c.rwc.SetReadDeadline(time.Now().Add(c.readTimeout))
	}
	var hdr [2]byte
	if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
		return
	}
	fin = hdr[0]&0x80 != 0
	opcode = hdr[0] & 0x0F
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > uint64(c.maxMessage) {
		err = ErrTooLarge
		return
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return
}

// WriteText sends a single text frame.
func (c *Conn) WriteText(b []byte) error { return c.writeFrame(opText, b) }

// WriteBinary sends a single binary frame.
func (c *Conn) WriteBinary(b []byte) error { return c.writeFrame(opBinary, b) }

// WritePing sends a ping control frame (keepalive).
func (c *Conn) WritePing() error { return c.writeFrame(opPing, nil) }

// WriteClose sends a close frame with a status code and short reason. The
// underlying connection stays open until Close (or the peer's echo).
func (c *Conn) WriteClose(code int, reason string) error {
	if len(reason) > 120 {
		reason = reason[:120]
	}
	payload := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(payload[:2], uint16(code))
	copy(payload[2:], reason)
	return c.writeFrame(opClose, payload)
}

// SetReadTimeout bounds how long a single frame read may idle (0 = no bound).
func (c *Conn) SetReadTimeout(d time.Duration) { c.readTimeout = d }

// SetWriteTimeout bounds each frame write (0 = no bound), so a stuck peer
// cannot block the caller forever.
func (c *Conn) SetWriteTimeout(d time.Duration) { c.writeTimeout = d }

// SetMaxMessageBytes caps one reassembled message (default 1 MiB).
func (c *Conn) SetMaxMessageBytes(n int) {
	if n > 0 {
		c.maxMessage = n
	}
}

func (c *Conn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if c.writeTimeout > 0 {
		_ = c.rwc.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	}
	var hdr []byte
	b0 := byte(0x80 | opcode) // FIN set, no RSV
	n := len(payload)
	maskBit := byte(0)
	if c.mask {
		maskBit = 0x80
	}
	switch {
	case n < 126:
		hdr = []byte{b0, maskBit | byte(n)}
	case n < 1<<16:
		hdr = []byte{b0, maskBit | 126, byte(n >> 8), byte(n)}
	default:
		hdr = make([]byte, 10)
		hdr[0], hdr[1] = b0, maskBit|127
		binary.BigEndian.PutUint64(hdr[2:], uint64(n))
	}
	body := payload
	if c.mask {
		var mask [4]byte
		if _, err := rand.Read(mask[:]); err != nil {
			return err
		}
		hdr = append(hdr, mask[:]...)
		body = make([]byte, n)
		for i := range payload {
			body[i] = payload[i] ^ mask[i%4]
		}
	}
	if _, err := c.rwc.Write(hdr); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.rwc.Write(body); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the underlying connection (no close frame; send WriteClose
// first for a graceful shutdown).
func (c *Conn) Close() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.rwc.Close()
}
