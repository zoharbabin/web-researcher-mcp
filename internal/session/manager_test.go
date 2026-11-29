package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newTestManager(ttl time.Duration, maxSessions int) *MemoryManager {
	dir, _ := os.MkdirTemp("", "session-test-*")
	m, _ := NewManager(Config{
		MaxSessions:        maxSessions,
		MaxStepsPerSession: 200,
		SessionTTL:         ttl,
		DataDir:            dir,
	})
	return m
}

func TestCreateAndGet(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, err := m.Create("tenant-1", "u1")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if idx.ID == "" {
		t.Fatal("expected non-empty session ID")
	}
	if idx.TenantID != "tenant-1" {
		t.Errorf("expected TenantID=tenant-1, got %s", idx.TenantID)
	}

	got, ok := m.GetIndex("tenant-1", "u1", idx.ID)
	if !ok {
		t.Fatal("GetIndex returned not-found for existing session")
	}
	if got.ID != idx.ID {
		t.Errorf("expected ID=%s, got %s", idx.ID, got.ID)
	}
}

// TestSetTotalStepsEstimatePersistsAcrossRebuild verifies #525: once set, the
// estimate survives a later AppendStep — which rebuilds the index from the
// stored session — even though that later call carries no estimate itself.
func TestSetTotalStepsEstimatePersistsAcrossRebuild(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, err := m.Create("tenant-1", "u1")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if err := m.SetTotalStepsEstimate("tenant-1", "u1", idx.ID, 5); err != nil {
		t.Fatalf("SetTotalStepsEstimate failed: %v", err)
	}

	got, ok := m.GetIndex("tenant-1", "u1", idx.ID)
	if !ok || got.TotalStepsEstimate != 5 {
		t.Fatalf("expected TotalStepsEstimate=5 immediately after set, got %+v", got)
	}

	idx2, err := m.AppendStep("tenant-1", "u1", idx.ID, ResearchStep{StepNumber: 2, Description: "step 2, no estimate"}, nil, "")
	if err != nil {
		t.Fatalf("AppendStep failed: %v", err)
	}
	if idx2.TotalStepsEstimate != 5 {
		t.Errorf("expected TotalStepsEstimate=5 to survive AppendStep's index rebuild, got %d", idx2.TotalStepsEstimate)
	}
}

// TestSessionIndexTotalStepsEstimateIsolatedPerSession proves rule 1.2 (#525,
// issue #549): TotalStepsEstimate is per-session state keyed by
// tenantID+userID+sessionID via the existing Manager, not a package-level
// cache — setting it on one (tenant,user) pair's session must never be
// visible on a different pair's session, even with the identical step
// pattern.
func TestSessionIndexTotalStepsEstimateIsolatedPerSession(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idxA, err := m.Create("tenant-A", "u1")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	idxB, err := m.Create("tenant-B", "u2")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if err := m.SetTotalStepsEstimate("tenant-A", "u1", idxA.ID, 7); err != nil {
		t.Fatalf("SetTotalStepsEstimate failed: %v", err)
	}

	gotA, ok := m.GetIndex("tenant-A", "u1", idxA.ID)
	if !ok || gotA.TotalStepsEstimate != 7 {
		t.Fatalf("expected tenant-A's session to have TotalStepsEstimate=7, got %+v", gotA)
	}

	gotB, ok := m.GetIndex("tenant-B", "u2", idxB.ID)
	if !ok {
		t.Fatalf("expected tenant-B's session to exist")
	}
	if gotB.TotalStepsEstimate != 0 {
		t.Errorf("tenant-B's session must not see tenant-A's TotalStepsEstimate, got %d", gotB.TotalStepsEstimate)
	}
}

func TestSetTotalStepsEstimateNonExistentSession(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	if err := m.SetTotalStepsEstimate("tenant-1", "u1", "nonexistent-id", 5); err == nil {
		t.Error("expected error for nonexistent session")
	}
}

func TestGetNonExistent(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	_, ok := m.GetIndex("tenant-1", "u1", "nonexistent-id")
	if ok {
		t.Error("expected not-found for nonexistent session")
	}
}

