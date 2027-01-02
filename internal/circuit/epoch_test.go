package circuit

import (
	"errors"
	"testing"
)

func TestEpochChangeForgetsFailures(t *testing.T) {
	t.Parallel()
	var epoch uint64
	b := New(Config{FailureThreshold: 1, ResetTimeout: 3600, Epoch: func() uint64 { return epoch }})
	_ = b.Execute(func() error { return errors.New("down") })
	if b.Ready() {
		t.Fatal("breaker should be open")
	}
	epoch++
	if !b.Ready() || b.State() != StateClosed {
		t.Fatal("a network change should close the breaker")
	}
}
