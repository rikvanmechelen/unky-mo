package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testAud = "/projects/123/locations/europe-west1/services/unky-mo"

type iapKeys struct {
	keys    map[string]*ecdsa.PrivateKey
	fetches int
	fail    bool
}

func newIAPKeys(t *testing.T, kids ...string) *iapKeys {
	t.Helper()
	k := &iapKeys{keys: map[string]*ecdsa.PrivateKey{}}
	for _, kid := range kids {
		k.add(t, kid)
	}
	return k
}

func (k *iapKeys) add(t *testing.T, kid string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k.keys[kid] = priv
}

func (k *iapKeys) jwks(context.Context) ([]byte, error) {
	k.fetches++
	if k.fail {
		return nil, errors.New("network down")
	}
	var set struct {
		Keys []map[string]string `json:"keys"`
	}
	// An RSA key and a malformed EC key in the set are skipped.
	set.Keys = append(set.Keys, map[string]string{"kty": "RSA", "kid": "rsa", "n": "x", "e": "AQAB"})
	set.Keys = append(set.Keys, map[string]string{"kty": "EC", "crv": "P-256", "kid": "short", "x": "AA", "y": "AA"})
	for kid, p := range k.keys {
		b, err := p.PublicKey.Bytes() // 0x04 || x || y
		if err != nil {
			return nil, err
		}
		set.Keys = append(set.Keys, map[string]string{
			"kty": "EC", "crv": "P-256", "alg": "ES256", "use": "sig", "kid": kid,
			"x": base64.RawURLEncoding.EncodeToString(b[1:33]),
			"y": base64.RawURLEncoding.EncodeToString(b[33:]),
		})
	}
	return json.Marshal(set)
}

// sign makes a JWT; claims override the good defaults (a nil value drops
// the claim).
func (k *iapKeys) sign(t *testing.T, kid string, now time.Time, claims map[string]any) string {
	t.Helper()
	c := map[string]any{"iss": iapIssuer, "aud": testAud, "exp": now.Add(10 * time.Minute).Unix(), "iat": now.Add(-time.Minute).Unix(), "email": "rik@example.org"}
	for name, v := range claims {
		if v == nil {
			delete(c, name)
		} else {
			c[name] = v
		}
	}
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	signing := enc(map[string]string{"alg": "ES256", "kid": kid, "typ": "JWT"}) + "." + enc(c)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, k.keys[kid], digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func testVerifier(t *testing.T, k *iapKeys, now *time.Time, login bool) *IAPVerifier {
	t.Helper()
	v, err := NewIAPVerifier(testAud, []string{"Rik@Example.org"}, login)
	if err != nil {
		t.Fatal(err)
	}
	v.fetch = k.jwks
	v.now = func() time.Time { return *now }
	return v
}

func TestNewIAPVerifierNeedsAudienceAndEmails(t *testing.T) {
	if _, err := NewIAPVerifier("", []string{"a@b"}, false); err == nil {
		t.Error("no audience: want an error")
	}
	if _, err := NewIAPVerifier(testAud, []string{" "}, false); err == nil {
		t.Error("no emails: want an error")
	}
}

func TestIAPVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	k := newIAPKeys(t, "k1")
	v := testVerifier(t, k, &now, false)
	ctx := context.Background()

	if email, err := v.Verify(ctx, k.sign(t, "k1", now, nil)); err != nil || email != "rik@example.org" {
		t.Fatalf("good token: %q, %v", email, err)
	}
	if email, err := v.Verify(ctx, k.sign(t, "k1", now, map[string]any{"aud": []string{"other", testAud}})); err != nil || email == "" {
		t.Errorf("aud as a list holding ours: %v", err)
	}
	if _, err := v.Verify(ctx, k.sign(t, "k1", now, map[string]any{"email": "RIK@example.ORG"})); err != nil {
		t.Errorf("email case differs: %v", err)
	}

	for name, claims := range map[string]map[string]any{
		"another audience":    {"aud": "/projects/123/locations/europe-west1/services/other"},
		"aud list without us": {"aud": []string{"other"}},
		"another issuer":      {"iss": "https://accounts.google.com"},
		"expired":             {"exp": now.Add(-time.Minute).Unix()},
		"no exp":              {"exp": nil},
		"issued in future":    {"iat": now.Add(5 * time.Minute).Unix()},
		"no iat":              {"iat": nil},
		"another email":       {"email": "someone@example.org"},
		"no email":            {"email": nil},
	} {
		if _, err := v.Verify(ctx, k.sign(t, "k1", now, claims)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Within the allowed skew.
	if _, err := v.Verify(ctx, k.sign(t, "k1", now, map[string]any{"exp": now.Add(-10 * time.Second).Unix()})); err != nil {
		t.Errorf("expired 10 s ago (skew): %v", err)
	}

	good := k.sign(t, "k1", now, nil)
	parts := strings.Split(good, ".")
	other := newIAPKeys(t, "k1")
	forged := other.sign(t, "k1", now, nil)
	tamperedClaims := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"` + iapIssuer + `","aud":"` + testAud + `","exp":9999999999,"iat":1,"email":"rik@example.org"}`))
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"k1"}`))
	hs := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","kid":"k1"}`))
	for name, tok := range map[string]string{
		"empty":             "",
		"two parts":         parts[0] + "." + parts[1],
		"another key":       forged,
		"claims swapped":    parts[0] + "." + tamperedClaims + "." + parts[2],
		"alg none":          none + "." + parts[1] + ".",
		"alg HS256":         hs + "." + parts[1] + "." + parts[2],
		"short signature":   parts[0] + "." + parts[1] + "." + parts[2][:20],
		"garbage":           "a.b.c",
		"signature padding": good + "==",
	} {
		if _, err := v.Verify(ctx, tok); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestIAPKeyRefresh(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	k := newIAPKeys(t, "k1")
	v := testVerifier(t, k, &now, false)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := v.Verify(ctx, k.sign(t, "k1", now, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if k.fetches != 1 {
		t.Fatalf("fetches = %d, want 1 (cached)", k.fetches)
	}

	// A rotated-in key is fetched, but at most once a minute: within it
	// the new key is refused, after it fetched.
	k.add(t, "k2")
	if _, err := v.Verify(ctx, k.sign(t, "k2", now, nil)); err == nil || k.fetches != 1 {
		t.Fatalf("new key within the minute: %v, fetches %d", err, k.fetches)
	}
	now = now.Add(61 * time.Second)
	if _, err := v.Verify(ctx, k.sign(t, "k2", now, nil)); err != nil || k.fetches != 2 {
		t.Fatalf("new key: %v, fetches %d", err, k.fetches)
	}
	bogus := newIAPKeys(t, "k9")
	for i := 0; i < 5; i++ {
		v.Verify(ctx, bogus.sign(t, "k9", now, nil))
	}
	if k.fetches != 2 {
		t.Errorf("unknown kid refetched within the minute: %d fetches", k.fetches)
	}
	now = now.Add(2 * time.Minute)
	v.Verify(ctx, bogus.sign(t, "k9", now, nil))
	if k.fetches != 3 {
		t.Errorf("unknown kid after a minute: %d fetches, want 3", k.fetches)
	}

	// Past the max age the set is refreshed; a failed refresh keeps the
	// keys it had.
	now = now.Add(13 * time.Hour)
	k.fail = true
	if _, err := v.Verify(ctx, k.sign(t, "k1", now, nil)); err != nil {
		t.Errorf("stale keys kept on a failed refresh: %v", err)
	}
	if k.fetches != 4 {
		t.Errorf("fetches = %d, want 4", k.fetches)
	}

	// No keys at all and the fetch fails: refused.
	k2 := newIAPKeys(t, "k1")
	k2.fail = true
	v2 := testVerifier(t, k2, &now, false)
	if _, err := v2.Verify(ctx, k2.sign(t, "k1", now, nil)); err == nil {
		t.Error("accepted with no keys")
	}
}

func TestIAPWrap(t *testing.T) {
	now := time.Now()
	k := newIAPKeys(t, "k1")
	v := testVerifier(t, k, &now, false)
	var seen string
	h := v.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = iapUser(r.Context()) }))
	do := func(remote, token string) int {
		seen = ""
		r := httptest.NewRequest(http.MethodGet, "/hub", nil)
		r.RemoteAddr = remote
		if token != "" {
			r.Header.Set(iapHeader, token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := do("10.20.1.3:5", ""); code != http.StatusUnauthorized {
		t.Errorf("no assertion: %d, want 401", code)
	}
	if code := do("10.20.1.3:5", "x.y.z"); code != http.StatusUnauthorized {
		t.Errorf("bad assertion: %d, want 401", code)
	}
	if code := do("10.20.1.3:5", k.sign(t, "k1", now, nil)); code != http.StatusOK || seen != "rik@example.org" {
		t.Errorf("good assertion: %d, user %q", code, seen)
	}
	if code := do("127.0.0.1:5", ""); code != http.StatusOK || seen != "" {
		t.Errorf("loopback: %d, user %q", code, seen)
	}
	if code := do("[::1]:5", ""); code != http.StatusOK {
		t.Errorf("loopback v6: %d", code)
	}
	var nilV *IAPVerifier
	if nilV.Wrap(h) == nil {
		t.Error("a nil verifier must pass the handler through")
	}
}

// With iap_login a request IAP signed needs no mo login; without it, mo's
// login still applies on top of IAP. A device token sent along still names
// its device.
func TestIAPLoginStandsInForMoLogin(t *testing.T) {
	now := time.Now()
	k := newIAPKeys(t, "k1")
	for _, login := range []bool{false, true} {
		inner, _, _ := newLoginServer(t)
		token, _ := pair(t, inner)
		h := testVerifier(t, k, &now, login).Wrap(inner)
		get := func(path string, edit func(*http.Request)) *httptest.ResponseRecorder {
			return loginDo(h, http.MethodGet, path, "", func(r *http.Request) {
				r.Header.Set(iapHeader, k.sign(t, "k1", now, nil))
				if edit != nil {
					edit(r)
				}
			})
		}
		rec := get("/api/hub/whoami", nil)
		if !login {
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("without iap_login: whoami %d, want 401", rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"device":null`) {
			t.Errorf("iap_login: whoami %d %s", rec.Code, rec.Body)
		}
		rec = get("/api/hub/whoami", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) })
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"label":"Pixel"`) {
			t.Errorf("iap_login with a device token: %d %s", rec.Code, rec.Body)
		}
		// Without IAP's header nothing gets in, mo login or not.
		if rec := loginDo(h, http.MethodGet, "/api/hub/whoami", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }); rec.Code != http.StatusUnauthorized {
			t.Errorf("device token without IAP: %d, want 401", rec.Code)
		}
	}
}
