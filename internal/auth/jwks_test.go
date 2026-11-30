package auth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/config"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// padN left-pads to a fixed width (32 bytes for P-256, as JWS and JWK use).
func padN(n *big.Int, width int) []byte {
	b := n.Bytes()
	out := make([]byte, width)
	copy(out[width-len(b):], b)
	return out
}

func pad32(n *big.Int) []byte { return padN(n, 32) }

func rsaJWK(kid, use, alg string, pub *rsa.PublicKey) map[string]any {
	k := map[string]any{
		"kty": "RSA", "kid": kid,
		"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes()),
	}
	if use != "" {
		k["use"] = use
	}
	if alg != "" {
		k["alg"] = alg
	}
	return k
}

func ecJWK(kid, alg, crv string, pub *ecdsa.PublicKey) map[string]any {
	k := map[string]any{
		"kty": "EC", "kid": kid, "use": "sig", "crv": crv,
		"x": b64(padN(pub.X, (pub.Curve.Params().BitSize+7)/8)), "y": b64(padN(pub.Y, (pub.Curve.Params().BitSize+7)/8)),
	}
	if alg != "" {
		k["alg"] = alg
	}
	return k
}

// signAlg signs a token with any supported algorithm. alg is written to the
// header exactly as given, so tests can lie about it.
func signAlg(t *testing.T, alg, kid string, payload map[string]any, signer func(digest []byte) []byte) string {
	t.Helper()
	hj, _ := json.Marshal(map[string]any{"alg": alg, "typ": "JWT", "kid": kid})
	pj, _ := json.Marshal(payload)
	in := b64(hj) + "." + b64(pj)
	digest := sha256.Sum256([]byte(in))
	return in + "." + b64(signer(digest[:]))
}

func signRS(t *testing.T, key *rsa.PrivateKey) func([]byte) []byte {
	return func(d []byte) []byte {
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d)
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
}

