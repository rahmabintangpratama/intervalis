package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/store"
)

type runner struct {
	cfg                    config.Config
	client                 *http.Client
	logger                 *slog.Logger
	waitReason             string
	lastTelemetry          resource.TelemetryState
	lastWaitReason         resource.WaitReason
	lastReportAt           time.Time
	lastReportedTelemetry  resource.TelemetryState
	lastReportedWaitReason resource.WaitReason
	lastReconcile          time.Time
	runtimeCheckedAt       time.Time
	runtimeCheckErr        error
	runtimeInfo            dockerRuntimeInfo
}

type dockerRuntimeInfo struct {
	OSType        string `json:"OSType"`
	CgroupVersion string `json:"CgroupVersion"`
	NCPU          int    `json:"NCPU"`
	MemTotal      int64  `json:"MemTotal"`
	MemoryLimit   bool   `json:"MemoryLimit"`
	SwapLimit     bool   `json:"SwapLimit"`
	CPUCfsQuota   bool   `json:"CpuCfsQuota"`
	PidsLimit     bool   `json:"PidsLimit"`
}

const runtimeCheckInterval = 30 * time.Second

type completion struct {
	RunnerID     string `json:"runner_id"`
	FencingToken int64  `json:"fencing_token"`
	State        string `json:"state"`
	ExitCode     *int   `json:"exit_code"`
	Logs         string `json:"logs"`
	Error        string `json:"error"`
}
type heartbeat struct {
	RunnerID     string `json:"runner_id"`
	FencingToken int64  `json:"fencing_token"`
}
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	original := len(p)
	space := b.max - b.buf.Len()
	if space > 0 {
		if space > len(p) {
			space = len(p)
		}
		_, _ = b.buf.Write(p[:space])
	}
	if original > space {
		b.truncated = true
	}
	return original, nil
}
func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.buf.String()
	if b.truncated {
		v += "\n[output truncated]"
	}
	return v
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.LoadRunner()
	if err != nil {
		logger.Error("configuration failed", "error", err)
		os.Exit(2)
	}
	r := &runner{cfg: cfg, client: &http.Client{Timeout: 10 * time.Second}, logger: logger}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger.Info("runner started", "runner_id", cfg.RunnerID, "core", cfg.RunnerAddr)
	for ctx.Err() == nil {
		if err := r.poll(ctx); err != nil {
			logger.Warn("poll failed", "error", err)
			if !sleep(ctx, cfg.PollInterval) {
				break
			}
		}
	}
}

func (r *runner) poll(ctx context.Context) error {
	if time.Since(r.lastReconcile) >= 30*time.Second {
		if err := r.reconcileContainers(ctx); err != nil {
			return err
		}
		r.lastReconcile = time.Now()
	}
	enabled, err := r.executionEnabled(ctx)
	if err != nil {
		return err
	}
	if !enabled {
		r.wait(ctx, "execution_disabled")
		return nil
	}
	decision, err := r.admissionDecision(ctx)
	if err != nil {
		reason := decision.Reason
		if reason == "" {
			reason = resource.WaitMetricsUnavailable
		}
		if decision.Telemetry == "" {
			decision.Telemetry = resource.TelemetryUnavailable
		}
		r.logAdmission(decision, reason)
		r.reportAdmission(ctx, decision, reason)
		r.wait(ctx, string(reason))
		r.logger.Warn("resource admission unavailable", "error", err)
		return nil
	}
	r.logAdmission(decision, decision.Reason)
	r.reportAdmission(ctx, decision, decision.Reason)
	if !decision.Admitted {
		r.wait(ctx, string(decision.Reason))
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(r.cfg.RunnerAddr, "/")+"/internal/v1/claim", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.RunnerToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		reason := resp.Header.Get("X-Intervalis-Claim-Reason")
		if reason == "" {
			reason = "queue_empty"
		}
		r.wait(ctx, reason)
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("claim returned HTTP %d", resp.StatusCode)
	}
	var a store.Attempt
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&a); err != nil {
		return err
	}
	r.execute(ctx, a)
	r.waitReason = ""
	return nil
}

