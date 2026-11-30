package server

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestComplianceDocNamesRealTests keeps docs/MCP_COMPLIANCE.md honest. Every
// `TestName` it cites must exist as a Go test function or a Python test class,
// and every file path it cites must exist. A renamed or deleted test then fails
// the build instead of leaving a row that proves nothing.
func TestComplianceDocNamesRealTests(t *testing.T) {
	t.Parallel()
	root := "../.."
	doc, err := os.ReadFile(filepath.Join(root, "docs", "MCP_COMPLIANCE.md"))
	if err != nil {
		t.Fatal(err)
	}

	goTests, pyClasses := map[string]bool{}, map[string]bool{}
	goFunc := regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	pyClass := regexp.MustCompile(`(?m)^class (Test\w+)\(`)
	for _, dir := range []string{"internal", "cmd", "tests"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			switch {
			case strings.HasSuffix(path, "_test.go"):
				src, rerr := os.ReadFile(path)
				if rerr != nil {
					return rerr
				}
				for _, m := range goFunc.FindAllStringSubmatch(string(src), -1) {
					goTests[m[1]] = true
				}
			case strings.HasSuffix(path, ".py") && strings.Contains(filepath.ToSlash(path), "tests/python/"):
				src, rerr := os.ReadFile(path)
				if rerr != nil {
					return rerr
				}
				for _, m := range pyClass.FindAllStringSubmatch(string(src), -1) {
					pyClasses[m[1]] = true
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}

	cited := 0
	for _, m := range regexp.MustCompile("`([^`\\s]+)`").FindAllStringSubmatch(string(doc), -1) {
		tok := m[1]
		switch {
		case strings.HasPrefix(tok, "Test"):
			cited++
			if !goTests[tok] && !pyClasses[tok] {
				t.Errorf("docs/MCP_COMPLIANCE.md cites %s, which is not a test in the repo", tok)
			}
		case regexp.MustCompile(`\.(go|py|sh|yml|md)$`).MatchString(tok) && !strings.Contains(tok, "<"):
			if _, err := os.Stat(filepath.Join(root, tok)); err != nil {
				// Doc-relative links inside the docs folder are allowed.
				if _, err2 := os.Stat(filepath.Join(root, "docs", tok)); err2 != nil {
					t.Errorf("docs/MCP_COMPLIANCE.md cites the file %s, which does not exist", tok)
				}
			}
		}
	}
	if cited < 30 {
		t.Errorf("only %d test names found in the doc; the matrix looks empty or the parser is wrong", cited)
	}
}