func TestTenantIsolation(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idxA, _ := m.Create("tenant-A", "u1")
	idxB, _ := m.Create("tenant-B", "u1")

	_, ok := m.GetIndex("tenant-A", "u1", idxB.ID)
	if ok {
		t.Error("tenant-A should not be able to access tenant-B's session")
	}

	_, ok = m.GetIndex("tenant-B", "u1", idxA.ID)
	if ok {
		t.Error("tenant-B should not be able to access tenant-A's session")
	}

	_, ok = m.GetIndex("tenant-A", "u1", idxA.ID)
	if !ok {
		t.Error("tenant-A should be able to access their own session")
	}
	_, ok = m.GetIndex("tenant-B", "u1", idxB.ID)
	if !ok {
		t.Error("tenant-B should be able to access their own session")
	}
}

// TestUserIsolationWithinTenant verifies sessions are user-private: a co-tenant
// user cannot read or mutate another user's session even with its ID, while the
// owner (and STDIO/anonymous) round-trips normally.
func TestUserIsolationWithinTenant(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idxAlice, _ := m.Create("tenant-1", "alice")

	// Bob, a different user in the SAME tenant, must not see Alice's session.
	if _, ok := m.GetIndex("tenant-1", "bob", idxAlice.ID); ok {
		t.Error("a co-tenant user must not read another user's session by ID")
	}
	if _, err := m.GetFull("tenant-1", "bob", idxAlice.ID); err == nil {
		t.Error("GetFull must fail for a non-owner")
	}
	if _, err := m.AppendStep("tenant-1", "bob", idxAlice.ID, ResearchStep{StepNumber: 2, Description: "x"}, nil, ""); err == nil {
		t.Error("AppendStep must fail for a non-owner")
	}

	// Alice (owner) reads her own session.
	if _, ok := m.GetIndex("tenant-1", "alice", idxAlice.ID); !ok {
		t.Error("owner must read their own session")
	}

	// Anonymous (STDIO) round-trips with the normalized empty userID.
	idxAnon, _ := m.Create("tenant-1", "")
	if _, ok := m.GetIndex("tenant-1", "", idxAnon.ID); !ok {
		t.Error("anonymous/STDIO session must round-trip")
	}
	// ...and an authenticated user can't reach the anonymous session.
	if _, ok := m.GetIndex("tenant-1", "alice", idxAnon.ID); ok {
		t.Error("authenticated user must not read the anonymous session")
	}
}

func TestAppendStep(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")

	step := ResearchStep{
		StepNumber:  1,
		Description: "Initial search for quantum computing papers",
		Reasoning:   "Starting broad to identify key themes",
		Confidence:  "medium",
		Timestamp:   time.Now().Format(time.RFC3339),
	}

	updated, err := m.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")
	if err != nil {
		t.Fatalf("AppendStep failed: %v", err)
	}
	if updated.StepCount != 1 {
		t.Errorf("expected 1 step, got %d", updated.StepCount)
	}
	if len(updated.LastSteps) != 1 {
		t.Errorf("expected 1 lastStep, got %d", len(updated.LastSteps))
	}
}

// TestAppendStepSessionNotFound verifies AppendStep returns a typed
// SessionNotFoundError (carrying the last known step) that satisfies
// errors.Is(err, ErrSessionNotFound), so clients in multi-pod deployments can
// recover deterministically (#43).
func TestAppendStepSessionNotFound(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	step := ResearchStep{StepNumber: 4, Description: "step on a missing session"}
	_, err := m.AppendStep("tenant-1", "u1", "does-not-exist", step, nil, "")
	if err == nil {
		t.Fatal("expected error for missing session")
	}
	if !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expected errors.Is(err, ErrSessionNotFound), got %v", err)
	}
	var nf *SessionNotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("expected *SessionNotFoundError, got %T", err)
	}
	if nf.LastKnownStep != 3 {
		t.Errorf("expected LastKnownStep=3 (stepNumber-1), got %d", nf.LastKnownStep)
	}
	if nf.SessionID != "does-not-exist" {
		t.Errorf("expected SessionID preserved, got %q", nf.SessionID)
	}
}

func TestAppendStepWithGap(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")

	step := ResearchStep{
		StepNumber:  1,
		Description: "Found papers but missing implementation details",
		Timestamp:   time.Now().Format(time.RFC3339),
	}
	gap := &KnowledgeGap{
		Description: "No concrete benchmarks found",
		FoundInStep: 1,
	}

	updated, err := m.AppendStep("tenant-1", "u1", idx.ID, step, gap, "")
	if err != nil {
		t.Fatalf("AppendStep failed: %v", err)
	}
	if len(updated.ActiveGaps) != 1 {
		t.Errorf("expected 1 gap, got %d", len(updated.ActiveGaps))
	}
}

