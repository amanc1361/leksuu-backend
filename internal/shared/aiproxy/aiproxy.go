// Package aiproxy builds HTTP clients for outbound AI provider calls,
// optionally routed through an admin-configured egress proxy. This exists
// because the production server may sit in a country the provider does not
// serve (e.g. OpenAI/Gemini answer 403 unsupported_country_region_territory);
// routing AI traffic through a proxy on a foreign server fixes egress
// without moving the whole platform.
//
// Supported proxy URLs: http://, https:// and socks5://, each optionally
// carrying user:pass credentials. The URL is a secret: it is masked in
// admin responses and never embedded in errors or logs (host only).
package aiproxy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// Validate reports whether raw is an acceptable proxy URL. Empty means
// "no proxy" and is valid.
func Validate(raw string) error {
	_, err := parse(raw)
	return err
}

// parse validates and parses a proxy URL; nil, nil means no proxy.
func parse(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		// url.Parse errors quote the raw URL, which may carry credentials;
		// never propagate them.
		return nil, fmt.Errorf("ai proxy: proxy_url is not a valid URL")
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	default:
		return nil, fmt.Errorf("ai proxy: proxy_url scheme %q is not supported (use http, https or socks5)", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("ai proxy: proxy_url must include a host (e.g. http://proxy.example.com:8080)")
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("ai proxy: proxy_url must not contain a path, query or fragment")
	}
	return u, nil
}

// Client returns an HTTP client with the given timeout whose traffic goes
// through proxyURL (empty = direct, default transport). An invalid proxyURL
// yields a client whose every request fails with a clear error, so a bad
// stored value surfaces in provider logs and the admin test instead of
// silently bypassing the proxy (which would leak the unsupported egress IP
// and fail at the provider anyway). Settings save rejects invalid values,
// so this is only a backstop for values stored before validation existed.
func Client(timeout time.Duration, proxyURL string) *http.Client {
	u, err := parse(proxyURL)
	if err != nil {
		return &http.Client{Timeout: timeout, Transport: errTransport{err: err}}
	}
	if u == nil {
		return &http.Client{Timeout: timeout}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	switch u.Scheme {
	case "http", "https":
		transport.Proxy = http.ProxyURL(u)
	case "socks5":
		var auth *proxy.Auth
		if u.User != nil {
			pass, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: pass}
		}
		dialer, derr := proxy.SOCKS5("tcp", u.Host, auth, proxy.Direct)
		if derr != nil {
			return &http.Client{Timeout: timeout, Transport: errTransport{
				err: fmt.Errorf("ai proxy: cannot use socks5 proxy at %s: %w", u.Host, derr)}}
		}
		transport.Proxy = nil
		if cd, ok := dialer.(proxy.ContextDialer); ok {
			transport.DialContext = cd.DialContext
		} else {
			transport.DialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
				return dialer.Dial(network, addr)
			}
		}
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

// errTransport fails every request with the same configuration error.
type errTransport struct{ err error }

func (t errTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }
