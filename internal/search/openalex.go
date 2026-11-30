package search

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

// OpenAlexProvider searches the OpenAlex API for scholarly works.
// Coverage: 287M+ works across all academic disciplines (CC0 data).
type OpenAlexProvider struct {
	email      string
	baseURL    string
	doiBaseURL string // doi.org content-negotiation base; defaults to doiOrgDefaultBaseURL
	deps       Deps
}

// doiOrgDefaultBaseURL is doi.org's content-negotiation endpoint, used by the
// DOI-to-title fallback (see #434) — the same keyless host already relied on by
// HandleDOIRegistry, just a different (Accept-negotiated) representation.
const doiOrgDefaultBaseURL = "https://doi.org"

// unquotePhrase strips one layer of surrounding double quotes, if present.
// Queries not wrapped in quotes are returned unchanged.
func unquotePhrase(q string) string {
	if len(q) >= 2 && strings.HasPrefix(q, `"`) && strings.HasSuffix(q, `"`) {
		return q[1 : len(q)-1]
	}
	return q
}

// NewOpenAlexProvider creates an OpenAlex provider using the given email for polite pool access.
func NewOpenAlexProvider(email string, deps Deps) *OpenAlexProvider {
	return &OpenAlexProvider{
		email:      email,
		baseURL:    "https://api.openalex.org",
		doiBaseURL: doiOrgDefaultBaseURL,
		deps:       deps,
	}
}

func (p *OpenAlexProvider) Name() string { return "openalex" }

func (p *OpenAlexProvider) Metadata() ProviderMeta {
	return ProviderMeta{
		Regions:      []string{"*"},
		Capabilities: []string{"search", "biblio", "citations", "semantic"},
		RateClass:    "free",
		Description:  "OpenAlex — open scholarly metadata, 287M+ works across all disciplines",
	}
}

func (p *OpenAlexProvider) Scholarly(ctx context.Context, params AcademicSearchParams) ([]AcademicResult, error) {
	var results []AcademicResult
	err := p.deps.Breaker.Execute(func() error {
		var er error
		results, er = p.doSearch(ctx, params)
		return er
	})
	return results, err
}

func (p *OpenAlexProvider) doSearch(ctx context.Context, params AcademicSearchParams) ([]AcademicResult, error) {
	num := clamp(params.NumResults, 1, 25)

	q := url.Values{}
	// #637: academic_search wraps named-entity/acronym queries in double
	// quotes (prepareAcademicQuery) to request exact-phrase search on
	// providers whose query translator supports it. OpenAlex's `search` param
	// instead reinterprets a quoted value as a strict `fulltext.search`
	// phrase filter across the entire document, collapsing recall (verified
	// live: "CRISPR gene editing off-target effects" quoted -> count 1,
	// unquoted -> count 67554, for the same otherwise-relevant query). Strip
	// the surrounding quotes so OpenAlex gets its normal relevance-ranked
	// search; other providers still receive the quoted variant unchanged.
	q.Set("search", unquotePhrase(params.Query))
	q.Set("per_page", fmt.Sprintf("%d", num))
	q.Set("mailto", p.email)

	var filters []string
	if params.YearFrom > 0 {
		filters = append(filters, fmt.Sprintf("from_publication_date:%d-01-01", params.YearFrom))
	}
	if params.YearTo > 0 {
		filters = append(filters, fmt.Sprintf("to_publication_date:%d-12-31", params.YearTo))
	}
	if params.OpenAccess {
		filters = append(filters, "open_access.is_oa:true")
	}
	if sourceID := openAlexSourceID(params.Source); sourceID != "" {
		filters = append(filters, "primary_location.source.id:"+sourceID)
	}
	if len(filters) > 0 {
		q.Set("filter", strings.Join(filters, ","))
	}

	if params.SortBy == "date" {
		q.Set("sort", "publication_date:desc")
	}

	reqURL := p.baseURL + "/works?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := p.deps.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openalex: request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		return nil, fmt.Errorf("openalex: rate limited: %w", circuit.ErrRateLimit)
	}
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("openalex: API error %d: %s", resp.StatusCode, string(body))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 5*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("openalex: failed to read response: %w", err)
	}

	return parseOpenAlexResponse(body)
}

// SetBaseURL overrides API base URL (testing).
func (p *OpenAlexProvider) SetBaseURL(base string) { p.baseURL = base }

// SetDOIBaseURL overrides the doi.org content-negotiation base URL (testing).
func (p *OpenAlexProvider) SetDOIBaseURL(base string) { p.doiBaseURL = base }

