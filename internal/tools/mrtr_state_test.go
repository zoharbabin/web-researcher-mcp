package tools

import (
	"strings"
	"testing"
	"time"
)

func testSigner(t *testing.T) (*StateSigner, *time.Time) {
	t.Helper()
	s, random := NewStateSigner("test-key-test-key-test-key-0123")
	if random {
		t.Fatal("an explicit key must not be reported as random")
	}
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	return s, &now
}

var wantClaims = stateClaims{Tool: "research_panel", Tenant: "t1", User: "u1", Digest: "abc"}

func TestStateRoundTrip(t *testing.T) {
	t.Parallel()
	s, _ := testSigner(t)
	if err := s.Verify(s.Sign(wantClaims, time.Minute), wantClaims); err != nil {
		t.Fatalf("a freshly signed token must verify: %v", err)
	}
}

func TestStateRejectsAnyMismatch(t *testing.T) {
	t.Parallel()
	s, _ := testSigner(t)
	tok := s.Sign(wantClaims, time.Minute)
	for name, w := range map[string]stateClaims{
		"other tool":   {Tool: "x", Tenant: "t1", User: "u1", Digest: "abc"},
		"other tenant": {Tool: "research_panel", Tenant: "t2", User: "u1", Digest: "abc"},
		"other user":   {Tool: "research_panel", Tenant: "t1", User: "u2", Digest: "abc"},
		"other digest": {Tool: "research_panel", Tenant: "t1", User: "u1", Digest: "zzz"},
	} {
		if err := s.Verify(tok, w); err == nil {
			t.Errorf("%s: token verified, want rejection", name)
		}
	}
}

func TestStateExpires(t *testing.T) {
	t.Parallel()
	s, now := testSigner(t)
	tok := s.Sign(wantClaims, time.Minute)
	*now = now.Add(59 * time.Second)
	if err := s.Verify(tok, wantClaims); err != nil {
		t.Errorf("still valid at 59s: %v", err)
	}
	*now = now.Add(2 * time.Second)
	if err := s.Verify(tok, wantClaims); err == nil {
		t.Error("expired token verified")
	}
}

func TestStateRejectsTamperingAndGarbage(t *testing.T) {
	t.Parallel()
	s, _ := testSigner(t)
	tok := s.Sign(wantClaims, time.Minute)
	payload, sig, _ := strings.Cut(tok, ".")

	other, _ := testSigner(t)
	other.key = []byte("a-different-key-a-different-key!")
	forged := other.Sign(wantClaims, time.Minute)

	cases := map[string]string{
		"empty":               "",
		"no dot":              "abcdef",
		"bad base64 sig":      payload + ".!!!",
		"swapped signature":   payload + "." + strings.Repeat("A", len(sig)),
		"flipped payload":     payload[:len(payload)-2] + "AA" + "." + sig,
		"signed by other key": forged,
		"payload only":        payload + ".",
	}
	for name, bad := range cases {
		if err := s.Verify(bad, wantClaims); err == nil {
			t.Errorf("%s: verified, want rejection", name)
		}
	}
}

func TestRandomKeyIsReportedAndUnique(t *testing.T) {
	t.Parallel()
	a, randA := NewStateSigner("")
	b, randB := NewStateSigner("")
	if !randA || !randB {
		t.Fatal("an empty key must be reported as random")
	}
	if err := b.Verify(a.Sign(wantClaims, time.Minute), wantClaims); err == nil {
		t.Error("two random keys must not verify each other's tokens")
	}
}
