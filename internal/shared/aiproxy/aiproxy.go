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
//
// Transports are cached process-wide, keyed by the (canonicalized) proxy
// URL — direct traffic uses its own cached transport too. Providers are
// rebuilt per request from admin settings, but they all share the cached
// transport, so the SOCKS5 dial through the egress tunnel plus the TCP and
// TLS handshakes to the provider are paid once and then reused via HTTP
// keepalive instead of on every AI call. When the admin changes the proxy
// URL the new value is a new cache key (new transport); the old transport's
// idle connections drain on IdleConnTimeout. Cache keys are admin-configured
// values only, so the map stays tiny; keys (which may carry credentials)
// live in memory only and are never logged.
package aiproxy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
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

// transportCache maps a canonical proxy-URL key ("" = direct) to the shared
// *http.Transport for that route.
var transportCache sync.Map // string -> *http.Transport

// cacheKey canonicalizes a parsed proxy URL so trivially different spellings
// of the same route (host case, trailing slash) share one transport. The
// key may contain credentials; it is only ever a map key, never logged.
func cacheKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(u.Scheme))
	b.WriteString("://")
	if u.User != nil {
		b.WriteString(u.User.String())
		b.WriteString("@")
	}
	b.WriteString(strings.ToLower(u.Host))
	return b.String()
}

// newTransport clones the default transport and tunes the idle pool for AI
// traffic: several concurrent learner calls to the same provider host should
// each find a warm connection (the default MaxIdleConnsPerHost is 2), and a
// connection through the tunnel is worth keeping for ~90s of idleness.
func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 100
	t.MaxIdleConnsPerHost = 10
	t.IdleConnTimeout = 90 * time.Second
	return t
}

// transportFor returns the cached transport for a parsed proxy URL (nil =
// direct), building and caching it on first use. Safe for concurrent use:
// racing builders produce equivalent transports and LoadOrStore keeps one;
// the loser was never used, so it holds no connections to drain.
func transportFor(u *url.URL) (*http.Transport, error) {
	key := cacheKey(u)
	if v, ok := transportCache.Load(key); ok {
		return v.(*http.Transport), nil
	}
	transport := newTransport()
	if u != nil {
		switch u.Scheme {
		case "http", "https":
			transport.Proxy = http.ProxyURL(u)
		case "socks5":
			dialer, derr := socksDialer(u)
			if derr != nil {
				return nil, derr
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
	}
	actual, _ := transportCache.LoadOrStore(key, transport)
	return actual.(*http.Transport), nil
}

// Client returns an HTTP client with the given timeout whose traffic goes
// through proxyURL (empty = direct). The client itself is new (timeouts
// differ per feature) but its Transport is the cached, shared one for that
// route, so connections are pooled and reused across requests. An invalid
// proxyURL yields a client whose every request fails with a clear error, so
// a bad stored value surfaces in provider logs and the admin test instead of
// silently bypassing the proxy (which would leak the unsupported egress IP
// and fail at the provider anyway). Settings save rejects invalid values,
// so this is only a backstop for values stored before validation existed.
func Client(timeout time.Duration, proxyURL string) *http.Client {
	u, err := parse(proxyURL)
	if err != nil {
		return &http.Client{Timeout: timeout, Transport: errTransport{err: err}}
	}
	transport, err := transportFor(u)
	if err != nil {
		return &http.Client{Timeout: timeout, Transport: errTransport{err: err}}
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

// errTransport fails every request with the same configuration error.
type errTransport struct{ err error }

func (t errTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }
