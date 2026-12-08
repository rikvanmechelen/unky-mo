package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Google IAP in front of mo web (docs/plans/pwa.md "Behind a sign-in
// proxy"). IAP signs every request it lets through with an ES256 JWT in
// x-goog-iap-jwt-assertion. With [web] iap_audience set, mo web checks it
// on every request, so one that skipped IAP (a firewall opened by mistake,
// another host on the VPC) is refused even before mo's own login. With
// iap_login, a request IAP signed for an allowed email needs no mo login on
// top: the phone signs in once. Device tokens keep working for the shell.

const (
	iapHeader  = "X-Goog-Iap-Jwt-Assertion"
	iapIssuer  = "https://cloud.google.com/iap"
	iapKeysURL = "https://www.gstatic.com/iap/verify/public_key-jwk"
	// iapSkew is the clock difference allowed on exp and iat.
	iapSkew = 30 * time.Second
	// iapKeysMaxAge refreshes the key set this often; iapKeysRetry is the
	// least time between fetches for a key id it doesn't have yet.
	iapKeysMaxAge = 12 * time.Hour
	iapKeysRetry  = time.Minute
	maxIAPKeyBody = 64 << 10
)

// IAPVerifier checks IAP's signed header for one audience and a set of
// emails.
type IAPVerifier struct {
	audience string
	emails   map[string]bool
	// Login lets a verified request skip mo's own login (iap_login).
	Login bool

	fetch func(ctx context.Context) ([]byte, error)
	now   func() time.Time

	mu      sync.Mutex
	keys    map[string]*ecdsa.PublicKey
	fetched time.Time // last successful fetch
	tried   time.Time // last attempt
}

// NewIAPVerifier checks for audience ("/projects/<number>/locations/
// <region>/services/<service>" for Cloud Run) and the given emails, of
// which there must be at least one.
func NewIAPVerifier(audience string, emails []string, login bool) (*IAPVerifier, error) {
	if strings.TrimSpace(audience) == "" {
		return nil, errors.New("iap_audience is empty")
	}
	v := &IAPVerifier{audience: audience, emails: map[string]bool{}, Login: login, now: time.Now}
	for _, e := range emails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			v.emails[e] = true
		}
	}
	if len(v.emails) == 0 {
		return nil, errors.New("iap_audience needs iap_emails: the Google accounts allowed in")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	v.fetch = func(ctx context.Context) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, iapKeysURL, nil)
		if err != nil {
			return nil, err
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("IAP keys: %s", res.Status)
		}
		return io.ReadAll(io.LimitReader(res.Body, maxIAPKeyBody))
	}
	return v, nil
}

type iapUserKey struct{}

// iapUser is the email IAP verified for this request, "" when none.
func iapUser(ctx context.Context) string {
	s, _ := ctx.Value(iapUserKey{}).(string)
	return s
}

// Wrap refuses every request without a valid assertion, except from a
// loopback peer (someone on the machine itself, e.g. through an SSH
// tunnel), which never went through IAP.
func (v *IAPVerifier) Wrap(h http.Handler) http.Handler {
	if v == nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a, err := netip.ParseAddr(remoteHost(r)); err == nil && a.Unmap().IsLoopback() {
			h.ServeHTTP(w, r)
			return
		}
		email, err := v.Verify(r.Context(), r.Header.Get(iapHeader))
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "this request didn't come through the sign-in", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), iapUserKey{}, email)
		if v.Login {
			ctx = context.WithValue(ctx, iapLoginKey{}, true)
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

type iapLoginKey struct{}

// iapLoggedIn: IAP verified this request and iap_login lets that stand in
// for mo's own login (RequireLogin).
func iapLoggedIn(ctx context.Context) bool {
	ok, _ := ctx.Value(iapLoginKey{}).(bool)
	return ok
}

// Verify checks token (signature, issuer, audience, expiry, email) and
// returns its email.
func (v *IAPVerifier) Verify(ctx context.Context, token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("not a JWT")
	}
	var head struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeSegment(parts[0], &head); err != nil {
		return "", err
	}
	if head.Alg != "ES256" || head.Kid == "" {
		return "", fmt.Errorf("unexpected JWT alg %q", head.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return "", errors.New("bad JWT signature encoding")
	}
	key, err := v.key(ctx, head.Kid)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return "", errors.New("bad JWT signature")
	}
	var claims struct {
		Iss   string          `json:"iss"`
		Aud   json.RawMessage `json:"aud"`
		Exp   int64           `json:"exp"`
		Iat   int64           `json:"iat"`
		Email string          `json:"email"`
	}
	if err := decodeSegment(parts[1], &claims); err != nil {
		return "", err
	}
	now := v.now()
	switch {
	case claims.Iss != iapIssuer:
		return "", fmt.Errorf("JWT issuer %q", claims.Iss)
	case !audienceIs(claims.Aud, v.audience):
		return "", errors.New("JWT for another audience")
	case claims.Exp == 0 || now.After(time.Unix(claims.Exp, 0).Add(iapSkew)):
		return "", errors.New("JWT expired")
	case claims.Iat == 0 || time.Unix(claims.Iat, 0).After(now.Add(iapSkew)):
		return "", errors.New("JWT issued in the future")
	}
	email := strings.ToLower(claims.Email)
	if !v.emails[email] {
		return "", fmt.Errorf("%q isn't in iap_emails", claims.Email)
	}
	return email, nil
}

// audienceIs: aud is a string, or a list holding want.
func audienceIs(raw json.RawMessage, want string) bool {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		for _, a := range many {
			if a == want {
				return true
			}
		}
	}
	return false
}

func decodeSegment(seg string, into any) error {
	raw, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return errors.New("bad JWT encoding")
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return errors.New("bad JWT JSON")
	}
	return nil
}

// key returns the public key kid names, fetching Google's key set when it
// is older than iapKeysMaxAge, or when kid is new (a key rotation), at most
// once per iapKeysRetry. A failed refresh keeps the keys already held.
func (v *IAPVerifier) key(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	k, ok := v.keys[kid]
	stale := v.keys == nil || now.Sub(v.fetched) > iapKeysMaxAge
	if ok && !stale {
		return k, nil
	}
	if !v.tried.IsZero() && now.Sub(v.tried) < iapKeysRetry {
		if ok {
			return k, nil // stale, but a refresh failed a moment ago
		}
		return nil, fmt.Errorf("unknown IAP key %q", kid)
	}
	v.tried = now
	body, err := v.fetch(ctx)
	if err == nil {
		var keys map[string]*ecdsa.PublicKey
		if keys, err = parseJWKSet(body); err == nil {
			v.keys, v.fetched = keys, now
		}
	}
	if k, ok := v.keys[kid]; ok {
		return k, nil
	}
	if err != nil {
		return nil, fmt.Errorf("fetching IAP keys: %w", err)
	}
	return nil, fmt.Errorf("unknown IAP key %q", kid)
}

// parseJWKSet reads the P-256 keys of a JWK set.
func parseJWKSet(body []byte) (map[string]*ecdsa.PublicKey, error) {
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			Kid string `json:"kid"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, err
	}
	out := map[string]*ecdsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "EC" || k.Crv != "P-256" || k.Kid == "" {
			continue
		}
		x, errX := base64.RawURLEncoding.DecodeString(k.X)
		y, errY := base64.RawURLEncoding.DecodeString(k.Y)
		if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
			continue
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			continue // not on the curve
		}
		out[k.Kid] = pub
	}
	if len(out) == 0 {
		return nil, errors.New("no usable keys")
	}
	return out, nil
}
