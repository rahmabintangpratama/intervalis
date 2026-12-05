package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Run against a fresh disposable PostgreSQL database with:
// INTERVALIS_TEST_DATABASE_URL=postgres://... go test ./internal/store -run TestPostgresClaimsAndFencing
func TestPostgresClaimsAndFencing(t *testing.T) {
	url := os.Getenv("INTERVALIS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set INTERVALIS_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootConfig, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	rootPool, err := pgxpool.NewWithConfig(ctx, rootConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer rootPool.Close()
	schema := "claim_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := rootPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = rootPool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) }()
	schemaConfig := rootConfig.Copy()
	schemaConfig.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, schemaConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := &Store{Pool: pool, MaxConcurrentTasks: 16}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	const count = 12
	s.MaxConcurrentTasks = count
	ids := make([]string, 0, count)
	for i := 0; i < count; i++ {
		a, err := s.Create(ctx, "test.invalid/task@sha256:"+fmt.Sprintf("%064x", i+1), fmt.Sprintf("synthetic-%d", i), 10)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.ID.String())
	}
	defer func() {
		for _, id := range ids {
			_, _ = s.Pool.Exec(context.Background(), `DELETE FROM execution_attempts WHERE id=$1`, id)
		}
	}()

	type result struct {
		attempt Attempt
		err     error
	}
	results := make(chan result, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			a, err := s.Claim(ctx, fmt.Sprintf("worker-%d", worker), time.Minute)
			results <- result{a, err}
		}(i)
	}
	wg.Wait()
	close(results)
	claimed := make(map[string]Attempt, count)
	noWork := 0
	for item := range results {
		if IsNoRows(item.err) {
			noWork++
			continue
		}
		if item.err != nil {
			t.Fatal(item.err)
		}
		if _, exists := claimed[item.attempt.ID.String()]; exists {
			t.Fatalf("attempt claimed more than once concurrently: %s", item.attempt.ID)
		}
		claimed[item.attempt.ID.String()] = item.attempt
	}
	if len(claimed) != count || noWork != 0 {
		t.Fatalf("configured aggregate slots: claimed=%d no_work=%d want %d/0", len(claimed), noWork, count)
	}
	for _, attempt := range claimed {
		want := resource.DefaultTaskLimits()
		if attempt.EffectiveLimits == nil || *attempt.EffectiveLimits != want {
			t.Fatalf("claim did not snapshot enforced task limits: got %#v want %#v", attempt.EffectiveLimits, want)
		}
		loaded, err := s.Get(ctx, attempt.ID)
		if err != nil || loaded.EffectiveLimits == nil || *loaded.EffectiveLimits != want {
			t.Fatalf("attempt detail lost effective limits: got %#v err=%v", loaded.EffectiveLimits, err)
		}
	}

	var original Attempt
	for _, a := range claimed {
		original = a
		break
	}
	if _, err := s.Pool.Exec(ctx, `UPDATE execution_attempts SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, original.ID); err != nil {
		t.Fatal(err)
	}
	queuedExtra, err := s.Create(ctx, "test.invalid/task@sha256:"+fmt.Sprintf("%064x", count+2), "queued-after-expiry", 10)
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, queuedExtra.ID.String())
	recovered, err := s.Claim(ctx, "recovery-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.ID == original.ID {
		t.Fatal("expired execution was automatically replayed")
	}
	exit := 0
	if err := s.Complete(ctx, original.ID, original.RunnerID, original.FencingToken, "succeeded", &exit, "stale", "", 1024); err != ErrNotOwned {
		t.Fatalf("stale owner completion returned %v, want ErrNotOwned", err)
	}
	unknownExpired, err := s.Get(ctx, original.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unknownExpired.State != "unknown" || !strings.Contains(unknownExpired.Error, "reconciliation") {
		t.Fatalf("expired outcome not preserved as unknown: %#v", unknownExpired)
	}
	usage := &resource.ObservedUsage{PeakCPUMillicores: 125, PeakMemoryBytes: 8 * resource.MiB, Samples: 3}
	if err := s.CompleteWithUsage(ctx, recovered.ID, recovered.RunnerID, recovered.FencingToken, "succeeded", &exit, "binary\x00log\xff", "", nil, usage, 1024); err != nil {
		t.Fatal(err)
	}
	completed, err := s.Get(ctx, recovered.ID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.State != "succeeded" || completed.Logs != "binary�log�" {
		t.Fatalf("completion did not persist sanitized logs: state=%s logs=%q", completed.State, completed.Logs)
	}
	if completed.ObservedUsage == nil || *completed.ObservedUsage != *usage {
		t.Fatalf("completion did not persist observed usage: %#v", completed.ObservedUsage)
	}
	if err := s.CompleteWithUsage(ctx, recovered.ID, recovered.RunnerID, recovered.FencingToken, "succeeded", &exit, "binary\x00log\xff", "", nil, usage, 1024); err != nil {
		t.Fatalf("identical completion was not idempotent: %v", err)
	}
	changedUsage := *usage
	changedUsage.Samples++
	if err := s.CompleteWithUsage(ctx, recovered.ID, recovered.RunnerID, recovered.FencingToken, "succeeded", &exit, "binary\x00log\xff", "", nil, &changedUsage, 1024); !errors.Is(err, ErrInvalidObservedUsage) {
		t.Fatalf("idempotent completion changed observed usage: %v", err)
	}

	uncertain, err := s.Create(ctx, "test.invalid/task@sha256:"+fmt.Sprintf("%064x", count+1), "uncertain", 10)
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, uncertain.ID.String())
	if _, err := s.Pool.Exec(ctx, `UPDATE execution_attempts SET state='running',runner_id='uncertain-worker',fencing_token=1,started_at=clock_timestamp(),lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, uncertain.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, "reconciler", time.Minute); err != nil && !IsNoRows(err) {
		t.Fatal(err)
	}
	unknown, err := s.Get(ctx, uncertain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unknown.State != "unknown" || unknown.ExitCode != nil {
		t.Fatalf("uncertain result was misrepresented: %#v", unknown)
	}
	var requeued bool
	if err := s.Pool.QueryRow(ctx, `SELECT state='queued' FROM execution_attempts WHERE id=$1`, uncertain.ID).Scan(&requeued); err != nil {
		t.Fatal(err)
	}
	if requeued {
		t.Fatal("unknown result was automatically queued again")
	}
	page1, err := s.List(ctx, 5, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 5 {
		t.Fatalf("first keyset page returned %d rows", len(page1))
	}
	last := page1[len(page1)-1]
	page2, err := s.List(ctx, 5, &Cursor{CreatedAt: last.CreatedAt, ID: last.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 5 {
		t.Fatalf("second keyset page returned %d rows", len(page2))
	}
	seen := make(map[string]bool, 10)
	for _, a := range page1 {
		seen[a.ID.String()] = true
	}
	for _, a := range page2 {
		if seen[a.ID.String()] {
			t.Fatalf("keyset pagination repeated row %s", a.ID)
		}
	}
}