func TestDelete(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")
	m.Delete("tenant-1", "u1", idx.ID)

	_, ok := m.GetIndex("tenant-1", "u1", idx.ID)
	if ok {
		t.Error("session should not exist after delete")
	}
}

func TestDeleteAll(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	m.Create("tenant-1", "u1")
	m.Create("tenant-2", "u1")
	m.Create("tenant-3", "u1")

	if m.ActiveCount() != 3 {
		t.Fatalf("expected 3 sessions, got %d", m.ActiveCount())
	}

	m.DeleteAll()

	if m.ActiveCount() != 0 {
		t.Errorf("expected 0 sessions after DeleteAll, got %d", m.ActiveCount())
	}
}

func TestTTLExpiry(t *testing.T) {
	// The test never waits for a clock. The TTL is long, so "accessible
	// immediately" cannot lose a race against expiry however loaded the machine
	// is, and expiry is forced by moving LastUsed back past the TTL. A 50ms and
	// then a 250ms TTL both made the first assertion flaky under load.
	const ttl = time.Hour
	m := newTestManager(ttl, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")

	_, ok := m.GetIndex("tenant-1", "u1", idx.ID)
	if !ok {
		t.Fatal("session should be accessible immediately after creation")
	}

	m.mu.Lock()
	m.index[sessionKey("tenant-1", "u1", idx.ID)].LastUsed = time.Now().Add(-2 * ttl)
	m.mu.Unlock()

	_, ok = m.GetIndex("tenant-1", "u1", idx.ID)
	if ok {
		t.Error("session should not be accessible after TTL expiry")
	}
}

func TestMaxSessionsEviction(t *testing.T) {
	m := newTestManager(5*time.Minute, 2)
	defer m.Close()

	idx1, _ := m.Create("tenant-1", "u1")
	time.Sleep(10 * time.Millisecond)
	_, _ = m.Create("tenant-1", "u1")

	idx3, _ := m.Create("tenant-1", "u1")

	_, ok := m.GetIndex("tenant-1", "u1", idx1.ID)
	if ok {
		t.Error("oldest session should have been evicted")
	}

	_, ok = m.GetIndex("tenant-1", "u1", idx3.ID)
	if !ok {
		t.Error("newest session should still exist")
	}
}

func TestMaxSessionsPerTenant(t *testing.T) {
	m := newTestManager(5*time.Minute, 2)
	defer m.Close()

	m.Create("tenant-A", "u1")
	m.Create("tenant-A", "u1")

	idxB, _ := m.Create("tenant-B", "u1")
	_, ok := m.GetIndex("tenant-B", "u1", idxB.ID)
	if !ok {
		t.Error("tenant-B session should exist regardless of tenant-A being at max")
	}
}

func TestActiveCount(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	if m.ActiveCount() != 0 {
		t.Errorf("expected 0, got %d", m.ActiveCount())
	}

	m.Create("tenant-1", "u1")
	m.Create("tenant-2", "u1")

	if m.ActiveCount() != 2 {
		t.Errorf("expected 2, got %d", m.ActiveCount())
	}
}

// TestActiveCountExcludesCompletedSessions proves the #622 fix: ActiveCount
// decrements when a session is marked complete, but the session itself stays
// readable (get_research_session / format_bibliography still work on it) —
// completion is a flag, not a deletion.
func TestActiveCountExcludesCompletedSessions(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx1, _ := m.Create("tenant-1", "u1")
	m.Create("tenant-1", "u1")

	if got := m.ActiveCount(); got != 2 {
		t.Fatalf("expected 2 active sessions before completion, got %d", got)
	}

	if err := m.MarkComplete("tenant-1", "u1", idx1.ID); err != nil {
		t.Fatalf("MarkComplete failed: %v", err)
	}

	if got := m.ActiveCount(); got != 1 {
		t.Errorf("expected 1 active session after completing one, got %d", got)
	}

	got, ok := m.GetIndex("tenant-1", "u1", idx1.ID)
	if !ok {
		t.Fatal("completed session should still be readable via GetIndex")
	}
	if !got.Completed {
		t.Error("index should report Completed=true after MarkComplete")
	}
}

// TestMarkCompleteNotFound proves MarkComplete surfaces ErrSessionNotFound for
// a missing session, same convention as SetResearchGoal — sequential_search
// treats this as best-effort and ignores the error.
func TestMarkCompleteNotFound(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	if err := m.MarkComplete("tenant-1", "u1", "does-not-exist"); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expected ErrSessionNotFound, got %v", err)
	}
}

