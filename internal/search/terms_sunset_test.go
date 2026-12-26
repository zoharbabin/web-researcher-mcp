package search

import (
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
)

func TestBuildQuery_Operators(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		params WebSearchParams
		want   string
	}{
		{"plain", WebSearchParams{Query: "go"}, "go"},
		{"exact and exclude", WebSearchParams{Query: "go", ExactTerms: "error handling", ExcludeTerms: "java -rust"}, `go "error handling" -java -rust`},
		{"quotes cannot break out", WebSearchParams{Query: "go", ExactTerms: `a" site:evil.com "b`}, `go "a site:evil.com b"`},
		{"empty after trimming", WebSearchParams{Query: "go", ExactTerms: ` " `, ExcludeTerms: " - "}, "go"},
		{"with site", WebSearchParams{Query: "go", ExcludeTerms: "java", Site: "go.dev"}, "go -java site:go.dev"},
	}
	for _, tc := range cases {
		if got := buildQuery(tc.params); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestGoogleSunset(t *testing.T) {
	t.Parallel()
	before := googleSunset.Add(-time.Second)
	keys := config.SearchConfig{Provider: "google", GoogleAPIKey: "k", GoogleCX: "cx"}
	implicit := keys
	implicit.ProviderImplicit = true

	if googleRetired(implicit, before) {
		t.Error("retired before the sunset")
	}
	if !googleRetired(implicit, googleSunset) {
		t.Error("implicit Google not retired at the sunset")
	}
	if googleRetired(keys, googleSunset.AddDate(1, 0, 0)) {
		t.Error("an explicit SEARCH_PROVIDER=google must be honored")
	}
	if GoogleNotice(config.SearchConfig{Provider: "brave"}, before) != "" {
		t.Error("notice without Google")
	}
	if GoogleNotice(keys, before) == "" || GoogleNotice(implicit, googleSunset) == GoogleNotice(implicit, before) {
		t.Error("notice should warn, then report the fallback")
	}

	want := "google"
	if !time.Now().Before(googleSunset) {
		want = "duckduckgo"
	}
	got := NewProvider(implicit, Deps{Breaker: circuit.New(circuit.Config{})}).Name()
	if got != want {
		t.Errorf("implicit provider = %q, want %q", got, want)
	}
}
