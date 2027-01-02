package circuit

import (
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"time"
)

var ErrCircuitOpen = errors.New("circuit breaker open")

// ErrRateLimit is the sentinel a provider wraps its 429 error with so the
// circuit breaker opens immediately on the first rate-limit, without waiting
// for FailureThreshold generic failures to accumulate.
var ErrRateLimit = errors.New("rate limited")

// RateLimitError wraps ErrRateLimit with the provider's own advertised
// retry-after duration (parsed from a 429 response's body/headers). A
// provider that knows how long the upstream asked it to wait wraps its error
// with this instead of the bare ErrRateLimit sentinel, so onFailure can open
// the breaker for at least that long rather than always falling back to the
// configured ResetTimeout — a fixed cadence shorter than the provider's own
// window retries into a still-rate-limited API and never recovers (#666).
// errors.Is still matches ErrRateLimit through Unwrap, so providers that keep
// wrapping the bare sentinel are unaffected.
type RateLimitError struct {
	After time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("rate limited, retry after %s", e.After)
}

func (e *RateLimitError) Unwrap() error { return ErrRateLimit }

// ErrNonTripping is the sentinel a provider wraps an error with when it must
// never count toward the breaker's failure threshold at all — e.g. a 402
// payment-required response (credits exhausted), which is a billing/quota
// state, not a service-health signal. Execute still returns the original error
// to the caller; only the breaker's internal accounting ignores it.
var ErrNonTripping = errors.New("non-tripping error")

type State int

const (
	StateClosed State = iota
	StateOpen
	StateHalfOpen
)

type Config struct {
	FailureThreshold int
	ResetTimeout     int // seconds
	HalfOpenAttempts int
	// Name identifies the provider this breaker guards (e.g. "searchapi"). When
	// set, Execute wraps ErrCircuitOpen with it so callers can still recover the
	// provider via extractProviderName() on the open-circuit path, not just on a
	// live request failure (#742 E2E finding: an open breaker otherwise surfaces
	// as "Rate limited (). Wait 60 seconds..." with the provider name silently
	// dropped from both the message and the structured JSON error).
	Name string
	// Epoch, when set, counts changes to the world outside the provider, such as
	// the machine's network settings. A change forgets earlier failures.
	Epoch func() uint64
}

type Breaker struct {
	mu               sync.Mutex
	state            State
	failures         int
	lastFailure      time.Time
	resetJitter      time.Duration
	rateLimitAfter   time.Duration // provider-advertised cooldown from a RateLimitError; 0 when none was given
	halfOpenAttempts int
	config           Config
	name             string
	epoch            uint64
	epochSeen        bool
	opened           uint64 // how many times the breaker has opened
}

// Mark is where a call starts: the epoch, and how many times the breaker had
// opened by then.
type Mark struct{ epoch, opened uint64 }

// WithName returns a copy of cfg with Name set — used at each provider's
// construction site (e.g. circuit.New(deps.Circuit.WithName(name))) so a
// single shared base Config can still produce a per-provider-named breaker.
func (c Config) WithName(name string) Config {
	c.Name = name
	return c
}

func New(cfg Config) *Breaker {
	if cfg.FailureThreshold <= 0 {
		cfg.FailureThreshold = 5
	}
	if cfg.ResetTimeout <= 0 {
		cfg.ResetTimeout = 60
	}
	if cfg.HalfOpenAttempts <= 0 {
		cfg.HalfOpenAttempts = 1
	}
	// Epoch is first read on use: at startup it may still be reading the
	// machine's network settings.
	return &Breaker{config: cfg, name: cfg.Name}
}

func (b *Breaker) Execute(fn func() error) error {
	mark, admitted := b.Admit()
	if !admitted {
		if b.name != "" {
			return fmt.Errorf("%s: %w", b.name, ErrCircuitOpen)
		}
		return ErrCircuitOpen
	}
	err := fn()
	b.Record(mark, err)
	return err
}

// Mark is where a call starts. Take it before the call and give it to Record
// with the outcome. A caller that also asks whether the call may start uses
// Admit, which does both at once.
func (b *Breaker) Mark() Mark {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Mark{b.epoch, b.opened}
}

