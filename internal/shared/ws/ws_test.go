package ws

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAcceptKeyRFCVector(t *testing.T) {
	// RFC 6455 §1.3 worked example.
	got := AcceptKey("dGhlIHNhbXBsZSBub25jZQ==")
	if got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("accept key = %q", got)
	}
}

// writeMaskedTextFrame writes a client->server text frame (must be masked).
func writeMaskedTextFrame(w io.Writer, payload []byte) {
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	n := len(payload)
	hdr := []byte{0x81, 0x80 | byte(n)} // FIN+text, MASK + 7-bit len (n<126 in tests)
	hdr = append(hdr, mask[:]...)
	w.Write(hdr)
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	w.Write(masked)
}

func TestFrameRoundTrip(t *testing.T) {
	clientEnd, serverEnd := net.Pipe()
	defer clientEnd.Close()
	srv := newConn(serverEnd, nil)

	// Client sends a masked text frame; server should read it unmasked.
	go writeMaskedTextFrame(clientEnd, []byte(`{"type":"offer"}`))
	serverEnd.SetReadDeadline(time.Now().Add(time.Second))
	msg, err := srv.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(msg) != `{"type":"offer"}` {
		t.Fatalf("got %q", msg)
	}

	// Server replies; client should receive an UNMASKED text frame.
	done := make(chan string, 1)
	go func() {
		br := bufio.NewReader(clientEnd)
		h0, _ := br.ReadByte()
		h1, _ := br.ReadByte()
		if h0&0x0F != opText {
			done <- "bad-opcode"
			return
		}
		if h1&0x80 != 0 {
			done <- "server-frame-must-not-be-masked"
			return
		}
		n := int(h1 & 0x7F)
		if n == 126 {
			var ext [2]byte
			io.ReadFull(br, ext[:])
			n = int(binary.BigEndian.Uint16(ext[:]))
		}
		buf := make([]byte, n)
		io.ReadFull(br, buf)
		done <- string(buf)
	}()
	if err := srv.WriteText([]byte("pong-reply")); err != nil {
		t.Fatalf("write: %v", err)
	}
	select {
	case got := <-done:
		if got != "pong-reply" {
			t.Fatalf("client got %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for client frame")
	}
}

// Client Dial against a real Upgrade server: masked binary/text frames both
// ways, and the peer's close code surfaces as *CloseError.
func TestDialClientServerRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "no auth", http.StatusUnauthorized)
			return
		}
		conn, err := Upgrade(w, r)
		if err != nil {
			return
		}
		defer conn.Close()
		typ, msg, err := conn.ReadMessageTyped()
		if err != nil || typ != BinaryMessage || string(msg) != "\x01\x02\x03" {
			t.Errorf("server read typ=%v msg=%q err=%v", typ, msg, err)
			return
		}
		_ = conn.WriteBinary([]byte{0x09, 0x08})
		_ = conn.WriteText([]byte(`{"type":"ready"}`))
		_, _, _ = conn.ReadMessageTyped() // wait for client close echo path
		_ = conn.WriteClose(ClosePolicy, "bye")
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hdr := http.Header{"Authorization": {"Bearer test-key"}}
	conn, err := Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/socket?key=secret", hdr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteBinary([]byte{0x01, 0x02, 0x03}); err != nil {
		t.Fatal(err)
	}
	typ, msg, err := conn.ReadMessageTyped()
	if err != nil || typ != BinaryMessage || string(msg) != "\x09\x08" {
		t.Fatalf("client read typ=%v msg=%q err=%v", typ, msg, err)
	}
	typ, msg, err = conn.ReadMessageTyped()
	if err != nil || typ != TextMessage || string(msg) != `{"type":"ready"}` {
		t.Fatalf("client read typ=%v msg=%q err=%v", typ, msg, err)
	}
	// Closing our side makes the server send its close frame; the code must
	// come back typed. (Server reads one more message first.)
	_ = conn.WriteText([]byte("done"))
	_, _, err = conn.ReadMessageTyped()
	var ce *CloseError
	if !errors.As(err, &ce) || ce.Code != ClosePolicy {
		t.Fatalf("want CloseError 1008, got %v", err)
	}
}

func TestDialRefusedUpgradeHidesQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad key", http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/?key=super-secret", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("err = %v, want status without the key", err)
	}
}