func TestSessionIDsAreUnique(t *testing.T) {
	m := newTestManager(5*time.Minute, 100)
	defer m.Close()

	ids := make(map[string]bool)
	for i := 0; i < 20; i++ {
		idx, _ := m.Create("tenant-1", "u1")
		if ids[idx.ID] {
			t.Fatalf("duplicate session ID: %s", idx.ID)
		}
		ids[idx.ID] = true
	}
}

func TestGetFull(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")
	m.SetResearchGoal("tenant-1", "u1", idx.ID, "Find quantum computing benchmarks")

	step := ResearchStep{
		StepNumber:  1,
		Description: "Searched arXiv for quantum benchmarks",
		Confidence:  "high",
		Timestamp:   time.Now().Format(time.RFC3339),
	}
	m.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")

	sess, err := m.GetFull("tenant-1", "u1", idx.ID)
	if err != nil {
		t.Fatalf("GetFull failed: %v", err)
	}
	if sess.ResearchGoal != "Find quantum computing benchmarks" {
		t.Errorf("expected research goal, got %q", sess.ResearchGoal)
	}
	if len(sess.Steps) != 1 {
		t.Errorf("expected 1 step, got %d", len(sess.Steps))
	}
}

func TestGetStep(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")

	for i := 1; i <= 3; i++ {
		step := ResearchStep{
			StepNumber:  i,
			Description: "Step " + string(rune('0'+i)),
			Timestamp:   time.Now().Format(time.RFC3339),
		}
		m.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")
	}

	step, err := m.GetStep("tenant-1", "u1", idx.ID, 2)
	if err != nil {
		t.Fatalf("GetStep failed: %v", err)
	}
	if step.StepNumber != 2 {
		t.Errorf("expected step 2, got %d", step.StepNumber)
	}

	_, err = m.GetStep("tenant-1", "u1", idx.ID, 99)
	if err == nil {
		t.Error("expected error for nonexistent step")
	}
	var stepErr *StepNotFoundError
	if !errors.As(err, &stepErr) {
		t.Fatalf("expected *StepNotFoundError for an out-of-range step on a valid session, got %T: %v", err, err)
	}
	if stepErr.StepID != 99 || stepErr.StepCount != 3 {
		t.Errorf("expected StepID=99 StepCount=3, got StepID=%d StepCount=%d", stepErr.StepID, stepErr.StepCount)
	}

	// A truly missing session must still surface SessionNotFoundError, not
	// StepNotFoundError — the two failure modes stay distinguishable (#620).
	_, err = m.GetStep("tenant-1", "u1", "nonexistent-id", 1)
	var notFound *SessionNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("expected *SessionNotFoundError for a nonexistent session, got %T: %v", err, err)
	}
}

func TestMaxStepsEnforcement(t *testing.T) {
	dir, _ := os.MkdirTemp("", "session-test-*")
	m, _ := NewManager(Config{
		MaxSessions:        10,
		MaxStepsPerSession: 3,
		SessionTTL:         5 * time.Minute,
		DataDir:            dir,
	})
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")

	for i := 1; i <= 3; i++ {
		step := ResearchStep{StepNumber: i, Description: "step", Timestamp: time.Now().Format(time.RFC3339)}
		m.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")
	}

	step := ResearchStep{StepNumber: 4, Description: "one too many", Timestamp: time.Now().Format(time.RFC3339)}
	result, err := m.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if result.Warning != "session_limit_reached" {
		t.Errorf("expected warning, got %q", result.Warning)
	}
	if result.StepCount != 3 {
		t.Errorf("step count should remain 3, got %d", result.StepCount)
	}
}

func TestDiskPersistence(t *testing.T) {
	dir, _ := os.MkdirTemp("", "session-test-*")

	// Create a session and close manager
	m1, _ := NewManager(Config{
		MaxSessions: 10,
		SessionTTL:  5 * time.Minute,
		DataDir:     dir,
	})
	idx, _ := m1.Create("tenant-1", "u1")
	m1.SetResearchGoal("tenant-1", "u1", idx.ID, "test persistence")
	step := ResearchStep{StepNumber: 1, Description: "persisted step", Timestamp: time.Now().Format(time.RFC3339)}
	m1.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")
	m1.Close()

	// Create new manager from same dir — should rebuild from disk
	m2, _ := NewManager(Config{
		MaxSessions: 10,
		SessionTTL:  5 * time.Minute,
		DataDir:     dir,
	})
	defer m2.Close()

	got, ok := m2.GetIndex("tenant-1", "u1", idx.ID)
	if !ok {
		t.Fatal("session should survive manager restart")
	}
	if got.StepCount != 1 {
		t.Errorf("expected 1 step after rebuild, got %d", got.StepCount)
	}
	if got.ResearchGoal != "test persistence" {
		t.Errorf("expected research goal after rebuild, got %q", got.ResearchGoal)
	}
}