// Admit reports whether a call may start, as Ready does, and where it starts.
// Both are read in one step: a call admitted just before the breaker opens
// must not get the mark of the cycle that follows.
func (b *Breaker) Admit() (Mark, bool) {
	if b.config.Epoch != nil {
		// Read outside the lock: it may take a moment.
		b.moveTo(b.config.Epoch())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return Mark{b.epoch, b.opened}, b.allowLocked()
}

// Record counts the outcome of a call that began at mark. An outcome from
// before the latest epoch change is dropped: it says nothing about the world
// as it is now. So is one from before the breaker last opened: a call that
// began earlier must not close it, move its cooldown, or decide the recovery
// probe that follows.
func (b *Breaker) Record(mark Mark, err error) {
	if b.config.Epoch != nil {
		// Read outside the lock: it may take a moment.
		b.moveTo(b.config.Epoch())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if mark.epoch != b.epoch || mark.opened != b.opened || b.state == StateOpen {
		return
	}
	if err != nil {
		b.onFailure(err)
		return
	}
	b.onSuccess()
}

// Ready reports whether the breaker currently permits a request: always true
// when Closed; true when Open only past ResetTimeout+jitter (performing the
// Open->HalfOpen transition as a side effect, same as Execute's own
// pre-check); true when HalfOpen only while probe attempts remain. Callers
// that must decide whether to even attempt a provider without immediately
// wrapping the call in Execute — e.g. a fallback router skipping to the next
// provider in priority order — need this, not the passive State(), which
// never performs the timeout-elapsed transition on its own and would leave a
// tripped breaker permanently Open once nothing ever calls Execute on it
// again (#469).
func (b *Breaker) Ready() bool {
	_, admitted := b.Admit()
	return admitted
}

// allowLocked is the admission decision. An epoch that has moved on has
// already closed the breaker (moveTo). Callers hold b.mu.
func (b *Breaker) allowLocked() bool {
	switch b.state {
	case StateClosed:
		return true
	case StateOpen:
		timeout := time.Duration(b.config.ResetTimeout) * time.Second
		if b.rateLimitAfter > timeout {
			timeout = b.rateLimitAfter
		}
		if time.Since(b.lastFailure) > timeout+b.resetJitter {
			b.state = StateHalfOpen
			b.halfOpenAttempts = 0
			b.rateLimitAfter = 0
			return true
		}
		return false
	case StateHalfOpen:
		return b.halfOpenAttempts < b.config.HalfOpenAttempts
	}
	return false
}

// moveTo closes the breaker when the epoch has moved on. An older reading that
// arrives late is ignored: the epoch never goes back.
func (b *Breaker) moveTo(epoch uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.epochSeen {
		b.epoch, b.epochSeen = epoch, true
		return false
	}
	if epoch <= b.epoch {
		return false
	}
	b.epoch = epoch
	b.onSuccess()
	return true
}

func (b *Breaker) onSuccess() {
	b.state = StateClosed
	b.failures = 0
	b.halfOpenAttempts = 0
	b.resetJitter = 0
	b.rateLimitAfter = 0
}

// onFailure records a failure and updates the circuit state. A wrapped
// ErrRateLimit opens the circuit immediately, bypassing FailureThreshold — a
// 429 is an unambiguous saturation signal, unlike a generic transient error. A
// wrapped ErrNonTripping is recorded as a failure timestamp but never
// increments the counter or changes state — it is not a service-health signal.
func (b *Breaker) onFailure(err error) {
	b.lastFailure = time.Now()

	if errors.Is(err, ErrNonTripping) {
		return
	}

	if errors.Is(err, ErrRateLimit) {
		b.open()
		var rle *RateLimitError
		if errors.As(err, &rle) {
			b.rateLimitAfter = rle.After
		} else {
			b.rateLimitAfter = 0
		}
		return
	}

	b.failures++
	switch b.state {
	case StateClosed:
		if b.failures >= b.config.FailureThreshold {
			b.open()
		}
	case StateHalfOpen:
		b.open()
		b.halfOpenAttempts++
	}
}

// open opens the breaker. Calls that began before this no longer count.
func (b *Breaker) open() {
	b.state = StateOpen
	b.opened++
	b.resetJitter = b.newResetJitter()
}

// newResetJitter returns a random duration in [0, ResetTimeout/5) — up to 20%
// of the configured reset timeout — added to the half-open eligibility check.
// Without it, every breaker tripped by the same outage becomes eligible to
// probe the recovering provider at the exact same instant, producing a
// synchronized retry thundering-herd (#471).
func (b *Breaker) newResetJitter() time.Duration {
	maxJitter := time.Duration(b.config.ResetTimeout) * time.Second / 5
	if maxJitter <= 0 {
		return 0
	}
	return time.Duration(rand.Int63n(int64(maxJitter))) // #nosec G404 -- jitter for retry timing, not security-sensitive
}

func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

func (b *Breaker) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = StateClosed
	b.failures = 0
	b.resetJitter = 0
	b.rateLimitAfter = 0
}
