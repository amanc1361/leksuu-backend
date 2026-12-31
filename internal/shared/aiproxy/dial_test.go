package aiproxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The voice relay dials provider WebSockets through the same egress proxy:
// socks5 path (with credentials) must tunnel a raw TCP connection.
func TestDialerSocks5(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "via-socks-dial")
	}))
	defer target.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveSocks5(t, ln)

	dial, err := Dialer("socks5://bob:hunter2@" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	addr := strings.TrimPrefix(target.URL, "http://")
	conn, err := dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET / HTTP/1.0\r\nHost: %s\r\n\r\n", addr)
	body, _ := io.ReadAll(conn)
	if !strings.Contains(string(body), "via-socks-dial") {
		t.Fatalf("body = %s", body)
	}
}

// http proxy path: CONNECT with Proxy-Authorization, then raw bytes flow.
func TestDialerHTTPConnect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "via-connect")
	}))
	defer target.Close()
	targetAddr := strings.TrimPrefix(target.URL, "http://")

	var gotMethod, gotHost, gotAuth string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotHost, gotAuth = r.Method, r.Host, r.Header.Get("Proxy-Authorization")
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		client, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		upstream, err := net.Dial("tcp", r.Host)
		if err != nil {
			return
		}
		defer upstream.Close()
		fmt.Fprint(brw, "HTTP/1.1 200 Connection Established\r\n\r\n")
		brw.Flush()
		go io.Copy(upstream, brw)
		io.Copy(client, upstream)
	}))
	defer proxySrv.Close()

	proxyURL := strings.Replace(proxySrv.URL, "http://", "http://alice:s3cret@", 1)
	dial, err := Dialer(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", targetAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET / HTTP/1.0\r\nHost: %s\r\n\r\n", targetAddr)
	br := bufio.NewReader(conn)
	body, _ := io.ReadAll(br)
	if !strings.Contains(string(body), "via-connect") {
		t.Fatalf("body = %s", body)
	}
	if gotMethod != http.MethodConnect || gotHost != targetAddr || gotAuth == "" {
		t.Fatalf("proxy saw %s %s auth=%q", gotMethod, gotHost, gotAuth)
	}
}

func TestDialerInvalidProxy(t *testing.T) {
	if _, err := Dialer("ftp://alice:s3cret@proxy.example.com:21"); err == nil ||
		strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v, want clear error without credentials", err)
	}
	dial, err := Dialer("")
	if err != nil || dial == nil {
		t.Fatalf("direct dialer: %v", err)
	}
}
