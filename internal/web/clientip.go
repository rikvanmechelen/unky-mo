package web

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// TrustedProxies are the addresses of reverse proxies in front of mo web
// ([web] trusted_proxies), e.g. a Cloud Run proxy behind Google IAP
// (docs/plans/pwa.md "Behind a sign-in proxy"). Behind one, every request's
// RemoteAddr is the proxy's, so the failed-login limits (pairLimiter, the
// basic-auth one) would put every client in one bucket. A request from a
// trusted proxy is counted against the address its X-Forwarded-For names
// instead. Nothing else reads that address: it only picks a bucket.
type TrustedProxies []netip.Prefix

// ParseTrustedProxies reads CIDRs ("10.20.1.0/26") or single addresses.
func ParseTrustedProxies(list []string) (TrustedProxies, error) {
	var out TrustedProxies
	for _, s := range list {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxies: %q is neither an address nor a CIDR", s)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

func (t TrustedProxies) trusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range t {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

type clientIPKey struct{}

// Wrap resolves each request's client address (clientFor) for clientIP.
// With no trusted proxies it returns h as is.
func (t TrustedProxies) Wrap(h http.Handler) http.Handler {
	if len(t) == 0 {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientIPKey{}, t.clientFor(r))))
	})
}

// clientFor is the request's client address. A request from a trusted
// proxy is followed back through X-Forwarded-For, right to left (each proxy
// appends the address it got the request from), to the first address that
// isn't a trusted proxy: entries further left were written by the client
// itself and can say anything. An entry that doesn't parse stops the walk
// at the last trusted hop, so a garbled header costs its sender, not the
// other clients behind the same proxy.
func (t TrustedProxies) clientFor(r *http.Request) string {
	peer := remoteHost(r)
	a, err := netip.ParseAddr(peer)
	if err != nil || !t.trusted(a) {
		return peer
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		h, err := parseHop(hops[i])
		if err != nil {
			return client
		}
		client = h.String()
		if !t.trusted(h) {
			return client
		}
	}
	return client
}

// parseHop reads one X-Forwarded-For entry: an address, possibly with a
// port ("1.2.3.4:5", "[::1]:5").
func parseHop(s string) (netip.Addr, error) {
	s = strings.TrimSpace(s)
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), nil
	}
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	return a.Unmap(), err
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