// Citations returns works that CITE the seed (forward edges), via the
// `cites:<openAlexID>` filter. OpenAlex supplies no citation-intent/influence
// signal, so the returned AcademicResults carry counts/metadata only — the
// counts-only v1 of the citation graph (#47). seedID may be a DOI or an OpenAlex
// work ID/URL.
func (p *OpenAlexProvider) Citations(ctx context.Context, seedID string, numResults int) ([]AcademicResult, error) {
	var out []AcademicResult
	err := p.deps.Breaker.Execute(func() error {
		oaID, er := p.resolveWorkID(ctx, seedID)
		if er != nil {
			return er
		}
		if oaID == "" {
			return nil
		}
		q := url.Values{}
		q.Set("filter", "cites:"+oaID)
		q.Set("per_page", fmt.Sprintf("%d", clamp(numResults, 1, 25)))
		q.Set("mailto", p.email)
		body, er := p.get(ctx, "/works?"+q.Encode())
		if er != nil {
			return er
		}
		res, er := parseOpenAlexResponse(body)
		out = res
		return er
	})
	return out, err
}

// References returns works the seed CITES (backward edges), read from the seed's
// own `referenced_works`. Same counts-only fidelity as Citations.
func (p *OpenAlexProvider) References(ctx context.Context, seedID string, numResults int) ([]AcademicResult, error) {
	var out []AcademicResult
	err := p.deps.Breaker.Execute(func() error {
		work, er := p.fetchWork(ctx, seedID)
		if er != nil || work == nil {
			return er
		}
		refs := work.ReferencedWorks
		if len(refs) > clamp(numResults, 1, 25) {
			refs = refs[:clamp(numResults, 1, 25)]
		}
		if len(refs) == 0 {
			return nil
		}
		// Batch-fetch the referenced works by OpenAlex ID (openalex.org/Wxxxx → Wxxxx).
		ids := make([]string, 0, len(refs))
		for _, r := range refs {
			ids = append(ids, shortOpenAlexID(r))
		}
		q := url.Values{}
		q.Set("filter", "openalex_id:"+strings.Join(ids, "|"))
		q.Set("per_page", fmt.Sprintf("%d", len(ids)))
		q.Set("mailto", p.email)
		body, er := p.get(ctx, "/works?"+q.Encode())
		if er != nil {
			return er
		}
		res, er := parseOpenAlexResponse(body)
		out = res
		return er
	})
	return out, err
}

// SupportsInfluenceSignal implements CitationSearcher: OpenAlex's edges are
// counts-only (see the Citations/References doc comments above) and never
// populate IsInfluential (#655). citation_graph's influential_only filter
// must no-op for this provider rather than discard every result.
func (p *OpenAlexProvider) SupportsInfluenceSignal() bool { return false }

// resolveWorkID resolves a DOI or OpenAlex URL/ID to a short OpenAlex work ID
// (e.g. "W2741809807"). Returns "" if the seed can't be resolved.
func (p *OpenAlexProvider) resolveWorkID(ctx context.Context, seedID string) (string, error) {
	w, err := p.fetchWork(ctx, seedID)
	if err != nil || w == nil {
		return "", err
	}
	return shortOpenAlexID(w.ID), nil
}

// fetchWork resolves a seed (DOI, OpenAlex ID/URL, or title) to a single work.
// DOI/OpenAlex-ID seeds use the direct /works/{id} entity endpoint; a plain
// title falls back to a search taking the top match.
func (p *OpenAlexProvider) fetchWork(ctx context.Context, seedID string) (*openAlexWork, error) {
	seedID = strings.TrimSpace(seedID)
	if seedID == "" {
		return nil, nil
	}
	switch {
	case isDOI(seedID):
		return p.fetchWorkByDOI(ctx, seedID)
	case strings.Contains(seedID, "openalex.org/") || isOpenAlexWorkID(seedID):
		path := "/works/" + url.PathEscape(shortOpenAlexID(seedID)) + "?mailto=" + url.QueryEscape(p.email)
		return p.fetchWorkByPath(ctx, path)
	default:
		return p.fetchWorkByTitle(ctx, seedID)
	}
}

