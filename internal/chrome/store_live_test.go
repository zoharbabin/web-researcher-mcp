//go:build live

package chrome

import (
	"context"
	"testing"
)

// Downloads the real current Chrome for Testing (about 200 MB) and renders a
// page with it.
func TestStoreLiveDownloadRuns(t *testing.T) {
	s := NewStore()
	if s == nil {
		t.Skip("Google publishes no build for this system")
	}
	s.dir = t.TempDir()
	if err := s.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, err := Probe(context.Background(), s.Binary(), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s sandbox=%v %s", s.Binary(), !e.NoSandbox, e.UserAgent)
}
