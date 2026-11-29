package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// TestAcademicResultsToMapsKeepsEdgeAbstractsShort (#909): the abstract cap is
// 1,500 for search results, but citation_graph returns up to 50 records, so its
// edge lists stay at 500 runes.
func TestAcademicResultsToMapsKeepsEdgeAbstractsShort(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 1500)
	short := strings.Repeat("b", 400)
	cjk := strings.Repeat("日本語", 300)
	got := academicResultsToMaps([]search.AcademicResult{
		{Title: "long", Abstract: long},
		{Title: "short", Abstract: short},
		{Title: "cjk", Abstract: cjk},
		{Title: "none"},
	})
	if a := got[0]["abstract"].(string); a != strings.Repeat("a", citationEdgeAbstractRunes)+"..." {
		t.Errorf("long abstract = %d runes, want %d plus ...", len([]rune(a)), citationEdgeAbstractRunes)
	}
	if a := got[1]["abstract"].(string); a != short {
		t.Errorf("a short abstract was changed: %d runes", len([]rune(a)))
	}
	if a := got[2]["abstract"].(string); a != string([]rune(cjk)[:citationEdgeAbstractRunes])+"..." {
		t.Errorf("CJK abstract cut inside a character or at the wrong length: %d runes", len([]rune(a)))
	}
	if _, ok := got[3]["abstract"]; ok {
		t.Errorf("an empty abstract must stay out of the output")
	}
}

// TestAcademicSearchTellsAgentsHowToReadTheFullPaper (#909): the tool
// description and the abstract field both say the abstract can be cut and that
// paper_fulltext reads the whole paper.
func TestAcademicSearchTellsAgentsHowToReadTheFullPaper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sess := connectTestClient(ctx, t, createTestServer(setupTestDeps()))
	defer sess.Close()
	list, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range list.Tools {
		if tool.Name != "academic_search" {
			continue
		}
		for _, want := range []string{"paper_fulltext", "1,500", "Exa"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("description lacks %q: %s", want, tool.Description)
			}
		}
		if strings.Contains(tool.Description, "pair with scrape_page to read the full text") {
			t.Errorf("description still sends agents to scrape_page for the full text")
		}
		raw, _ := json.Marshal(tool.OutputSchema)
		if !strings.Contains(string(raw), "paper_fulltext") {
			t.Errorf("output schema abstract note does not name paper_fulltext")
		}
		return
	}
	t.Fatal("academic_search is not registered")
}