// fetchWorkByDOI resolves a DOI-shaped seed via the direct /works/doi: entity
// endpoint. When OpenAlex has no entity for the DOI (a 404 — e.g. it re-minted
// its own DOI for the work, or the DOI is DataCite/arXiv-registered and outside
// OpenAlex's index, distinct from Crossref's already-documented arXiv-DOI gap in
// doi_registry.go), it attempts exactly one bounded keyless DOI→title resolution
// via doi.org's content-negotiated representation (see #434) and retries once as
// a title search — never a loop. If the title resolution itself fails or yields
// nothing, the original entity-lookup error is returned unchanged.
func (p *OpenAlexProvider) fetchWorkByDOI(ctx context.Context, doi string) (*openAlexWork, error) {
	path := "/works/doi:" + url.PathEscape(doi) + "?mailto=" + url.QueryEscape(p.email)
	w, err := p.fetchWorkByPath(ctx, path)
	if err == nil {
		return w, nil
	}
	if !isOpenAlexNotFoundErr(err) {
		return nil, err
	}
	title, terr := p.titleFromDOIOrg(ctx, doi)
	if terr != nil || title == "" {
		return nil, err
	}
	return p.fetchWorkByTitle(ctx, title)
}

// fetchWorkByPath fetches a single OpenAlex work entity at the given path.
func (p *OpenAlexProvider) fetchWorkByPath(ctx context.Context, path string) (*openAlexWork, error) {
	body, err := p.get(ctx, path)
	if err != nil {
		return nil, err
	}
	var w openAlexWork
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("openalex: parse: %w", err)
	}
	return &w, nil
}

// fetchWorkByTitle searches OpenAlex for the given title text, taking the top
// match. Returns (nil, nil) when nothing matches.
func (p *OpenAlexProvider) fetchWorkByTitle(ctx context.Context, title string) (*openAlexWork, error) {
	q := url.Values{}
	q.Set("search", title)
	q.Set("per_page", "1")
	q.Set("mailto", p.email)
	body, err := p.get(ctx, "/works?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var resp openAlexResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("openalex: parse: %w", err)
	}
	if len(resp.Results) == 0 {
		return nil, nil
	}
	return &resp.Results[0], nil
}

// isOpenAlexNotFoundErr reports whether err is the "not found" 404 this
// provider's own get() produces — as opposed to a transient failure (rate
// limit, network, 5xx) that should never trigger the DOI→title fallback.
func isOpenAlexNotFoundErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "openalex: not found")
}

// titleFromDOIOrg resolves a DOI to its bibliographic title via doi.org's
// content-negotiated CSL-JSON representation (see #434) — a keyless,
// registrar-agnostic lookup that works for DataCite/arXiv-registered DOIs
// OpenAlex's own entity endpoint has no record for. The same doi.org host
// HandleDOIRegistry already relies on, just a different Accept-negotiated
// representation; no new external dependency. Best-effort: a transport or
// parse failure returns ("", err), never a fabricated title.
func (p *OpenAlexProvider) titleFromDOIOrg(ctx context.Context, doi string) (string, error) {
	reqURL := p.doiBaseURL + "/" + crossrefEscapeDOI(doi)
	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.citationstyles.csl+json")
	resp, err := p.deps.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("doi.org: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("doi.org: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}
	var rec struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		return "", fmt.Errorf("doi.org: parse: %w", err)
	}
	return rec.Title, nil
}

// get performs a bare GET against the OpenAlex API (no breaker — callers wrap).
func (p *OpenAlexProvider) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", p.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.deps.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openalex: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		return nil, fmt.Errorf("openalex: rate limited: %w", circuit.ErrRateLimit)
	}
	if resp.StatusCode == 404 {
		return nil, fmt.Errorf("openalex: not found")
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("openalex: API error %d: %s", resp.StatusCode, string(b))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 5*1024*1024))
}

// isOpenAlexWorkID reports whether seed looks like a bare OpenAlex work ID:
// "W" (any case) followed by one or more digits (e.g. "W2741809807"). A plain
// title that merely starts with "W" (e.g. "Why transformers work") is NOT a work
// ID, so it correctly falls through to the title-search path.
func isOpenAlexWorkID(seed string) bool {
	if len(seed) < 2 || (seed[0] != 'W' && seed[0] != 'w') {
		return false
	}
	for i := 1; i < len(seed); i++ {
		if seed[i] < '0' || seed[i] > '9' {
			return false
		}
	}
	return true
}

// shortOpenAlexID extracts the bare work ID ("W123…") from a full OpenAlex URL
// or returns the input unchanged if already short.
func shortOpenAlexID(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		return id[i+1:]
	}
	return id
}

type openAlexResponse struct {
	Results []openAlexWork `json:"results"`
}

type openAlexWork struct {
	ID                    string               `json:"id"`
	Title                 string               `json:"display_name"`
	DOI                   string               `json:"doi"`
	PublicationYear       int                  `json:"publication_year"`
	CitedByCount          int                  `json:"cited_by_count"`
	Authorships           []openAlexAuthorship `json:"authorships"`
	PrimaryLocation       *openAlexLocation    `json:"primary_location"`
	OpenAccess            openAlexOA           `json:"open_access"`
	AbstractInvertedIndex map[string][]int     `json:"abstract_inverted_index"`
	ReferencedWorks       []string             `json:"referenced_works"`
}

