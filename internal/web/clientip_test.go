package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseTrustedProxies(t *testing.T) {
	got, err := ParseTrustedProxies([]string{"10.20.1.0/26", " 169.254.1.1 ", "10.20.1.5/26", "::ffff:10.0.0.1", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.20.1.0/26", "169.254.1.1/32", "10.20.1.0/26", "10.0.0.1/32", "fd00::/8"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("%d: got %s, want %s", i, got[i], want[i])
		}
	}
	for _, bad := range []string{"", "proxy.local", "10.0.0.0/33", "10.0.0.1:80"} {
		if _, err := ParseTrustedProxies([]string{bad}); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestClientFor(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"10.20.1.0/26", "169.254.0.0/16"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, remote string
		xff          []string
		want         string
	}{
		{"untrusted peer: its header is ignored", "203.0.113.9:1", []string{"1.1.1.1"}, "203.0.113.9"},
		{"trusted peer, one hop", "10.20.1.3:5", []string{"198.51.100.7"}, "198.51.100.7"},
		{"walks back through trusted hops", "10.20.1.3:5", []string{"198.51.100.7, 169.254.1.1"}, "198.51.100.7"},
		{"a forged entry left of the client is ignored", "10.20.1.3:5", []string{"6.6.6.6, 198.51.100.7, 169.254.1.1"}, "198.51.100.7"},
		{"several headers read as one list", "10.20.1.3:5", []string{"6.6.6.6", "198.51.100.7", "169.254.1.1"}, "198.51.100.7"},
		{"entries with ports", "10.20.1.3:5", []string{"[2001:db8::1]:443, 169.254.1.1:80"}, "2001:db8::1"},
		{"no header: the proxy", "10.20.1.3:5", nil, "10.20.1.3"},
		{"garbled entry stops at the last trusted hop", "10.20.1.3:5", []string{"198.51.100.7, garbage, 169.254.1.1"}, "169.254.1.1"},
		{"garbled rightmost entry: the proxy", "10.20.1.3:5", []string{"198.51.100.7, garbage"}, "10.20.1.3"},
		{"all trusted: the leftmost", "10.20.1.3:5", []string{"10.20.1.4, 169.254.1.1"}, "10.20.1.4"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := tp.clientFor(r); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// Behind a trusted proxy, one client's failed logins block that client
// only; without trusted_proxies they block everyone behind the proxy
// (what this setting is for), and an untrusted peer can't pick its bucket.
func TestPairRateLimitBehindProxy(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"10.20.1.0/26"})
	if err != nil {
		t.Fatal(err)
	}
	from := func(peer, xff string) func(*http.Request) {
		return func(r *http.Request) {
			r.RemoteAddr = peer
			if xff != "" {
				r.Header.Set("X-Forwarded-For", xff)
			}
		}
	}
	wrong := `{"username":"mo","password":"wrong","label":"x"}`
	right := `{"username":"mo","password":"s3cret","label":"x"}`
	fill := func(h http.Handler, edit func(*http.Request)) {
		t.Helper()
		for i := 0; i < pairFailuresPerMinute; i++ {
			if rec := loginDo(h, http.MethodPost, "/api/hub/pair", wrong, edit); rec.Code != http.StatusUnauthorized {
				t.Fatalf("attempt %d: %d", i, rec.Code)
			}
		}
	}

	h, _, _ := newLoginServer(t)
	h = tp.Wrap(h)
	fill(h, from("10.20.1.3:1", "198.51.100.7"))
	if rec := loginDo(h, http.MethodPost, "/api/hub/pair", right, from("10.20.1.9:1", "198.51.100.7")); rec.Code != http.StatusTooManyRequests {
		t.Errorf("same client through another proxy instance: %d, want 429", rec.Code)
	}
	if rec := loginDo(h, http.MethodPost, "/api/hub/pair", right, from("10.20.1.3:1", "198.51.100.8")); rec.Code != http.StatusOK {
		t.Errorf("another client behind the proxy: %d, want 200", rec.Code)
	}
	// An untrusted peer naming the blocked client doesn't land in its
	// bucket, and naming another doesn't get out of its own.
	if rec := loginDo(h, http.MethodPost, "/api/hub/pair", right, from("203.0.113.9:1", "198.51.100.7")); rec.Code != http.StatusOK {
		t.Errorf("untrusted peer naming the blocked client: %d, want 200", rec.Code)
	}

	// The basic-auth limiter goes by the same address.
	h2, _, _ := newLoginServer(t)
	h2 = tp.Wrap(h2)
	basic := func(pass, xff string) int {
		return loginDo(h2, http.MethodGet, "/api/sessions", "", func(r *http.Request) {
			from("10.20.1.3:1", xff)(r)
			r.SetBasicAuth("mo", pass)
		}).Code
	}
	for i := 0; i < pairFailuresPerMinute; i++ {
		basic("wrong", "198.51.100.7")
	}
	if code := basic("s3cret", "198.51.100.7"); code != http.StatusTooManyRequests {
		t.Errorf("basic, blocked client: %d, want 429", code)
	}
	if code := basic("s3cret", "198.51.100.8"); code == http.StatusTooManyRequests || code == http.StatusUnauthorized {
		t.Errorf("basic, another client behind the proxy: %d", code)
	}
}
