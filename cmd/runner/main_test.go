package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/store"
)

func TestTaskEnvelopeBoundsAndRequiresJSONObject(t *testing.T) {
	encoded, err := marshalTaskEnvelope("print('ok')", json.RawMessage(`{"count":3}`))
	if err != nil {
		t.Fatal(err)
	}
	var envelope taskExecutionEnvelope
	if err := json.Unmarshal(encoded, &envelope); err != nil || envelope.Source != "print('ok')" || string(envelope.Input) != `{"count":3}` {
		t.Fatalf("unexpected task envelope: %#v err=%v", envelope, err)
	}
	for _, input := range []json.RawMessage{json.RawMessage(`[]`), json.RawMessage(`null`), json.RawMessage(`{"bad":`)} {
		if _, err := marshalTaskEnvelope("source", input); err == nil {
			t.Fatalf("accepted non-object or malformed input %q", input)
		}
	}
	if _, err := marshalTaskEnvelope("source", json.RawMessage(`{"x":"`+strings.Repeat("a", maxTaskInputSnapshot)+`"}`)); err == nil {
		t.Fatal("accepted oversized input snapshot")
	}
}

func TestOutputMarkerIsStrippedAndSchemaValidated(t *testing.T) {
	payload := base64.StdEncoding.EncodeToString([]byte(`{"count":2,"label":"ok"}`))
	logs, outputs, err := extractTaskOutputs("task log"+taskOutputMarker+payload+"\n", json.RawMessage(`{"count":{"type":"integer"},"label":{"type":"string"}}`), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if logs != "task log" || string(outputs) != `{"count":2,"label":"ok"}` {
		t.Fatalf("logs=%q outputs=%s", logs, outputs)
	}
	if strings.Contains(logs, payload) || strings.Contains(logs, taskOutputMarker) {
		t.Fatalf("output envelope leaked into logs: %q", logs)
	}
	for _, invalid := range []struct {
		data   string
		schema string
	}{
		{`{"count":"2"}`, `{"count":{"type":"integer"}}`},
		{`{"undeclared":true}`, `{}`},
		{`[]`, `{}`},
		{strings.Repeat("x", maxTaskOutputSnapshot+1), `{}`},
	} {
		encoded := base64.StdEncoding.EncodeToString([]byte(invalid.data))
		if _, _, err := extractTaskOutputs("safe log"+taskOutputMarker+encoded+"\n", json.RawMessage(invalid.schema), 1024); err == nil {
			t.Fatalf("accepted invalid output %q with schema %s", invalid.data, invalid.schema)
		}
	}
}

func TestRuntimeWrappersUseOnlyBoundedTmpfsPaths(t *testing.T) {
	for _, runtime := range []string{"python", "node"} {
		entrypoint, wrapper, err := runtimeWrapper(runtime)
		if err != nil || len(wrapper) != 2 {
			t.Fatalf("runtimeWrapper(%q) = %q %v, %v", runtime, entrypoint, wrapper, err)
		}
		joined := strings.Join(wrapper, " ")
		if !strings.Contains(joined, "INTERVALIS_INPUT_FILE") || !strings.Contains(joined, "INTERVALIS_OUTPUT_FILE") || !strings.Contains(joined, taskOutputMarker[1:]) {
			t.Fatalf("runtime %q wrapper lacks structured input/output protocol: %s", runtime, joined)
		}
	}
	if taskInputFilePath != "/tmp/intervalis-input.json" || taskOutputFilePath != "/tmp/intervalis-output.json" {
		t.Fatal("structured input/output paths must remain inside the bounded task tmpfs")
	}
}

func TestTaskWrappersOCI(t *testing.T) {
	if os.Getenv("INTERVALIS_TEST_OCI") != "true" {
		t.Skip("set INTERVALIS_TEST_OCI=true to exercise task wrappers in disposable OCI containers")
	}
	cases := []struct {
		runtime string
		image   string
		source  string
	}{
		{"python", "python:3.12-alpine", "import json,os\ni=json.load(open(os.environ['INTERVALIS_INPUT_FILE']))\nprint('input',i['value'])\nprint('x'*100000)\njson.dump({'result':i['value']+1},open(os.environ['INTERVALIS_OUTPUT_FILE'],'w'))"},
		{"node", "node:22-alpine", "const fs=require('fs'),i=JSON.parse(fs.readFileSync(process.env.INTERVALIS_INPUT_FILE));console.log('input',i.value);console.log('x'.repeat(100000));fs.writeFileSync(process.env.INTERVALIS_OUTPUT_FILE,JSON.stringify({result:i.value+1}))"},
	}
	for _, tc := range cases {
		t.Run(tc.runtime, func(t *testing.T) {
			entrypoint, wrapper, err := runtimeWrapper(tc.runtime)
			if err != nil {
				t.Fatal(err)
			}
			envelope, err := marshalTaskEnvelope(tc.source, json.RawMessage(`{"value":41}`))
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"run", "--rm", "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--pids-limit=16", "--memory=64m", "--memory-swap=64m", "--cpus=0.25", "--user=65532:65532", "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=16m", "--env", "INTERVALIS_INPUT_FILE=" + taskInputFilePath, "--env", "INTERVALIS_OUTPUT_FILE=" + taskOutputFilePath, "--env", "INTERVALIS_TASK_LOG_LIMIT=16", "--interactive", "--entrypoint=" + entrypoint, tc.image}
			args = append(args, wrapper...)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "docker", args...)
			cmd.Stdin = strings.NewReader(string(envelope))
			captured, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("disposable OCI execution failed: %v: %s", err, strings.TrimSpace(string(captured)))
			}
			logs, outputs, err := extractTaskOutputs(string(captured), json.RawMessage(`{"result":{"type":"integer"}}`), 65536)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(logs, "input 41") || !strings.Contains(logs, "output truncated") || len(logs) > 48 || string(outputs) != `{"result":42}` {
				t.Fatalf("logs=%q outputs=%s", logs, outputs)
			}
		})
	}
}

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