func TestDiskPersistenceWithEncryption(t *testing.T) {
	dir, _ := os.MkdirTemp("", "session-test-*")
	key := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	m1, _ := NewManager(Config{
		MaxSessions:   10,
		SessionTTL:    5 * time.Minute,
		DataDir:       dir,
		EncryptionKey: key,
	})
	idx, _ := m1.Create("tenant-1", "u1")
	step := ResearchStep{StepNumber: 1, Description: "encrypted step", Timestamp: time.Now().Format(time.RFC3339)}
	m1.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")
	m1.Close()

	m2, _ := NewManager(Config{
		MaxSessions:   10,
		SessionTTL:    5 * time.Minute,
		DataDir:       dir,
		EncryptionKey: key,
	})
	defer m2.Close()

	got, ok := m2.GetIndex("tenant-1", "u1", idx.ID)
	if !ok {
		t.Fatal("encrypted session should survive restart")
	}
	if got.StepCount != 1 {
		t.Errorf("expected 1 step, got %d", got.StepCount)
	}
}

func TestResearchGoal(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")
	m.SetResearchGoal("tenant-1", "u1", idx.ID, "Understand LLM context management")

	got, _ := m.GetIndex("tenant-1", "u1", idx.ID)
	if got.ResearchGoal != "Understand LLM context management" {
		t.Errorf("expected research goal, got %q", got.ResearchGoal)
	}
}

func TestSummaryGeneration(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")
	m.SetResearchGoal("tenant-1", "u1", idx.ID, "Find best practices")

	step := ResearchStep{StepNumber: 1, Description: "Searched for patterns", Timestamp: time.Now().Format(time.RFC3339)}
	updated, _ := m.AppendStep("tenant-1", "u1", idx.ID, step, nil, "")

	if updated.Summary == "" {
		t.Error("expected auto-generated summary")
	}
}

func TestCustomSummary(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")

	step := ResearchStep{StepNumber: 1, Description: "First step", Timestamp: time.Now().Format(time.RFC3339)}
	updated, _ := m.AppendStep("tenant-1", "u1", idx.ID, step, nil, "Custom summary provided by LLM")

	if updated.Summary != "Custom summary provided by LLM" {
		t.Errorf("expected custom summary, got %q", updated.Summary)
	}
}

// TestAddSources verifies AddSources appends new sources and dedupes by URL
// against both the existing set and duplicates within the same call.
func TestAddSources(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	idx, _ := m.Create("tenant-1", "u1")

	if err := m.AddSources("tenant-1", "u1", idx.ID, []ResearchSource{
		{URL: "https://a.example", Title: "A"},
		{URL: "https://b.example", Title: "B"},
	}); err != nil {
		t.Fatalf("AddSources: %v", err)
	}

	// Second call: one duplicate URL (must not double up), one new URL.
	if err := m.AddSources("tenant-1", "u1", idx.ID, []ResearchSource{
		{URL: "https://a.example", Title: "A-dup"},
		{URL: "https://c.example", Title: "C"},
	}); err != nil {
		t.Fatalf("AddSources (2nd call): %v", err)
	}

	full, err := m.GetFull("tenant-1", "u1", idx.ID)
	if err != nil {
		t.Fatalf("GetFull: %v", err)
	}
	if len(full.Sources) != 3 {
		t.Fatalf("expected 3 deduped sources, got %d: %+v", len(full.Sources), full.Sources)
	}
	seen := make(map[string]bool)
	for _, s := range full.Sources {
		seen[s.URL] = true
	}
	for _, want := range []string{"https://a.example", "https://b.example", "https://c.example"} {
		if !seen[want] {
			t.Errorf("missing expected source URL %q", want)
		}
	}
}