func (r *runner) reportAdmission(ctx context.Context, decision resource.Decision, reason resource.WaitReason) {
	if r.lastReportedTelemetry == decision.Telemetry && r.lastReportedWaitReason == reason && time.Since(r.lastReportAt) < 30*time.Second {
		return
	}
	report := struct {
		RunnerID                 string  `json:"runner_id"`
		Profile                  string  `json:"profile"`
		Telemetry                string  `json:"telemetry"`
		WaitReason               string  `json:"wait_reason"`
		EffectiveMemoryFreeBytes int64   `json:"effective_memory_free_bytes"`
		EffectiveCPUCores        float64 `json:"effective_cpu_cores"`
	}{
		RunnerID: r.cfg.RunnerID, Profile: r.cfg.ResourceProfile, Telemetry: string(decision.Telemetry),
		WaitReason: string(reason), EffectiveMemoryFreeBytes: decision.EffectiveMemoryFreeBytes,
		EffectiveCPUCores: decision.EffectiveCPUCores,
	}
	body, err := json.Marshal(report)
	if err != nil {
		r.logger.Warn("could not encode resource status", "error", err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(r.cfg.RunnerAddr, "/")+"/internal/v1/resource-status", bytes.NewReader(body))
	if err != nil {
		r.logger.Warn("could not create resource status request", "error", err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.RunnerToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		r.logger.Warn("could not report resource status", "error", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		r.logger.Warn("resource status report rejected", "status", resp.StatusCode)
		return
	}
	r.lastReportAt = time.Now()
	r.lastReportedTelemetry = decision.Telemetry
	r.lastReportedWaitReason = reason
}

// logAdmission emits operator-facing capacity and telemetry state only when
// the admission state changes, keeping idle Runner logs bounded.
func (r *runner) logAdmission(decision resource.Decision, reason resource.WaitReason) {
	if r.lastTelemetry == decision.Telemetry && r.lastWaitReason == reason {
		return
	}
	r.lastTelemetry = decision.Telemetry
	r.lastWaitReason = reason
	r.logger.Info("resource admission state",
		"profile", r.cfg.ResourceProfile,
		"telemetry", decision.Telemetry,
		"wait_reason", reason,
		"effective_memory_free_bytes", decision.EffectiveMemoryFreeBytes,
		"effective_cpu_cores", decision.EffectiveCPUCores,
	)
}

func (r *runner) executionEnabled(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.cfg.RunnerAddr, "/")+"/internal/v1/status", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.RunnerToken)
	resp, err := r.client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("runner status returned HTTP %d", resp.StatusCode)
	}
	var status struct {
		ExecutionEnabled bool `json:"execution_enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&status); err != nil {
		return false, err
	}
	return status.ExecutionEnabled, nil
}

func (r *runner) admissionDecision(ctx context.Context) (resource.Decision, error) {
	snapshot, err := resource.ObserveHost(resource.DefaultPaths())
	if err != nil {
		return resource.Decision{Reason: resource.WaitMetricsUnavailable}, err
	}
	if err := r.verifyRuntime(ctx, snapshot); err != nil {
		return resource.Decision{Reason: resource.WaitEnforcementUnavailable, Telemetry: resource.TelemetryUnavailable}, err
	}
	reservations, err := r.taskReservations(ctx)
	if err != nil {
		return resource.Decision{Reason: resource.WaitMetricsUnavailable}, err
	}
	policy, err := resource.PolicyForProfile(r.cfg.ResourceProfile, r.cfg.AllowPressureFallback)
	if err != nil {
		return resource.Decision{Reason: resource.WaitPolicyInvalid}, err
	}
	return resource.Decide(snapshot, policy.DefaultRequest(), reservations, policy), nil
}

func (r *runner) verifyRuntime(ctx context.Context, snapshot resource.Snapshot) error {
	if !r.runtimeCheckedAt.IsZero() && time.Since(r.runtimeCheckedAt) < runtimeCheckInterval {
		if r.runtimeCheckErr != nil {
			return r.runtimeCheckErr
		}
		return validateDockerRuntime(r.runtimeInfo, snapshot)
	}
	r.runtimeCheckedAt = time.Now()
	r.runtimeCheckErr = nil
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(checkCtx, "docker", "info", "--format={{json .}}").Output()
	if err != nil {
		r.runtimeCheckErr = fmt.Errorf("read Docker runtime capabilities: %w", err)
		return r.runtimeCheckErr
	}
	if len(out) > 1024*1024 {
		r.runtimeCheckErr = errors.New("Docker capability response exceeded limit")
		return r.runtimeCheckErr
	}
	var info dockerRuntimeInfo
	if err := json.Unmarshal(out, &info); err != nil {
		r.runtimeCheckErr = fmt.Errorf("decode Docker runtime capabilities: %w", err)
		return r.runtimeCheckErr
	}
	r.runtimeInfo = info
	r.runtimeCheckErr = validateDockerRuntime(info, snapshot)
	return r.runtimeCheckErr
}

func validateDockerRuntime(info dockerRuntimeInfo, snapshot resource.Snapshot) error {
	if info.OSType != "linux" || info.CgroupVersion != "2" || !info.MemoryLimit || !info.SwapLimit || !info.CPUCfsQuota || !info.PidsLimit {
		return errors.New("Docker daemon lacks Linux cgroup v2 CPU, memory, swap, or PID limit enforcement")
	}
	if info.NCPU <= 0 || int(snapshot.HostCPUCores) != info.NCPU || info.MemTotal <= 0 || info.MemTotal != snapshot.HostMemoryTotalBytes {
		return errors.New("Docker daemon and Runner host capacity do not match; execution environment is unverified")
	}
	return nil
}

// taskReservations inspects actual running Docker task containers. The Runner's
// own cgroup is deliberately not used as aggregate accounting because Docker
// task containers are siblings of it on normal Compose deployments.
func (r *runner) taskReservations(ctx context.Context) (resource.Reservations, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	idsOut, err := exec.CommandContext(ctx, "docker", "ps", "-q", "--filter", "label=intervalis.managed=true").Output()
	if err != nil {
		return resource.Reservations{}, fmt.Errorf("inspect Docker task inventory: %w", err)
	}
	ids := strings.Fields(string(idsOut))
	if len(ids) > 256 {
		return resource.Reservations{}, errors.New("more than 256 managed task containers; refusing admission")
	}
	var reservations resource.Reservations
	for _, id := range ids {
		inspectCtx, inspectCancel := context.WithTimeout(ctx, 2*time.Second)
		out, err := exec.CommandContext(inspectCtx, "docker", "inspect", "--format={{.State.Running}}|{{.HostConfig.Memory}}|{{.HostConfig.NanoCpus}}|{{.HostConfig.CpuQuota}}|{{.HostConfig.CpuPeriod}}", id).Output()
		inspectCancel()
		if err != nil {
			return resource.Reservations{}, fmt.Errorf("inspect managed task %s: %w", id, err)
		}
		fields := strings.Split(strings.TrimSpace(string(out)), "|")
		if len(fields) != 5 {
			return resource.Reservations{}, fmt.Errorf("invalid Docker resource report for %s", id)
		}
		if fields[0] != "true" {
			continue
		}
		memory, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || memory <= 0 {
			return resource.Reservations{}, fmt.Errorf("managed task %s has no enforceable memory limit", id)
		}
		nano, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return resource.Reservations{}, fmt.Errorf("invalid NanoCpus for managed task %s", id)
		}
		cpu := float64(nano) / 1e9
		if cpu <= 0 {
			quota, e1 := strconv.ParseInt(fields[3], 10, 64)
			period, e2 := strconv.ParseInt(fields[4], 10, 64)
			if e1 != nil || e2 != nil || quota <= 0 || period <= 0 {
				return resource.Reservations{}, fmt.Errorf("managed task %s has no enforceable CPU limit", id)
			}
			cpu = float64(quota) / float64(period)
		}
		reservations.ActiveTasks++
		reservations.MemoryLimitBytes += memory
		reservations.CPUQuotaCores += cpu
		// Keep memory usage at zero: the policy reserves the full remaining
		// container limit, a conservative bound when Docker stats is unavailable.
	}
	return reservations, nil
}

func (r *runner) wait(ctx context.Context, reason string) {
	if reason == "" {
		reason = "unknown"
	}
	if reason != r.waitReason {
		r.logger.Info("runner waiting", "reason", reason)
		r.waitReason = reason
	}
	sleep(ctx, r.cfg.PollInterval)
}

func (r *runner) execute(parent context.Context, a store.Attempt) {
	id := a.ID.String()
	taskCtx, cancel := context.WithTimeout(parent, time.Duration(a.TimeoutSeconds)*time.Second)
	defer cancel()
	heartbeatLost := make(chan error, 1)
	cancelRequested := make(chan struct{}, 1)
	go r.monitorHeartbeat(taskCtx, cancel, a, heartbeatLost, 8*time.Second, 3*time.Second, 2, 22*time.Second, cancelRequested)
	name := fmt.Sprintf("intervalis-%s-%d", id, a.FencingToken)
	// Remove containers from older owners only after this attempt was reclaimed.
	entrypoint, runtimeErr := runtimeEntrypoint(a.Runtime)
	output := &cappedBuffer{max: r.cfg.MaxLogBytes}
	args := []string{"run", "--pull=missing", "--log-driver=none", "--name", name, "--label", "intervalis.managed=true", "--label", "intervalis.attempt=" + id, "--label", fmt.Sprintf("intervalis.fencing=%d", a.FencingToken), "--label", "intervalis.runner=" + r.cfg.RunnerID, "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--pids-limit=64", "--memory=128m", "--memory-swap=128m", "--cpus=0.10", "--user=65532:65532", "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=16m", "--interactive", "--entrypoint=" + entrypoint, a.Image, "-"}
	var err error
	if runtimeErr != nil {
		err = runtimeErr
		output.Write([]byte(runtimeErr.Error()))
	} else {
		cmd := exec.CommandContext(taskCtx, "docker", args...)
		cmd.Stdin = bytes.NewReader([]byte(a.Script))
		cmd.Stdout = output
		cmd.Stderr = output
		err = cmd.Run()
	}
	state := "succeeded"
	exit := 0
	msg := ""
	var hbErr error
	wasCancelled := false
	select {
	case hbErr = <-heartbeatLost:
	default:
	}
	select {
	case <-cancelRequested:
		wasCancelled = true
	default:
	}
	if taskCtx.Err() != nil {
		if errors.Is(taskCtx.Err(), context.DeadlineExceeded) {
			state = "timed_out"
			msg = "execution timeout"
		} else if wasCancelled {
			state = "cancelled"
			msg = "execution cancelled by operator"
		} else {
			state = "failed"
			msg = "runner stopped execution"
			if hbErr != nil {
				msg = "heartbeat verification failed: " + hbErr.Error()
			}
		}
	} else if err != nil {
		state = "failed"
		msg = err.Error()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		} else {
			exit = 127
		}
	}
	cancel()
	// A timed-out Docker CLI can leave its container running. Persist no terminal
	// result until the Engine confirms that this fenced container is stopped.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 8*time.Second)
	stopErr := r.stopAndVerify(stopCtx, name)
	stopCancel()
	if stopErr != nil {
		state = "unknown"
		msg = "container termination could not be confirmed; operator reconciliation required: " + stopErr.Error()
	}
	logs := output.String()
	var exitPtr *int
	if state != "unknown" && state != "timed_out" {
		exitPtr = &exit
	}
	completionCtx, completionCancel := completionContext(parent)
	postErr := r.complete(completionCtx, a, completion{r.cfg.RunnerID, a.FencingToken, state, exitPtr, logs, msg})
	completionCancel()
	if postErr != nil {
		r.logger.Error("attempt completion not persisted", "attempt", id, "error", postErr)
	} else if stopErr == nil {
		r.removeContainer(context.Background(), name)
	}
	if err != nil {
		r.logger.Info("attempt finished", "attempt", id, "state", state, "exit_code", exit)
	} else {
		r.logger.Info("attempt finished", "attempt", id, "state", state)
	}
}

func runtimeEntrypoint(runtime string) (string, error) {
	switch runtime {
	case "python":
		return "python", nil
	case "node":
		return "node", nil
	default:
		return "", fmt.Errorf("unsupported runtime %q", runtime)
	}
}

func completionContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
}

func (r *runner) monitorHeartbeat(ctx context.Context, cancel context.CancelFunc, a store.Attempt, lost chan<- error, interval, requestTimeout time.Duration, maxFailures int, maxSilence time.Duration, cancelSignals ...chan<- struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	lastAck := time.Now()
	failures := 0
	fail := func(err error) {
		cancel()
		select {
		case lost <- err:
		default:
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if time.Since(lastAck) >= maxSilence {
				fail(errors.New("heartbeat lease confirmation exceeded safety window"))
				return
			}
			reqCtx, reqCancel := context.WithTimeout(ctx, requestTimeout)
			body, _ := json.Marshal(heartbeat{r.cfg.RunnerID, a.FencingToken})
			req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, fmt.Sprintf("%s/internal/v1/attempts/%s/heartbeat", strings.TrimRight(r.cfg.RunnerAddr, "/"), a.ID), bytes.NewReader(body))
			if err != nil {
				reqCancel()
				continue
			}
			req.Header.Set("Authorization", "Bearer "+r.cfg.RunnerToken)
			req.Header.Set("Content-Type", "application/json")
			resp, err := r.client.Do(req)
			if err != nil {
				reqCancel()
				failures++
				if failures >= maxFailures || time.Since(lastAck) >= maxSilence {
					fail(fmt.Errorf("heartbeat request failed: %w", err))
					return
				}
				continue
			}
			resp.Body.Close()
			reqCancel()
			if resp.StatusCode == http.StatusNoContent {
				failures = 0
				lastAck = time.Now()
				if resp.Header.Get("X-Intervalis-Cancel") == "true" {
					if len(cancelSignals) > 0 {
						select {
						case cancelSignals[0] <- struct{}{}:
						default:
						}
					}
					cancel()
					return
				}
				continue
			}
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusConflict || (resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests) {
				fail(fmt.Errorf("heartbeat ownership rejected with HTTP %d", resp.StatusCode))
				return
			}
			failures++
			if failures >= maxFailures || time.Since(lastAck) >= maxSilence {
				fail(fmt.Errorf("heartbeat repeatedly failed with HTTP %d", resp.StatusCode))
				return
			}
		}
	}
}

func (r *runner) complete(ctx context.Context, a store.Attempt, c completion) error {
	body, _ := json.Marshal(c)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/internal/v1/attempts/%s/complete", strings.TrimRight(r.cfg.RunnerAddr, "/"), a.ID), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.RunnerToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("completion returned HTTP %d: %s", resp.StatusCode, b)
	}
	return nil
}

func (r *runner) reconcileContainers(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label=intervalis.managed=true", "--filter", "label=intervalis.runner="+r.cfg.RunnerID).Output()
	if err != nil {
		return fmt.Errorf("list managed task containers: %w", err)
	}
	for _, container := range strings.Fields(string(out)) {
		inspect, err := exec.CommandContext(ctx, "docker", "inspect", "--format={{index .Config.Labels \"intervalis.attempt\"}} {{index .Config.Labels \"intervalis.fencing\"}}", container).Output()
		if err != nil {
			return fmt.Errorf("inspect managed task container: %w", err)
		}
		fields := strings.Fields(string(inspect))
		if len(fields) != 2 {
			return errors.New("managed task container has invalid ownership labels")
		}
		fence, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return fmt.Errorf("parse task container fencing label: %w", err)
		}
		body, _ := json.Marshal(heartbeat{RunnerID: r.cfg.RunnerID, FencingToken: fence})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/internal/v1/attempts/%s/ownership", strings.TrimRight(r.cfg.RunnerAddr, "/"), fields[0]), bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+r.cfg.RunnerToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := r.client.Do(req)
		if err != nil {
			return fmt.Errorf("validate task container ownership: %w", err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent {
			continue
		}
		if resp.StatusCode != http.StatusConflict && resp.StatusCode != http.StatusNotFound {
			return fmt.Errorf("ownership check returned HTTP %d", resp.StatusCode)
		}
		if err := r.stopAndVerify(ctx, container); err != nil {
			return fmt.Errorf("stop orphan task container %s: %w", container, err)
		}
		attemptID, err := uuid.Parse(fields[0])
		if err != nil {
			return fmt.Errorf("parse task container attempt label: %w", err)
		}
		a := store.Attempt{ID: attemptID, RunnerID: r.cfg.RunnerID, FencingToken: fence}
		if err := r.complete(ctx, a, completion{RunnerID: r.cfg.RunnerID, FencingToken: fence, State: "unknown", Error: "lease expired; outcome requires reconciliation"}); err != nil && !strings.Contains(err.Error(), "completion returned HTTP 409") {
			return fmt.Errorf("persist orphan task outcome: %w", err)
		}
		r.removeContainer(ctx, container)
	}
	return nil
}

func (r *runner) stopAndVerify(ctx context.Context, name string) error {
	_ = exec.CommandContext(ctx, "docker", "stop", "--time", "2", name).Run()
	inspect := func() (bool, error) {
		out, err := exec.CommandContext(ctx, "docker", "inspect", "--format={{.State.Running}}", name).CombinedOutput()
		if err != nil {
			lower := strings.ToLower(string(out))
			if strings.Contains(lower, "no such object") || strings.Contains(lower, "no such container") {
				return false, nil
			}
			return false, fmt.Errorf("docker inspect failed: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)) == "true", nil
	}
	running, err := inspect()
	if err != nil || !running {
		return err
	}
	_ = exec.CommandContext(ctx, "docker", "kill", name).Run()
	running, err = inspect()
	if err != nil {
		return err
	}
	if running {
		return errors.New("container remains running after stop and kill")
	}
	return nil
}
func (r *runner) removeContainer(ctx context.Context, name string) {
	_ = exec.CommandContext(ctx, "docker", "rm", "--force", name).Run()
}
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
