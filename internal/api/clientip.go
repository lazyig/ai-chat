package api

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIP returns the client address of r (design 1.7). Traefik removes
// X-Forwarded-For sent by untrusted peers and appends the address it saw,
// so only when the TCP peer is one of the trusted proxies is the
// right-most X-Forwarded-For entry used (if it parses); otherwise the
// peer address itself.
func ClientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	peer := remoteAddr(r)
	if !peer.IsValid() || !inPrefixes(peer, trusted) {
		return peer
	}
	vals := r.Header.Values("X-Forwarded-For")
	if len(vals) == 0 {
		return peer
	}
	last := vals[len(vals)-1]
	if i := strings.LastIndexByte(last, ','); i >= 0 {
		last = last[i+1:]
	}
	a, err := netip.ParseAddr(strings.TrimSpace(last))
	if err != nil {
		return peer
	}
	return a.Unmap()
}

func remoteAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ipKey is the client IP of a request for logs ("?" if unknown).
func ipKey(r *http.Request, trusted []netip.Prefix) string {
	if a := ClientIP(r, trusted); a.IsValid() {
		return a.String()
	}
	return "?"
}

// limitKey is the rate limiter key of a request: the IPv4 address, or the
// IPv6 prefix of v6Bits (one client usually holds a whole /64, so per
// address limits would not limit at all).
func limitKey(r *http.Request, trusted []netip.Prefix, v6Bits int) string {
	a := ClientIP(r, trusted)
	switch {
	case !a.IsValid():
		return "?"
	case a.Is6() && v6Bits > 0 && v6Bits < 128:
		if p, err := a.Prefix(v6Bits); err == nil {
			return p.String()
		}
	}
	return a.String()
}
