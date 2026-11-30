package tools

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Multi Round-Trip Requests (MCP 2026-07-28, SEP-2322) hand the client an
// opaque requestState to send back on the retry. The retry can land on any pod
// and the client is not trusted, so the state is signed (HMAC-SHA256) and bound
// to who asked, which tool, and what was asked. It carries no secrets: anyone
// holding the token can read it, they just cannot change it.

// StateSigner signs and verifies requestState tokens.
type StateSigner struct {
	key []byte
	now func() time.Time
}

// NewStateSigner builds a signer from key. An empty key makes a random
// per-process key: fine for STDIO and a single pod, but a retry that reaches
// another pod then fails verification, so multi-pod deployments set
// MRTR_STATE_KEY. The second result reports whether the key was random.
func NewStateSigner(key string) (*StateSigner, bool) {
	random := key == ""
	k := []byte(key)
	if random {
		k = make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			panic("mrtr: no randomness available: " + err.Error()) // startup only; never on a request path
		}
	}
	return &StateSigner{key: k, now: time.Now}, random
}

// stateClaims is what a requestState vouches for.
type stateClaims struct {
	Tool   string `json:"t"`
	Tenant string `json:"n"`
	User   string `json:"u"`
	Digest string `json:"d"` // what was asked: a hash of the call's arguments
	Exp    int64  `json:"e"`
}

var errBadState = errors.New("requestState is invalid, expired, or for a different request")

// Sign returns a token for claims that is valid for ttl.
func (s *StateSigner) Sign(c stateClaims, ttl time.Duration) string {
	c.Exp = s.now().Add(ttl).Unix()
	body, _ := json.Marshal(c) // fixed shape of strings and an int: cannot fail
	payload := base64.RawURLEncoding.EncodeToString(body)
	return payload + "." + base64.RawURLEncoding.EncodeToString(s.mac(payload))
}

// Verify checks the signature and expiry, and that the token was issued for
// exactly want (tool, tenant, user, digest). Any mismatch returns errBadState.
func (s *StateSigner) Verify(token string, want stateClaims) error {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		return errBadState
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(payload)) { // constant time
		return errBadState
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return errBadState
	}
	var c stateClaims
	if json.Unmarshal(body, &c) != nil || s.now().Unix() > c.Exp {
		return errBadState
	}
	if c.Tool != want.Tool || c.Tenant != want.Tenant || c.User != want.User || c.Digest != want.Digest {
		return errBadState
	}
	return nil
}

func (s *StateSigner) mac(payload string) []byte {
	h := hmac.New(sha256.New, s.key)
	h.Write([]byte(payload))
	return h.Sum(nil)
}