type openAlexAuthorship struct {
	Author openAlexAuthor `json:"author"`
}

type openAlexAuthor struct {
	DisplayName string `json:"display_name"`
}

type openAlexLocation struct {
	Source *openAlexSource `json:"source"`
}

type openAlexSource struct {
	DisplayName string `json:"display_name"`
	IsInDoaj    bool   `json:"is_in_doaj"`
}

type openAlexOA struct {
	IsOA  bool   `json:"is_oa"`
	OAUrl string `json:"oa_url"`
}

func parseOpenAlexResponse(data []byte) ([]AcademicResult, error) {
	var resp openAlexResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("openalex: failed to parse response: %w", err)
	}

	results := make([]AcademicResult, 0, len(resp.Results))
	for i := range resp.Results {
		if resp.Results[i].Title == "" {
			continue
		}
		results = append(results, openAlexWorkToResult(&resp.Results[i]))
	}

	return results, nil
}

// openAlexWorkToResult converts one OpenAlex work to an AcademicResult. Shared by
// the search-list parser and the exact-DOI entity lookup (ResolveByDOI) so both
// emit identical record shapes.
func openAlexWorkToResult(work *openAlexWork) AcademicResult {
	result := AcademicResult{
		Title:         work.Title,
		Year:          work.PublicationYear,
		CitationCount: work.CitedByCount,
		OpenAccess:    work.OpenAccess.IsOA,
		Source:        "openalex",
	}
	if work.DOI != "" {
		result.DOI = strings.TrimPrefix(work.DOI, "https://doi.org/")
		result.URL = work.DOI
	}
	if work.OpenAccess.OAUrl != "" {
		result.PDFUrl = work.OpenAccess.OAUrl
	}
	if work.PrimaryLocation != nil && work.PrimaryLocation.Source != nil {
		result.Journal = work.PrimaryLocation.Source.DisplayName
		result.IsInDoaj = work.PrimaryLocation.Source.IsInDoaj
	}
	for _, a := range work.Authorships {
		if a.Author.DisplayName != "" {
			result.Authors = append(result.Authors, a.Author.DisplayName)
		}
	}
	result.Abstract = truncateText(reconstructAbstract(work.AbstractInvertedIndex), maxAbstractRunes)
	if result.URL == "" && result.DOI != "" {
		result.URL = "https://doi.org/" + result.DOI
	}
	return result
}

// ResolveByDOI fetches the EXACT work for a DOI via OpenAlex's /works/doi:{doi}
// entity endpoint (not a fuzzy search), satisfying the DOIResolver capability.
// Returns (nil, nil) when no record exists for the DOI.
func (p *OpenAlexProvider) ResolveByDOI(ctx context.Context, doi string) (*AcademicResult, error) {
	var out *AcademicResult
	err := p.deps.Breaker.Execute(func() error {
		work, er := p.fetchWork(ctx, doi)
		if er != nil || work == nil || work.Title == "" {
			return er
		}
		r := openAlexWorkToResult(work)
		out = &r
		return nil
	})
	return out, err
}

var _ DOIResolver = (*OpenAlexProvider)(nil)

// openAlexSourceID maps user-friendly source names to OpenAlex source IDs.
func openAlexSourceID(source string) string {
	switch strings.ToLower(source) {
	case "arxiv":
		return "S4306400194"
	case "pubmed":
		return "S4306525036"
	case "ieee":
		return "S202467917"
	case "nature":
		return "S137773608"
	case "springer":
		return "S70931966"
	default:
		return ""
	}
}

// reconstructAbstract rebuilds abstract text from OpenAlex's inverted index format.
// The inverted index maps each word to its position(s) in the text.
func reconstructAbstract(index map[string][]int) string {
	if len(index) == 0 {
		return ""
	}

	type wordPos struct {
		word string
		pos  int
	}

	var pairs []wordPos
	for word, positions := range index {
		for _, pos := range positions {
			pairs = append(pairs, wordPos{word: word, pos: pos})
		}
	}

	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].pos < pairs[j].pos
	})

	words := make([]string, len(pairs))
	for i, p := range pairs {
		words[i] = p.word
	}

	return strings.Join(words, " ")
}

var (
	_ AcademicProvider = (*OpenAlexProvider)(nil)
	_ CitationSearcher = (*OpenAlexProvider)(nil)
)
