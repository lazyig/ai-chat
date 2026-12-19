package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Outbound policy. Connector URLs are typed by the owner, but the servers
// behind them name further URLs (redirects, OAuth metadata, SSE endpoints),
// so every connection is checked where it is made: at dial time, against
// the resolved address (DNS rebinding cannot get around it).

// errBlocked marks a refused address.
var errBlocked = errors.New("address not allowed")

// alwaysBlocked can not be opened with MCP_PRIVATE_CIDRS: link-local ranges
// hold the cloud metadata services.
var alwaysBlocked = prefixes("169.254.0.0/16", "fe80::/10", "fd00:ec2::254/128", "0.0.0.0/8", "224.0.0.0/4", "ff00::/8", "255.255.255.255/32")

// nonPublic needs an entry in MCP_PRIVATE_CIDRS.
var nonPublic = prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24",
	"192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "::/127", "fc00::/7", "2001:db8::/32",
	// Addresses embedding an IPv4 address (NAT64, 6to4, Teredo).
	"64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "2001::/32")

func prefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func inAny(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

type guard struct{ private []netip.Prefix }

// check decides whether a may be dialled. plain (http://): only private
// addresses the configuration allows, so nothing crosses the internet in
// the clear.
func (g guard) check(a netip.Addr, plain bool) error {
	a = a.Unmap().WithZone("")
	allowed := inAny(a, g.private)
	switch {
	case !a.IsValid() || inAny(a, alwaysBlocked):
		return fmt.Errorf("%w: %s", errBlocked, a)
	case inAny(a, nonPublic) && !allowed:
		return fmt.Errorf("%w: %s is a private address (allow it with MCP_PRIVATE_CIDRS)", errBlocked, a)
	case plain && !allowed:
		return fmt.Errorf("%w: http:// is only possible for addresses in MCP_PRIVATE_CIDRS; use https://", errBlocked)
	}
	return nil
}

type plainKey struct{}

// transport returns the guarded transport. It uses no proxy: a proxy would
// resolve and dial on its own, past the check.
func (g guard) transport() http.RoundTripper {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second,
		ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w: %s", errBlocked, address)
			}
			plain, _ := ctx.Value(plainKey{}).(bool)
			return g.check(ap.Addr(), plain)
		}}
	return &schemeTransport{&http.Transport{
		DialContext:           d.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 3 * time.Minute,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConns:          20,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     true,
	}}
}

// schemeTransport tells the dialer whether the request is plain http (the
// connection pool is keyed by scheme, so a connection is never shared).
type schemeTransport struct{ base *http.Transport }

func (t *schemeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	switch r.URL.Scheme {
	case "https":
	case "http":
		r = r.WithContext(context.WithValue(r.Context(), plainKey{}, true))
	default:
		return nil, fmt.Errorf("%w: scheme %q", errBlocked, r.URL.Scheme)
	}
	return t.base.RoundTrip(r)
}

// CheckURL validates a connector URL as typed (the address itself is
// checked when it is dialled).
func CheckURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http":
		return "", errors.New("the URL must look like https://host/path")
	case u.User != nil:
		return "", errors.New("the URL must not contain a user name or password; use a header")
	case u.Fragment != "" || len(raw) > 2048:
		return "", errors.New("the URL is too long or has a fragment")
	}
	u.Host = strings.ToLower(u.Host)
	return u.String(), nil
}

// origin is the scheme and host of a URL ("" if invalid).
func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// limitedBody fails a response that outgrows its limit, instead of
// silently cutting it.
type limitedBody struct {
	io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, errTooLarge
	}
	n, err := b.ReadCloser.Read(p)
	if b.left -= int64(n); b.left < 0 {
		return 0, errTooLarge
	}
	return n, err
}

var errTooLarge = errors.New("the server's response is too large")