func signPS(t *testing.T, key *rsa.PrivateKey) func([]byte) []byte {
	return func(d []byte) []byte {
		sig, err := rsa.SignPSS(rand.Reader, key, crypto.SHA256, d, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
}

func signES(t *testing.T, key *ecdsa.PrivateKey) func([]byte) []byte {
	return func(d []byte) []byte {
		r, s, err := ecdsa.Sign(rand.Reader, key, d)
		if err != nil {
			t.Fatal(err)
		}
		return append(pad32(r), pad32(s)...)
	}
}

// jwksFixture serves a custom key set at the legacy path and builds a
// Middleware whose issuer is that server.
func jwksFixture(t *testing.T, keys ...map[string]any) (*Middleware, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/jwks.json" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	t.Cleanup(srv.Close)
	m := NewMiddleware(config.OAuthConfig{IssuerURL: srv.URL, Audience: "mcp-server", JWKSRefreshInterval: time.Hour})
	t.Cleanup(m.Stop)
	if err := m.fetchJWKS(); err != nil {
		t.Fatalf("fetchJWKS: %v", err)
	}
	return m, srv.URL
}

func accepted(m *Middleware, token string) error {
	_, err := m.validateToken(token)
	return err
}

func TestAlgorithmsAccepted(t *testing.T) {
	t.Parallel()
	rk := testKey(t)
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m, iss := jwksFixture(t, rsaJWK("rsa", "sig", "", &rk.PublicKey), ecJWK("ec", "", "P-256", &ek.PublicKey))

	cases := map[string]string{
		"RS256": signAlg(t, "RS256", "rsa", validPayload(iss), signRS(t, rk)),
		"PS256": signAlg(t, "PS256", "rsa", validPayload(iss), signPS(t, rk)),
		"ES256": signAlg(t, "ES256", "ec", validPayload(iss), signES(t, ek)),
	}
	for name, tok := range cases {
		if err := accepted(m, tok); err != nil {
			t.Errorf("%s token rejected: %v", name, err)
		}
	}
}

func TestUnsafeAlgorithmsRejected(t *testing.T) {
	t.Parallel()
	rk := testKey(t)
	m, iss := jwksFixture(t, rsaJWK("rsa", "sig", "", &rk.PublicKey))
	for _, alg := range []string{"none", "HS256", "HS512", "RS384", "ES384", "PS512", ""} {
		tok := signAlg(t, alg, "rsa", validPayload(iss), signRS(t, rk))
		err := accepted(m, tok)
		if err == nil || !strings.Contains(err.Error(), "unsupported algorithm") {
			t.Errorf("alg %q: err = %v, want unsupported algorithm", alg, err)
		}
	}
}

// A key may only verify the algorithms that fit its type, and a pinned alg is
// binding: no downgrade and no key-type confusion.
func TestAlgorithmKeyConfusionRejected(t *testing.T) {
	t.Parallel()
	rk := testKey(t)
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	m, iss := jwksFixture(t,
		rsaJWK("rsa", "sig", "", &rk.PublicKey),
		ecJWK("ec", "", "P-256", &ek.PublicKey),
		rsaJWK("pinned", "sig", "RS256", &rk.PublicKey),
	)
	cases := []struct {
		name string
		tok  string
	}{
		{"ES256 token against an RSA key", signAlg(t, "ES256", "rsa", validPayload(iss), signES(t, ek))},
		{"RS256 token against an EC key", signAlg(t, "RS256", "ec", validPayload(iss), signRS(t, rk))},
		{"PS256 token against a key pinned to RS256", signAlg(t, "PS256", "pinned", validPayload(iss), signPS(t, rk))},
	}
	for _, tc := range cases {
		if err := accepted(m, tc.tok); err == nil {
			t.Errorf("%s: accepted, want rejection", tc.name)
		}
	}
}

func TestES256SignatureMustBe64Bytes(t *testing.T) {
	t.Parallel()
	ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	m, iss := jwksFixture(t, ecJWK("ec", "", "P-256", &ek.PublicKey))
	short := signAlg(t, "ES256", "ec", validPayload(iss), func(d []byte) []byte { return signES(t, ek)(d)[:63] })
	if err := accepted(m, short); err == nil {
		t.Error("63-byte ES256 signature accepted")
	}
	der := signAlg(t, "ES256", "ec", validPayload(iss), func(d []byte) []byte {
		sig, _ := ecdsa.SignASN1(rand.Reader, ek, d) // wrong encoding for JWS
		return sig
	})
	if err := accepted(m, der); err == nil {
		t.Error("ASN.1/DER ES256 signature accepted")
	}
}

func TestKeyFiltering(t *testing.T) {
	t.Parallel()
	rk := testKey(t)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	good, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	off := ecJWK("offcurve", "", "P-256", &good.PublicKey)
	off["y"] = b64(pad32(big.NewInt(12345))) // not a point on the curve
	m, _ := jwksFixture(t,
		rsaJWK("enc", "enc", "", &rk.PublicKey),          // encryption key: skipped
		rsaJWK("nouse", "", "", &rk.PublicKey),           // use is optional: kept
		ecJWK("p384", "ES256", "P-384", &p384.PublicKey), // wrong curve: skipped
		off, // invalid point: skipped
		rsaJWK("badalg", "sig", "HS256", &rk.PublicKey), // impossible alg for RSA: skipped
	)
	for kid, want := range map[string]bool{"enc": false, "nouse": true, "p384": false, "offcurve": false, "badalg": false} {
		_, err := m.jwksCache.getKey(kid)
		if (err == nil) != want {
			t.Errorf("key %q cached = %v, want %v", kid, err == nil, want)
		}
	}
}

// metaServer serves issuer metadata and a JWKS at custom locations.
type metaServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func (ms *metaServer) count(path string) int {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.hits[path]
}

func newMetaServer(t *testing.T, key *rsa.PrivateKey, routes func(base string) map[string]any) *metaServer {
	t.Helper()
	ms := &metaServer{hits: map[string]int{}}
	ms.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ms.mu.Lock()
		ms.hits[r.URL.Path]++
		ms.mu.Unlock()
		doc, ok := routes(ms.URL)[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if raw, isRaw := doc.(string); isRaw {
			_, _ = w.Write([]byte(raw))
			return
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(ms.Close)
	return ms
}

func jwksDoc(key *rsa.PrivateKey) map[string]any {
	return map[string]any{"keys": []map[string]any{rsaJWK("k1", "sig", "", &key.PublicKey)}}
}

func discoveryMiddleware(t *testing.T, issuer, jwksURL string) *Middleware {
	t.Helper()
	m := NewMiddleware(config.OAuthConfig{IssuerURL: issuer, Audience: "mcp-server", JWKSURL: jwksURL, JWKSRefreshInterval: time.Hour})
	t.Cleanup(m.Stop)
	return m
}

func TestJWKSDiscovery(t *testing.T) {
	t.Parallel()
	key := testKey(t)

	t.Run("jwks_uri from RFC 8414 metadata, on a different path", func(t *testing.T) {
		t.Parallel()
		ms := newMetaServer(t, key, func(base string) map[string]any {
			return map[string]any{
				"/.well-known/oauth-authorization-server": map[string]any{"issuer": base, "jwks_uri": base + "/keys/v2"},
				"/keys/v2": jwksDoc(key),
			}
		})
		m := discoveryMiddleware(t, ms.URL, "")
		if err := m.fetchJWKS(); err != nil {
			t.Fatalf("fetchJWKS: %v", err)
		}
		if err := accepted(m, signAlg(t, "RS256", "k1", validPayload(ms.URL), signRS(t, key))); err != nil {
			t.Errorf("token rejected: %v", err)
		}
		if ms.count("/.well-known/jwks.json") != 0 {
			t.Error("legacy path was fetched although discovery succeeded")
		}
	})

	t.Run("OpenID Connect configuration", func(t *testing.T) {
		t.Parallel()
		ms := newMetaServer(t, key, func(base string) map[string]any {
			return map[string]any{
				"/.well-known/openid-configuration": map[string]any{"issuer": base + "/", "jwks_uri": base + "/oidc/certs"}, // trailing slash tolerated
				"/oidc/certs":                       jwksDoc(key),
			}
		})
		m := discoveryMiddleware(t, ms.URL, "")
		if err := m.fetchJWKS(); err != nil {
			t.Fatalf("fetchJWKS: %v", err)
		}
		if _, err := m.jwksCache.getKey("k1"); err != nil {
			t.Error("key not loaded via OIDC discovery")
		}
	})

	t.Run("issuer mismatch in metadata is not trusted", func(t *testing.T) {
		t.Parallel()
		ms := newMetaServer(t, key, func(base string) map[string]any {
			return map[string]any{
				"/.well-known/oauth-authorization-server": map[string]any{"issuer": "https://evil.example", "jwks_uri": base + "/keys/evil"},
				"/keys/evil": jwksDoc(key),
			}
		})
		m := discoveryMiddleware(t, ms.URL, "")
		if err := m.fetchJWKS(); err == nil {
			t.Error("keys were loaded from metadata whose issuer does not match")
		}
		if ms.count("/keys/evil") != 0 {
			t.Error("the untrusted jwks_uri was fetched")
		}
	})

	t.Run("no metadata falls back to the legacy path", func(t *testing.T) {
		t.Parallel()
		ms := newMetaServer(t, key, func(string) map[string]any {
			return map[string]any{"/.well-known/jwks.json": jwksDoc(key)}
		})
		m := discoveryMiddleware(t, ms.URL, "")
		if err := m.fetchJWKS(); err != nil {
			t.Fatalf("fetchJWKS: %v", err)
		}
		if _, err := m.jwksCache.getKey("k1"); err != nil {
			t.Error("legacy fallback did not load the key")
		}
	})

	t.Run("OAUTH_JWKS_URL overrides discovery", func(t *testing.T) {
		t.Parallel()
		ms := newMetaServer(t, key, func(base string) map[string]any {
			return map[string]any{
				"/.well-known/oauth-authorization-server": map[string]any{"issuer": base, "jwks_uri": base + "/keys/other"},
				"/pinned": jwksDoc(key),
			}
		})
		m := discoveryMiddleware(t, ms.URL, ms.URL+"/pinned")
		if err := m.fetchJWKS(); err != nil {
			t.Fatalf("fetchJWKS: %v", err)
		}
		// NewMiddleware also fetches once in the background, so "at least once".
		if ms.count("/.well-known/oauth-authorization-server") != 0 || ms.count("/pinned") < 1 {
			t.Errorf("hits: discovery %d, pinned %d; want 0 and at least 1", ms.count("/.well-known/oauth-authorization-server"), ms.count("/pinned"))
		}
	})

	t.Run("oversized metadata is cut off, not buffered", func(t *testing.T) {
		t.Parallel()
		ms := newMetaServer(t, key, func(string) map[string]any {
			return map[string]any{"/.well-known/oauth-authorization-server": strings.Repeat("x", 2<<20)}
		})
		m := discoveryMiddleware(t, ms.URL, "")
		if _, err := m.discoverJWKSURL(); err == nil {
			t.Error("2 MiB of garbage metadata did not produce an error")
		}
	})

	t.Run("jwks_uri with a non-http scheme is refused", func(t *testing.T) {
		t.Parallel()
		ms := newMetaServer(t, key, func(base string) map[string]any {
			return map[string]any{"/.well-known/oauth-authorization-server": map[string]any{"issuer": base, "jwks_uri": "file:///etc/passwd"}}
		})
		m := discoveryMiddleware(t, ms.URL, "")
		if u, err := m.discoverJWKSURL(); err == nil {
			t.Errorf("accepted jwks_uri %q", u)
		}
	})
}

func TestDiscoveryURLs(t *testing.T) {
	t.Parallel()
	got := discoveryURLs("https://idp.example/realms/main/")
	want := []string{
		"https://idp.example/.well-known/oauth-authorization-server/realms/main",
		"https://idp.example/realms/main/.well-known/oauth-authorization-server",
		"https://idp.example/realms/main/.well-known/openid-configuration",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := discoveryURLs("https://idp.example"); len(got) != 2 {
		t.Errorf("issuer without a path: got %v, want 2 URLs", got)
	}
	if got := discoveryURLs("not a url"); got != nil {
		t.Errorf("bad issuer: got %v, want none", got)
	}
}
