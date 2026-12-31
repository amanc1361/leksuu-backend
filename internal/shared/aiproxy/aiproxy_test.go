package aiproxy

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	valid := []string{
		"",
		"http://proxy.example.com:8080",
		"https://user:pass@proxy.example.com:8443",
		"socks5://user:pass@proxy.example.com:1080",
		"socks5://127.0.0.1:1080/",
	}
	for _, v := range valid {
		if err := Validate(v); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", v, err)
		}
	}
	invalid := []string{
		"ftp://proxy.example.com:21",
		"proxy.example.com:8080",
		"http://",
		"http://proxy.example.com:8080/path",
		"http://proxy.example.com:8080/?x=1",
		"socks5://proxy.example.com:1080#frag",
	}
	for _, v := range invalid {
		if err := Validate(v); err == nil {
			t.Errorf("Validate(%q) = nil, want error", v)
		}
	}
}

// The request must reach the HTTP proxy (absolute URI + Proxy-Authorization),
// not the origin directly.
func TestClientUsesHTTPProxy(t *testing.T) {
	var gotURI, gotAuth string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.RequestURI
		gotAuth = r.Header.Get("Proxy-Authorization")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer proxySrv.Close()

	proxyURL := strings.Replace(proxySrv.URL, "http://", "http://alice:s3cret@", 1)
	client := Client(5*time.Second, proxyURL)
	// http (not https) target so the proxy receives the absolute-URI form;
	// https targets tunnel via CONNECT to the same proxy.
	resp, err := client.Post("http://api.openai.com/v1/chat/completions", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != `{"ok":true}` {
		t.Fatalf("body = %s", body)
	}
	if gotURI != "http://api.openai.com/v1/chat/completions" {
		t.Fatalf("proxy saw URI %q, want absolute provider URL", gotURI)
	}
	if gotAuth == "" {
		t.Fatal("proxy credentials not sent")
	}
}

// Minimal SOCKS5 server with username/password auth that dials the real
// target, proving the socks5 path (incl. credentials) end to end.
func TestClientUsesSocks5Proxy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "via-socks")
	}))
	defer target.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveSocks5(t, ln)

	client := Client(5*time.Second, "socks5://bob:hunter2@"+ln.Addr().String())
	resp, err := client.Get(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "via-socks" {
		t.Fatalf("body = %s", body)
	}
}

func serveSocks5(t *testing.T, ln net.Listener) {
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	buf := make([]byte, 512)
	// Greeting: VER, NMETHODS, METHODS...
	if _, err := io.ReadFull(conn, buf[:2]); err != nil {
		t.Error(err)
		return
	}
	if _, err := io.ReadFull(conn, buf[:int(buf[1])]); err != nil {
		t.Error(err)
		return
	}
	conn.Write([]byte{0x05, 0x02}) // choose username/password
	// Auth: VER, ULEN, USER, PLEN, PASS
	if _, err := io.ReadFull(conn, buf[:2]); err != nil {
		t.Error(err)
		return
	}
	ulen := int(buf[1])
	if _, err := io.ReadFull(conn, buf[:ulen+1]); err != nil {
		t.Error(err)
		return
	}
	user := string(buf[:ulen])
	plen := int(buf[ulen])
	if _, err := io.ReadFull(conn, buf[:plen]); err != nil {
		t.Error(err)
		return
	}
	if user != "bob" || string(buf[:plen]) != "hunter2" {
		t.Errorf("socks auth = %q/%q", user, buf[:plen])
		conn.Write([]byte{0x01, 0x01})
		return
	}
	conn.Write([]byte{0x01, 0x00})
	// Request: VER, CMD, RSV, ATYP, ADDR, PORT
	if _, err := io.ReadFull(conn, buf[:4]); err != nil {
		t.Error(err)
		return
	}
	var host string
	switch buf[3] {
	case 0x01:
		if _, err := io.ReadFull(conn, buf[:4]); err != nil {
			t.Error(err)
			return
		}
		host = net.IP(buf[:4]).String()
	case 0x03:
		if _, err := io.ReadFull(conn, buf[:1]); err != nil {
			t.Error(err)
			return
		}
		if _, err := io.ReadFull(conn, buf[:int(buf[0])]); err != nil {
			t.Error(err)
			return
		}
		host = string(buf[:int(buf[0])])
	default:
		t.Errorf("unsupported ATYP %d", buf[3])
		return
	}
	if _, err := io.ReadFull(conn, buf[:2]); err != nil {
		t.Error(err)
		return
	}
	port := binary.BigEndian.Uint16(buf[:2])
	upstream, err := net.Dial("tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	if err != nil {
		t.Error(err)
		return
	}
	defer upstream.Close()
	conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
	go io.Copy(upstream, conn)
	io.Copy(conn, upstream)
}

// A bad stored proxy must fail loudly and never leak credentials.
func TestClientInvalidProxyFailsClearly(t *testing.T) {
	client := Client(5*time.Second, "ftp://alice:s3cret@proxy.example.com:21")
	_, err := client.Get("https://api.openai.com/v1/models")
	if err == nil || !strings.Contains(err.Error(), "proxy_url") {
		t.Fatalf("err = %v, want clear proxy_url error", err)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error leaks proxy credentials: %v", err)
	}
}

// Providers are rebuilt per request; the transport (and its pooled
// SOCKS5+TCP+TLS connections through the tunnel) must not be.
func TestClientReusesTransportPerProxyURL(t *testing.T) {
	a1 := Client(5*time.Second, "socks5://bob:hunter2@proxy.example.com:1080")
	a2 := Client(60*time.Second, "socks5://bob:hunter2@proxy.example.com:1080/")
	if a1.Transport != a2.Transport {
		t.Fatal("same proxy URL must share one transport (keepalive pool)")
	}
	if a1.Timeout == a2.Timeout {
		t.Fatal("clients keep their own timeouts; only the transport is shared")
	}
	b := Client(5*time.Second, "socks5://bob:hunter2@other.example.com:1080")
	if b.Transport == a1.Transport {
		t.Fatal("different proxy URL must get a different transport")
	}
	c := Client(5*time.Second, "socks5://alice:hunter2@proxy.example.com:1080")
	if c.Transport == a1.Transport {
		t.Fatal("different proxy credentials must get a different transport")
	}
	d1 := Client(5*time.Second, "")
	d2 := Client(5*time.Second, "  ")
	if d1.Transport != d2.Transport {
		t.Fatal("direct traffic must share the cached direct transport")
	}
	if d1.Transport == a1.Transport {
		t.Fatal("direct and proxied traffic must not share a transport")
	}
	tr, ok := a1.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type %T, want *http.Transport", a1.Transport)
	}
	if tr.MaxIdleConnsPerHost < 10 || tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("idle pool not tuned for reuse: MaxIdleConnsPerHost=%d IdleConnTimeout=%s",
			tr.MaxIdleConnsPerHost, tr.IdleConnTimeout)
	}
}

// Concurrent per-request provider construction must be race-free and still
// converge on one transport per route.
func TestClientTransportCacheConcurrent(t *testing.T) {
	const workers = 32
	transports := make(chan http.RoundTripper, workers)
	done := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func() {
			transports <- Client(time.Second, "http://proxy.example.com:18080").Transport
			done <- struct{}{}
		}()
	}
	var first http.RoundTripper
	for i := 0; i < workers; i++ {
		<-done
		tr := <-transports
		if first == nil {
			first = tr
		} else if tr != first {
			t.Fatal("concurrent clients for one proxy URL got different transports")
		}
	}
}