// TestAddSourcesNotFound verifies AddSources surfaces ErrSessionNotFound for
// an unknown session rather than silently no-op-ing.
func TestAddSourcesNotFound(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	err := m.AddSources("tenant-1", "u1", "nonexistent-id", []ResearchSource{{URL: "https://a.example"}})
	if !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expected ErrSessionNotFound, got %v", err)
	}
}

// TestRebuildIndexRemovesCorruptFile verifies that on manager startup,
// rebuildIndex removes a session file it cannot decrypt/unmarshal instead of
// leaving it to poison every future rebuild.
func TestRebuildIndexRemovesCorruptFile(t *testing.T) {
	dir, err := os.MkdirTemp("", "session-test-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}

	m, err := NewManager(Config{MaxSessions: 10, SessionTTL: time.Hour, DataDir: dir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	idx, _ := m.Create("tenant-1", "u1")
	fp := m.store.filePath(sessionKey("tenant-1", "u1", idx.ID))
	m.Close()

	// Corrupt the persisted file in place (valid 8-byte expiry header,
	// garbage ciphertext after it) so loadFile fails during rebuild.
	if err := os.WriteFile(fp, []byte{0, 0, 0, 0, 0, 0, 0, 0, 0xFF, 0xFF, 0xFF}, 0600); err != nil {
		t.Fatalf("corrupt file: %v", err)
	}

	m2, err := NewManager(Config{MaxSessions: 10, SessionTTL: time.Hour, DataDir: dir})
	if err != nil {
		t.Fatalf("NewManager (rebuild): %v", err)
	}
	defer m2.Close()

	if _, ok := m2.GetIndex("tenant-1", "u1", idx.ID); ok {
		t.Error("corrupt session should not survive rebuild")
	}
	if _, err := os.Stat(fp); !os.IsNotExist(err) {
		t.Errorf("corrupt session file should be removed by rebuild, stat err=%v", err)
	}
}

// TestRebuildIndexRemovesHashMismatch verifies that a session file whose
// filename hash no longer matches sessionKey(sess.TenantID, ...) — e.g. it was
// copied/renamed onto another key's slot — is removed during rebuild rather
// than indexed under the wrong key.
func TestRebuildIndexRemovesHashMismatch(t *testing.T) {
	dir, err := os.MkdirTemp("", "session-test-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}

	m, err := NewManager(Config{MaxSessions: 10, SessionTTL: time.Hour, DataDir: dir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	idx, _ := m.Create("tenant-1", "u1")
	origFP := m.store.filePath(sessionKey("tenant-1", "u1", idx.ID))
	// Move the real file under a filename hash that doesn't match its
	// serialized (tenant, user, id) — simulating on-disk tampering/corruption.
	mismatchFP := filepath.Join(dir, fileHash("tenant-1:u1:wrong-id")+".session")
	m.Close()

	data, err := os.ReadFile(origFP)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := os.WriteFile(mismatchFP, data, 0600); err != nil {
		t.Fatalf("write mismatch: %v", err)
	}
	if err := os.Remove(origFP); err != nil {
		t.Fatalf("remove orig: %v", err)
	}

	m2, err := NewManager(Config{MaxSessions: 10, SessionTTL: time.Hour, DataDir: dir})
	if err != nil {
		t.Fatalf("NewManager (rebuild): %v", err)
	}
	defer m2.Close()

	if m2.ActiveCount() != 0 {
		t.Errorf("expected hash-mismatched session to be dropped, ActiveCount=%d", m2.ActiveCount())
	}
	if _, err := os.Stat(mismatchFP); !os.IsNotExist(err) {
		t.Errorf("hash-mismatched file should be removed by rebuild, stat err=%v", err)
	}
}

// A fresh session has no gaps, sources or steps. Every slice on the index must
// marshal as `[]`, never `null`: tool OutputSchemas declare them as arrays and
// MCP clients reject the call otherwise.
func TestSessionIndexEmptySlicesAreNotNil(t *testing.T) {
	m := newTestManager(5*time.Minute, 10)
	defer m.Close()

	created, err := m.Create("tenant-A", "u1")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	idx, ok := m.GetIndex("tenant-A", "u1", created.ID)
	if !ok {
		t.Fatal("expected session index")
	}
	b, err := json.Marshal(idx)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"stepIndex", "lastSteps", "activeGaps", "sources"} {
		if arr, isArr := got[key].([]any); !isArr || len(arr) != 0 {
			t.Errorf("%s = %v, want empty array", key, got[key])
		}
	}
}
