package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/store"
)

func TestHeartbeatRejectsOwnershipImmediately(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerID: "runner-test", RunnerToken: "bad"}, client: srv.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lost := make(chan error, 1)
	go r.monitorHeartbeat(ctx, cancel, store.Attempt{ID: uuid.New(), FencingToken: 1}, lost, 5*time.Millisecond, 50*time.Millisecond, 2, 100*time.Millisecond)
	select {
	case err := <-lost:
		if err == nil {
			t.Fatal("expected ownership error")
		}
	case <-time.After(time.Second):
		t.Fatal("401 did not stop execution")
	}
	if ctx.Err() == nil {
		t.Fatal("heartbeat rejection did not cancel task context")
	}
}

func TestCompletionPersistsAfterRunnerShutdownCancellation(t *testing.T) {
	var received atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/attempts/00000000-0000-0000-0000-000000000001/complete" {
			t.Errorf("unexpected completion request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer runner-token" {
			t.Errorf("authorization=%q", got)
		}
		received.Store(true)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	parent, cancelParent := context.WithCancel(context.Background())
	cancelParent()
	ctx, cancel := completionContext(parent)
	defer cancel()
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerID: "runner-test", RunnerToken: "runner-token"}, client: srv.Client()}
	if err := r.complete(ctx, store.Attempt{ID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), FencingToken: 7}, completion{
		RunnerID: "runner-test", FencingToken: 7, State: "failed", Logs: "captured before shutdown", Error: "runner stopped execution",
	}); err != nil {
		t.Fatalf("persist completion with canceled parent: %v", err)
	}
	if !received.Load() {
		t.Fatal("Core did not receive completion after shutdown cancellation")
	}
}

func TestRuntimeEntrypointsAreExplicitlyAllowlisted(t *testing.T) {
	for runtime, want := range map[string]string{"python": "python", "node": "node"} {
		got, err := runtimeEntrypoint(runtime)
		if err != nil || got != want {
			t.Fatalf("runtimeEntrypoint(%q) = %q, %v; want %q", runtime, got, err, want)
		}
	}
	if entrypoint, err := runtimeEntrypoint("node;rm -rf /"); err == nil || entrypoint != "" {
		t.Fatalf("unrecognized runtime produced entrypoint %q, error %v", entrypoint, err)
	}
}

func TestPollDoesNotClaimWhenCoreExecutionIsDisabled(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	var claims atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/status" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"execution_enabled":false}`))
			return
		}
		if r.URL.Path == "/internal/v1/claim" {
			claims.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerToken: "runner", PollInterval: time.Millisecond}, client: srv.Client(), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := r.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if claims.Load() != 0 {
		t.Fatalf("Runner claimed %d tasks while Core execution was disabled", claims.Load())
	}
	if r.waitReason != "execution_disabled" {
		t.Fatalf("wait reason=%q", r.waitReason)
	}
}

func TestHeartbeatBoundsTransientFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerID: "runner-test", RunnerToken: "token"}, client: srv.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lost := make(chan error, 1)
	go r.monitorHeartbeat(ctx, cancel, store.Attempt{ID: uuid.New(), FencingToken: 1}, lost, 5*time.Millisecond, 50*time.Millisecond, 2, 100*time.Millisecond)
	select {
	case err := <-lost:
		if err == nil {
			t.Fatal("expected heartbeat failure")
		}
	case <-time.After(time.Second):
		t.Fatal("repeated 503 responses did not stop execution")
	}
	if ctx.Err() == nil {
		t.Fatal("transient failure bound did not cancel task context")
	}
}

func TestHeartbeatBoundsNetworkFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerID: "runner-test", RunnerToken: "token"}, client: srv.Client()}
	srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lost := make(chan error, 1)
	go r.monitorHeartbeat(ctx, cancel, store.Attempt{ID: uuid.New(), FencingToken: 1}, lost, 5*time.Millisecond, 20*time.Millisecond, 2, 100*time.Millisecond)
	select {
	case err := <-lost:
		if err == nil {
			t.Fatal("expected network failure")
		}
	case <-time.After(time.Second):
		t.Fatal("network failures did not stop execution")
	}
	if ctx.Err() == nil {
		t.Fatal("network failure bound did not cancel task context")
	}
}

func TestHeartbeatToleratesTransientFailureThenAcknowledges(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerID: "runner-test", RunnerToken: "token"}, client: srv.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	lost := make(chan error, 1)
	go r.monitorHeartbeat(ctx, cancel, store.Attempt{ID: uuid.New(), FencingToken: 1}, lost, 5*time.Millisecond, 50*time.Millisecond, 2, 100*time.Millisecond)
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-lost:
		t.Fatalf("heartbeat failed despite successful acknowledgement: %v", err)
	default:
	}
	if calls.Load() < 2 {
		t.Fatalf("expected retry after transient response, got %d calls", calls.Load())
	}
}

func TestStopAndVerifyRequiresConfirmedTermination(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "inspect-count")
	docker := filepath.Join(dir, "docker")
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
  stop|kill) exit 0 ;;
  inspect) n=0; [ -f %q ] && n=$(cat %q); n=$((n+1)); echo $n > %q; if [ "$n" -eq 1 ]; then echo true; else echo false; fi ;;
  *) exit 1 ;;
esac
`, state, state, state)
	if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	r := &runner{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := r.stopAndVerify(ctx, "intervalis-test-1"); err != nil {
		t.Fatalf("stopped container was not accepted: %v", err)
	}
}

func TestStopAndVerifyFailsClosedWhenEngineCannotInspect(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\nif [ \"$1\" = inspect ]; then echo 'permission denied' >&2; exit 1; fi\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	r := &runner{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := r.stopAndVerify(ctx, "intervalis-test-1"); err == nil {
		t.Fatal("unverifiable container termination was accepted")
	}
}

func TestTaskReservationsReadDockerSiblingLimitsAndHoldAdmission(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nif [ \"$1\" = ps ]; then echo container-id; exit 0; fi\nif [ \"$1\" = inspect ]; then echo 'true|134217728|100000000|10000|100000'; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	r := &runner{}
	reservations, err := r.taskReservations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if reservations.ActiveTasks != 1 || reservations.MemoryLimitBytes != 128*resource.MiB || reservations.CPUQuotaCores != 0.1 {
		t.Fatalf("unexpected task reservations: %+v", reservations)
	}
	policy := resource.DefaultPolicy()
	snapshot := admissionTestSnapshot()
	decision := resource.Decide(snapshot, policy.DefaultRequest(), reservations, policy)
	if decision.Admitted || decision.Reason != resource.WaitConcurrency {
		t.Fatalf("active sibling task should hold capacity: %+v", decision)
	}
}

func TestTaskReservationsFailClosedWhenLimitIsUnknown(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\nif [ \"$1\" = ps ]; then echo container-id; exit 0; fi\nif [ \"$1\" = inspect ]; then echo 'true|0|100000000|10000|100000'; exit 0; fi\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	r := &runner{}
	if _, err := r.taskReservations(context.Background()); err == nil {
		t.Fatal("unlimited-memory container was counted as a safe reservation")
	}
}

func admissionTestSnapshot() resource.Snapshot {
	return resource.Snapshot{HostMemoryTotalBytes: 4 * 1024 * resource.MiB, HostMemoryAvailableBytes: 3 * 1024 * resource.MiB, EffectiveMemoryFreeBytes: 3 * 1024 * resource.MiB, HostCPUCores: 4, EffectiveCPUCores: 4, HostLoadPerCPU: 0.1, HostPressure: resource.PressureSet{Memory: resource.Pressure{Available: true}, CPU: resource.Pressure{Available: true}, IO: resource.Pressure{Available: true}}}
}
