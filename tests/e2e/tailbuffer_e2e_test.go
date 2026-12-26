//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

func TestTailBuffer_KeepsOnlyTheTail(t *testing.T) {
	t.Parallel()
	b := &tailBuffer{}
	chunk := []byte(strings.Repeat("a", 64*1024))
	for range 100 {
		if n, err := b.Write(chunk); n != len(chunk) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	_, _ = b.Write([]byte("last line"))

	got := b.String()
	if len(got) != stderrTailBytes {
		t.Errorf("len = %d, want %d", len(got), stderrTailBytes)
	}
	if !strings.HasSuffix(got, "last line") {
		t.Error("newest bytes were dropped")
	}
	if len(b.buf) > 2*stderrTailBytes {
		t.Errorf("backing buffer holds %d bytes, want at most %d", len(b.buf), 2*stderrTailBytes)
	}
}
