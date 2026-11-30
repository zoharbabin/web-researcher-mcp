package auth

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The MCP authorization spec forbids passing the client's access token through
// to upstream services. The simplest way to keep that true is to make sure no
// code outside this package can even see it: nothing reads the inbound
// Authorization header, and nothing reads the SDK's per-request extra data
// (which carries the inbound headers).
func TestInboundTokenNeverReachesUpstreamCode(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		`Header.Get("Authorization")`,
		`Header["Authorization"]`,
		`.Extra.Header`,
		`GetExtra()`,
		`RequestExtra`,
	}
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			slashed := filepath.ToSlash(path)
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
				strings.Contains(slashed, "internal/auth/") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, pat := range forbidden {
				if strings.Contains(string(src), pat) {
					t.Errorf("%s reads the inbound credential via %s; only internal/auth may see it", slashed, pat)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}
