package tools

import (
	"encoding/json"
	"sort"
	"testing"
)

// Size budget for the tools/list result (#929). Every MCP client loads every
// tool definition (description + inputSchema + outputSchema + annotations)
// into context, so this payload is paid on each session. The sizes below are
// the JSON bytes of each tool as the server sends it, measured with the full
// test registry (setupTestDeps registers every optional tool).
const (
	// toolsListTotalBudget caps the sum over all registered tools.
	toolsListTotalBudget = 135_000
	// toolsListNewToolBudget applies to a tool with no entry in toolsListBudget.
	toolsListNewToolBudget = 6_000
)

// toolsListBudget is the per-tool byte ceiling: the trimmed size plus about 10 percent.
var toolsListBudget = map[string]int{
	"academic_search":       4550,
	"archive_source":        2550,
	"audit_bibliography":    8800,
	"awesome_list_search":   3100,
	"brand_research":        6450,
	"citation_graph":        3750,
	"clinical_search":       3500,
	"company_recon":         4150,
	"econ_search":           4250,
	"filing_search":         3050,
	"format_bibliography":   2900,
	"get_my_analytics":      1000,
	"get_research_session":  3950,
	"image_search":          3400,
	"legal_search":          2550,
	"local_search":          3900,
	"memory_recall":         1350,
	"memory_save":           1250,
	"monarch_search":        4900,
	"monitor_query_check":   2200,
	"monitor_query_save":    1750,
	"news_search":           3500,
	"paper_fulltext":        3400,
	"patent_search":         3400,
	"research_export":       2100,
	"research_panel":        4700,
	"scrape_page":           11700,
	"search_and_scrape":     7400,
	"sequential_search":     6800,
	"site_login":            3600,
	"site_logout":           1100,
	"verify_citation":       9050,
	"verify_recommendation": 6850,
	"web_search":            5000,
	"workspace_contribute":  1200,
	"workspace_read":        1350,
}

const toolsListHowToFix = "tools/list is loaded into every client's context, so its size is a budget. " +
	"Shorten the description and field descriptions (keep every parameter, enum, constraint and the read-only/idempotency note), " +
	"drop repeated prose, and move long how-to text into an MCP prompt or resource. " +
	"If the growth is intended, raise the budget in internal/tools/toolslist_size_test.go and justify it in the PR."

// TestToolsListSizeBudget fails when a tool, or the whole tools/list result,
// grows past its byte budget, so the payload cannot creep up unnoticed (#929).
func TestToolsListSizeBudget(t *testing.T) {
	tl := listTools(t)
	sizes := make(map[string]int, len(tl))
	names := make([]string, 0, len(tl))
	total := 0
	for _, tool := range tl {
		b, err := json.Marshal(tool)
		if err != nil {
			t.Fatalf("marshal %s: %v", tool.Name, err)
		}
		sizes[tool.Name] = len(b)
		names = append(names, tool.Name)
		total += len(b)
	}
	sort.Slice(names, func(i, j int) bool { return sizes[names[i]] > sizes[names[j]] })

	for _, name := range names {
		budget, ok := toolsListBudget[name]
		if !ok {
			budget = toolsListNewToolBudget
		}
		t.Logf("%-24s %6d bytes (budget %d)", name, sizes[name], budget)
		if sizes[name] > budget {
			if !ok {
				t.Errorf("new tool %s is %d bytes, over the %d-byte default for tools without an entry. Trim it, then add it to toolsListBudget. %s", name, sizes[name], budget, toolsListHowToFix)
			} else {
				t.Errorf("tool %s is %d bytes, over its %d-byte budget. %s", name, sizes[name], budget, toolsListHowToFix)
			}
		}
	}
	t.Logf("TOTAL %d bytes for %d tools (budget %d)", total, len(tl), toolsListTotalBudget)
	if total > toolsListTotalBudget {
		t.Errorf("tools/list is %d bytes, over the %d-byte total budget. %s", total, toolsListTotalBudget, toolsListHowToFix)
	}
}