func TestHeartbeatCancellationSignalStopsTaskContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Intervalis-Cancel", "true")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerID: "runner-test", RunnerToken: "runner-token"}, client: srv.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lost := make(chan error, 1)
	cancelled := make(chan struct{}, 1)
	go r.monitorHeartbeat(ctx, cancel, store.Attempt{ID: uuid.New(), FencingToken: 1}, lost, 5*time.Millisecond, 50*time.Millisecond, 2, 100*time.Millisecond, cancelled)
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("runner did not receive the cancellation signal")
	}
	if ctx.Err() == nil {
		t.Fatal("cancellation signal did not stop the task context")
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

func TestAdmissionReportIsSentOnChangeAndPeriodically(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/resource-status" {
			t.Errorf("unexpected report request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("missing Runner authorization")
		}
		var payload struct {
			Profile    string `json:"profile"`
			Telemetry  string `json:"telemetry"`
			WaitReason string `json:"wait_reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode report: %v", err)
		}
		if payload.Profile != "development" || payload.Telemetry != "degraded" || payload.WaitReason != "host_memory_pressure" {
			t.Errorf("unexpected report payload: %+v", payload)
		}
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	r := &runner{
		cfg:    config.Config{RunnerAddr: srv.URL, RunnerID: "runner-test", RunnerToken: "token", ResourceProfile: "development"},
		client: srv.Client(), logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	decision := resource.Decision{Telemetry: resource.TelemetryDegraded, EffectiveMemoryFreeBytes: 256 * resource.MiB, EffectiveCPUCores: 2}
	r.reportAdmission(context.Background(), decision, resource.WaitMemoryPressure)
	r.reportAdmission(context.Background(), decision, resource.WaitMemoryPressure)
	if requests.Load() != 1 {
		t.Fatalf("unchanged report sent %d times, want 1", requests.Load())
	}
	r.lastReportAt = time.Now().Add(-31 * time.Second)
	r.reportAdmission(context.Background(), decision, resource.WaitMemoryPressure)
	if requests.Load() != 2 {
		t.Fatalf("periodic refresh was not sent, requests=%d", requests.Load())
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

func TestRuntimeAdmissionRequiresEnforcedLimitsAndMatchingDaemonCapacity(t *testing.T) {
	valid := `{"OSType":"linux","CgroupVersion":"2","NCPU":4,"MemTotal":4294967296,"MemoryLimit":true,"SwapLimit":true,"CpuCfsQuota":true,"PidsLimit":true}`
	for name, output := range map[string]string{
		"supported":             valid,
		"missing memory limit":  strings.Replace(valid, `"MemoryLimit":true`, `"MemoryLimit":false`, 1),
		"missing swap limit":    strings.Replace(valid, `"SwapLimit":true`, `"SwapLimit":false`, 1),
		"missing CPU quota":     strings.Replace(valid, `"CpuCfsQuota":true`, `"CpuCfsQuota":false`, 1),
		"missing PID limit":     strings.Replace(valid, `"PidsLimit":true`, `"PidsLimit":false`, 1),
		"different VM capacity": strings.Replace(valid, `"NCPU":4`, `"NCPU":8`, 1),
		"different VM memory":   strings.Replace(valid, `"MemTotal":4294967296`, `"MemTotal":8589934592`, 1),
		"wrong OS":              strings.Replace(valid, `"OSType":"linux"`, `"OSType":"windows"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			docker := filepath.Join(dir, "docker")
			script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = info ] || exit 1\nprintf '%%s\\n' %q\n", output)
			if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			r := &runner{}
			err := r.verifyRuntime(context.Background(), admissionTestSnapshot())
			if name == "supported" && err != nil {
				t.Fatalf("expected verified limits: %v", err)
			}
			if name != "supported" && err == nil {
				t.Fatal("unverified runtime was accepted")
			}
		})
	}
}

func admissionTestSnapshot() resource.Snapshot {
	return resource.Snapshot{
		ObservedAt: time.Now(), HostMemoryTotalBytes: 4 * 1024 * resource.MiB,
		HostMemoryAvailableBytes: 3 * 1024 * resource.MiB, EffectiveMemoryFreeBytes: 3 * 1024 * resource.MiB,
		HostCPUCores: 4, EffectiveCPUCores: 4, HostLoadPerCPU: 0.1,
		HostPressure: resource.PressureSet{
			Memory: resource.Pressure{Available: true},
			CPU:    resource.Pressure{Available: true},
			IO:     resource.Pressure{Available: true},
		},
	}
}
