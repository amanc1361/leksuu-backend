package aiproxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/proxy"
)

// Dialer returns a raw TCP dialer that reaches addr through proxyURL
// (empty = direct). It is the WebSocket counterpart of Client: the live
// voice relay dials OpenAI Realtime / Gemini Live through the same admin
// egress proxy as the HTTP provider calls. http/https proxies are used via
// CONNECT (https = TLS to the proxy first); socks5 via the SOCKS5 handshake.
// Errors name the proxy host only, never its credentials.
func Dialer(proxyURL string) (func(ctx context.Context, network, addr string) (net.Conn, error), error) {
	u, err := parse(proxyURL)
	if err != nil {
		return nil, err
	}
	if u == nil {
		d := &net.Dialer{Timeout: 15 * time.Second}
		return d.DialContext, nil
	}
	switch u.Scheme {
	case "socks5":
		dialer, err := socksDialer(u)
		if err != nil {
			return nil, err
		}
		if cd, ok := dialer.(proxy.ContextDialer); ok {
			return cd.DialContext, nil
		}
		return func(_ context.Context, network, addr string) (net.Conn, error) {
			return dialer.Dial(network, addr)
		}, nil
	case "http", "https":
		return func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialViaConnect(ctx, u, addr)
		}, nil
	}
	return nil, fmt.Errorf("ai proxy: proxy_url scheme %q is not supported (use http, https or socks5)", u.Scheme)
}

// socksDialer builds the SOCKS5 dialer for a parsed proxy URL (shared by the
// HTTP transport and the raw Dialer).
func socksDialer(u *url.URL) (proxy.Dialer, error) {
	var auth *proxy.Auth
	if u.User != nil {
		pass, _ := u.User.Password()
		auth = &proxy.Auth{User: u.User.Username(), Password: pass}
	}
	dialer, err := proxy.SOCKS5("tcp", u.Host, auth, &net.Dialer{Timeout: 15 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("ai proxy: cannot use socks5 proxy at %s: %w", u.Host, err)
	}
	return dialer, nil
}

// dialViaConnect opens a TCP connection to an http/https proxy and tunnels
// to addr with CONNECT. The returned conn may carry buffered bytes read past
// the CONNECT response headers.
func dialViaConnect(ctx context.Context, u *url.URL, addr string) (net.Conn, error) {
	proxyAddr := u.Host
	if u.Port() == "" {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		proxyAddr = net.JoinHostPort(u.Hostname(), port)
	}
	d := &net.Dialer{Timeout: 15 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("ai proxy: dial proxy %s: %w", u.Host, err)
	}
	conn := raw
	if u.Scheme == "https" {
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
			return nil, fmt.Errorf("ai proxy: tls handshake with proxy %s: %w", u.Host, err)
		}
		conn = tlsConn
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: addr},
		Host:   addr,
		Header: make(http.Header),
	}
	if u.User != nil {
		pass, _ := u.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + pass))
		req.Header.Set("Proxy-Authorization", "Basic "+cred)
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("ai proxy: CONNECT via %s: %w", u.Host, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("ai proxy: CONNECT via %s: %w", u.Host, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("ai proxy: CONNECT via %s refused: status %d", u.Host, resp.StatusCode)
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, br: br}, nil
	}
	return conn, nil
}

// bufferedConn drains bytes buffered past the CONNECT response before
// reading from the socket.
type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.br.Read(b) }
