package circuit

import (
	"errors"
	"testing"
	"time"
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

func TestOutcomeFromAnOlderEpochIsDropped(t *testing.T) {
	t.Parallel()
	var epoch uint64
	b := New(Config{FailureThreshold: 1, ResetTimeout: 3600, Epoch: func() uint64 { return epoch }})
	if !b.Ready() {
		t.Fatal("a new breaker should be ready")
	}
	mark := b.Mark() // the call starts on the old network
	epoch++          // the network changes while it runs
	b.Record(mark, &RateLimitError{After: 3600})
	if !b.Ready() || b.State() != StateClosed {
		t.Fatal("a failure from before the network change opened the breaker")
	}
	// The same failure on the current network counts.
	b.Record(b.Mark(), errors.New("down"))
	if b.Ready() {
		t.Fatal("a failure on the current network should open the breaker")
	}
}

func TestEpochNeverGoesBack(t *testing.T) {
	t.Parallel()
	epoch := uint64(2)
	b := New(Config{FailureThreshold: 1, ResetTimeout: 3600, Epoch: func() uint64 { return epoch }})
	_ = b.Execute(func() error { return errors.New("down") })
	epoch = 1 // a reading taken earlier that arrives late
	if b.Ready() {
		t.Fatal("an older epoch reading reset the breaker")
	}
}

// Two calls run at once. One is rate limited and opens the breaker. The other,
// which began earlier, then ends: it neither closes the breaker nor changes
// its cooldown.
func TestLateOutcomeLeavesAnOpenBreakerAlone(t *testing.T) {
	t.Parallel()
	b := New(Config{FailureThreshold: 1, ResetTimeout: 3600})
	early, limited := b.Mark(), b.Mark()
	b.Record(limited, &RateLimitError{After: 3600})
	if b.Ready() {
		t.Fatal("a rate limit should open the breaker")
	}
	b.Record(early, nil)
	if b.Ready() || b.State() != StateOpen {
		t.Fatal("a call that began earlier closed the open breaker")
	}
	b.Record(early, ErrRateLimit)
	b.mu.Lock()
	after := b.rateLimitAfter
	b.mu.Unlock()
	if after != 3600 {
		t.Fatalf("a late failure changed the cooldown to %v", after)
	}
}

// A call that began before the breaker opened ends while the recovery probe is
// out. It neither closes the breaker nor reopens it: the probe decides.
func TestLateOutcomeLeavesARecoveryProbeAlone(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]error{"a late success": nil, "a late failure": errors.New("down")} {
		b := New(Config{FailureThreshold: 1, ResetTimeout: 3600})
		early := b.Mark()
		b.Record(b.Mark(), errors.New("down"))
		if b.State() != StateOpen {
			t.Fatalf("%s: the failure should open the breaker", name)
		}
		// The cooldown is over: the next call is the recovery probe.
		b.mu.Lock()
		b.lastFailure = time.Now().Add(-2 * time.Hour)
		b.mu.Unlock()
		if !b.Ready() || b.State() != StateHalfOpen {
			t.Fatalf("%s: the breaker should admit a recovery probe", name)
		}
		probe := b.Mark()
		b.Record(early, late)
		if got := b.State(); got != StateHalfOpen {
			t.Errorf("%s decided the recovery: state %v", name, got)
		}
		b.Record(probe, nil)
		if got := b.State(); got != StateClosed {
			t.Errorf("%s: the probe's success did not close the breaker: state %v", name, got)
		}
	}
}

// Admission and the mark are one step: the mark is of the cycle the call was
// admitted in, so its outcome cannot count for a later one.
func TestAdmitMarksTheCycleItAdmittedIn(t *testing.T) {
	t.Parallel()
	b := New(Config{FailureThreshold: 1, ResetTimeout: 3600})
	early, admitted := b.Admit()
	if !admitted {
		t.Fatal("a closed breaker should admit a call")
	}
	b.Record(b.Mark(), errors.New("down"))
	if _, admitted := b.Admit(); admitted {
		t.Fatal("an open breaker admitted a call")
	}
	b.mu.Lock()
	b.lastFailure = time.Now().Add(-2 * time.Hour)
	b.mu.Unlock()
	probe, admitted := b.Admit()
	if !admitted || probe == early {
		t.Fatalf("the recovery probe: admitted %v, same mark as the earlier call %v", admitted, probe == early)
	}
	b.Record(early, nil)
	if got := b.State(); got != StateHalfOpen {
		t.Errorf("the earlier call decided the recovery: state %v", got)
	}
	b.Record(probe, nil)
	if got := b.State(); got != StateClosed {
		t.Errorf("the probe's success did not close the breaker: state %v", got)
	}
}
