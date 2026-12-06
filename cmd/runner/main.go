package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/intervalis/intervalis/internal/config"
	"github.com/intervalis/intervalis/internal/resource"
	"github.com/intervalis/intervalis/internal/store"
	"github.com/intervalis/intervalis/internal/workflow"
)

type runner struct {
	cfg                          config.Config
	client                       *http.Client
	logger                       *slog.Logger
	heartbeatInterval            time.Duration
	waitReason                   string
	lastTelemetry                resource.TelemetryState
	lastWaitReason               resource.WaitReason
	lastStorageTelemetry         resource.StorageTelemetryState
	lastReportAt                 time.Time
	lastReportedTelemetry        resource.TelemetryState
	lastReportedWaitReason       resource.WaitReason
	lastReportedStorageTelemetry resource.StorageTelemetryState
	lastReconcile                time.Time
	runtimeCheckedAt             time.Time
	runtimeCheckErr              error
	runtimeInfo                  dockerRuntimeInfo
	dockerRootFreeBytes          func(string) (int64, error)
	storageCheckedAt             time.Time
	storageTelemetry             resource.StorageTelemetryState
	storageFreeBytes             int64
	storageObservedAt            time.Time
	idlePollInterval             time.Duration
}

type dockerRuntimeInfo struct {
	DockerRootDir string `json:"DockerRootDir"`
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
const storageCheckInterval = 5 * time.Second

type completion struct {
	RunnerID      string                  `json:"runner_id"`
	FencingToken  int64                   `json:"fencing_token"`
	State         string                  `json:"state"`
	ExitCode      *int                    `json:"exit_code"`
	Logs          string                  `json:"logs"`
	Error         string                  `json:"error"`
	Outputs       json.RawMessage         `json:"outputs,omitempty"`
	ObservedUsage *resource.ObservedUsage `json:"observed_usage,omitempty"`
}
type claimResponse struct {
	Attempt      *store.Attempt    `json:"attempt"`
	SecretValues map[string]string `json:"secret_values,omitempty"`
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
func (b *cappedBuffer) rawString() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.LoadRunner()
	if err != nil {
		logger.Error("configuration failed", "error", err)
		os.Exit(2)
	}
	r := &runner{cfg: cfg, client: newRunnerHTTPClient(10 * time.Second), logger: logger}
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

// Runner requests carry a private bearer credential and may contain artifact
// bytes. Never follow redirects, especially HTTPS-to-HTTP redirects that could
// disclose either to an unencrypted endpoint.
func newRunnerHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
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
	var payload []byte
	payload, err = io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return err
	}
	var claim claimResponse
	var attempt store.Attempt
	if err := json.Unmarshal(payload, &claim); err == nil && claim.Attempt != nil {
		attempt = *claim.Attempt
	} else if err := json.Unmarshal(payload, &attempt); err != nil {
		clear(payload)
		return errors.New("claim response was invalid")
	}
	clear(payload)
	r.execute(ctx, attempt, claim.SecretValues)
	r.idlePollInterval = 0
	r.waitReason = ""
	return nil
}

func (r *runner) reportAdmission(ctx context.Context, decision resource.Decision, reason resource.WaitReason) {
	storageTelemetry := decision.StorageTelemetry
	if storageTelemetry == "" {
		storageTelemetry = resource.StorageTelemetryUnavailable
	}
	if r.lastReportedTelemetry == decision.Telemetry && r.lastReportedWaitReason == reason && r.lastReportedStorageTelemetry == storageTelemetry && time.Since(r.lastReportAt) < 30*time.Second {
		return
	}
	report := struct {
		RunnerID                 string  `json:"runner_id"`
		Profile                  string  `json:"profile"`
		Telemetry                string  `json:"telemetry"`
		WaitReason               string  `json:"wait_reason"`
		EffectiveMemoryFreeBytes int64   `json:"effective_memory_free_bytes"`
		EffectiveCPUCores        float64 `json:"effective_cpu_cores"`
		StorageTelemetry         string  `json:"storage_telemetry"`
		DockerRootFreeBytes      int64   `json:"docker_root_free_bytes"`
		MinimumDockerFreeBytes   int64   `json:"minimum_docker_free_bytes"`
	}{
		RunnerID: r.cfg.RunnerID, Profile: r.cfg.ResourceProfile, Telemetry: string(decision.Telemetry),
		WaitReason: string(reason), EffectiveMemoryFreeBytes: decision.EffectiveMemoryFreeBytes,
		EffectiveCPUCores: decision.EffectiveCPUCores, StorageTelemetry: string(storageTelemetry),
		DockerRootFreeBytes: decision.DockerRootFreeBytes, MinimumDockerFreeBytes: decision.MinimumDockerFreeBytes,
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
	r.lastReportedStorageTelemetry = storageTelemetry
}

// logAdmission emits operator-facing capacity and telemetry state only when
// the admission state changes, keeping idle Runner logs bounded.
func (r *runner) logAdmission(decision resource.Decision, reason resource.WaitReason) {
	if r.lastTelemetry == decision.Telemetry && r.lastWaitReason == reason && r.lastStorageTelemetry == decision.StorageTelemetry {
		return
	}
	r.lastTelemetry = decision.Telemetry
	r.lastWaitReason = reason
	r.lastStorageTelemetry = decision.StorageTelemetry
	r.logger.Info("resource admission state",
		"profile", r.cfg.ResourceProfile,
		"telemetry", decision.Telemetry,
		"wait_reason", reason,
		"effective_memory_free_bytes", decision.EffectiveMemoryFreeBytes,
		"effective_cpu_cores", decision.EffectiveCPUCores,
		"storage_telemetry", decision.StorageTelemetry,
		"docker_root_free_bytes", decision.DockerRootFreeBytes,
		"minimum_docker_free_bytes", decision.MinimumDockerFreeBytes,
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
	r.observeDockerStorage(ctx, &snapshot)
	reservations, err := r.taskReservations(ctx)
	if err != nil {
		return resource.Decision{Reason: resource.WaitMetricsUnavailable}, err
	}
	policy, err := resource.PolicyForProfile(r.cfg.ResourceProfile, r.cfg.AllowPressureFallback)
	if err != nil {
		return resource.Decision{Reason: resource.WaitPolicyInvalid}, err
	}
	applyRunnerStoragePolicy(&policy, r.cfg)
	return resource.Decide(snapshot, policy.DefaultRequest(), reservations, policy), nil
}

func applyRunnerStoragePolicy(policy *resource.Policy, cfg config.Config) {
	policy.MinimumDockerFreeBytes = cfg.MinimumDockerFreeBytes
}

func (r *runner) observeDockerStorage(ctx context.Context, snapshot *resource.Snapshot) {
	if !r.storageCheckedAt.IsZero() && time.Since(r.storageCheckedAt) < storageCheckInterval {
		snapshot.StorageTelemetry = r.storageTelemetry
		snapshot.DockerRootFreeBytes = r.storageFreeBytes
		snapshot.DockerStorageObservedAt = r.storageObservedAt
		return
	}
	r.storageCheckedAt = time.Now()
	snapshot.StorageTelemetry = resource.StorageTelemetryUnavailable
	snapshot.DockerStorageObservedAt = time.Time{}
	snapshot.DockerRootFreeBytes = 0
	if r.cfg.DockerDataRoot == "" || r.cfg.DockerRootPath == "" {
		r.storeDockerStorageSample(snapshot)
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	root, err := exec.CommandContext(checkCtx, "docker", "info", "--format={{.DockerRootDir}}").Output()
	if err != nil {
		r.storeDockerStorageSample(snapshot)
		return
	}
	if strings.TrimSpace(string(root)) != r.cfg.DockerDataRoot {
		snapshot.StorageTelemetry = resource.StorageTelemetryInvalid
		r.storeDockerStorageSample(snapshot)
		return
	}
	measure := r.dockerRootFreeBytes
	if measure == nil {
		measure = resource.DockerRootAvailableBytes
	}
	freeBytes, err := measure(r.cfg.DockerRootPath)
	if err != nil || freeBytes < 0 {
		r.storeDockerStorageSample(snapshot)
		return
	}
	snapshot.StorageTelemetry = resource.StorageTelemetryAvailable
	snapshot.DockerRootFreeBytes = freeBytes
	snapshot.DockerStorageObservedAt = time.Now()
	r.storeDockerStorageSample(snapshot)
}

func (r *runner) storeDockerStorageSample(snapshot *resource.Snapshot) {
	r.storageTelemetry = snapshot.StorageTelemetry
	r.storageFreeBytes = snapshot.DockerRootFreeBytes
	r.storageObservedAt = snapshot.DockerStorageObservedAt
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
	interval := r.cfg.PollInterval
	if reason == "queue_empty" {
		if r.idlePollInterval > 0 {
			interval = r.idlePollInterval
		}
		if interval < 8*time.Second {
			r.idlePollInterval = interval * 2
			if r.idlePollInterval > 8*time.Second {
				r.idlePollInterval = 8 * time.Second
			}
		} else {
			r.idlePollInterval = interval
		}
	} else {
		r.idlePollInterval = 0
	}
	sleep(ctx, interval)
}

func (r *runner) execute(parent context.Context, a store.Attempt, secretValues map[string]string) {
	defer clearSecretValues(secretValues)
	id := a.ID.String()
	taskCtx, cancel := context.WithTimeout(parent, time.Duration(a.TimeoutSeconds)*time.Second)
	defer cancel()
	heartbeatLost := make(chan error, 1)
	cancelRequested := make(chan struct{}, 1)
	heartbeatInterval := r.heartbeatInterval
	if heartbeatInterval <= 0 {
		heartbeatInterval = 8 * time.Second
	}
	go r.monitorHeartbeat(taskCtx, cancel, a, heartbeatLost, heartbeatInterval, 3*time.Second, 2, 22*time.Second, cancelRequested)
	name := fmt.Sprintf("intervalis-%s-%d", id, a.FencingToken)
	// Remove containers from older owners only after this attempt was reclaimed.
	entrypoint, wrapper, runtimeErr := runtimeWrapper(a.Runtime)
	if runtimeErr == nil && (a.EffectiveLimits == nil || !a.EffectiveLimits.Validate()) {
		runtimeErr = errors.New("claimed attempt has invalid or missing effective resource limits")
	}
	envelope, inputErr := marshalTaskEnvelopeWithSecrets(a.Script, a.InputSnapshot, secretValues)
	defer clear(envelope)
	output := &cappedBuffer{max: r.cfg.MaxLogBytes + 96*1024}
	idleArgs, idleErr := runtimeIdleArguments(a.Runtime)
	var err error
	containerMayExist := false
	taskRan := false
	var stopUsageSampling func() *resource.ObservedUsage
	if runtimeErr != nil {
		err = runtimeErr
		output.Write([]byte(runtimeErr.Error()))
	} else if idleErr != nil {
		err = idleErr
		output.Write([]byte(idleErr.Error()))
	} else if inputErr != nil {
		err = inputErr
		output.Write([]byte("invalid task input payload"))
	} else {
		containerMayExist = true
		limits := a.EffectiveLimits
		memoryBytes := strconv.FormatInt(limits.MemoryBytes, 10)
		tmpfsBytes := strconv.FormatInt(limits.TmpfsBytes, 10)
		args := []string{"run", "--detach", "--pull=missing", "--log-driver=none", "--name", name, "--label", "intervalis.managed=true", "--label", "intervalis.attempt=" + id, "--label", fmt.Sprintf("intervalis.fencing=%d", a.FencingToken), "--label", "intervalis.runner=" + r.cfg.RunnerID, "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--pids-limit=" + strconv.Itoa(limits.PIDLimit), "--memory=" + memoryBytes, "--memory-swap=" + memoryBytes, "--cpus=" + strconv.FormatFloat(limits.CPUCores, 'f', -1, 64), "--user=65532:65532", "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=" + tmpfsBytes, "--env", "INTERVALIS_INPUT_FILE=" + taskInputFilePath, "--env", "INTERVALIS_OUTPUT_FILE=" + taskOutputFilePath, "--env", "INTERVALIS_SECRETS_FILE=" + taskSecretsFilePath, "--env", "INTERVALIS_TASK_LOG_LIMIT=" + strconv.Itoa(r.cfg.MaxLogBytes), "--env", "INTERVALIS_ARTIFACT_DIR=" + taskArtifactDirPath, "--entrypoint=" + entrypoint, a.Image}
		args = append(args, idleArgs...)
		startOutput, startErr := exec.CommandContext(taskCtx, "docker", args...).CombinedOutput()
		if startErr != nil {
			err = fmt.Errorf("could not start constrained task container: %s", strings.TrimSpace(string(startOutput)))
			output.Write([]byte(err.Error()))
		} else if supportErr := r.checkArtifactArchiveSupport(taskCtx, name); supportErr != nil {
			err = supportErr
			output.Write([]byte(supportErr.Error()))
		} else {
			taskRan = true
			stopUsageSampling = startDockerUsageSampler(taskCtx, name)
			execArgs := []string{"exec", "-i", name, entrypoint}
			execArgs = append(execArgs, wrapper...)
			cmd := exec.CommandContext(taskCtx, "docker", execArgs...)
			cmd.Stdin = bytes.NewReader(envelope)
			cmd.Stdout = output
			cmd.Stderr = output
			err = cmd.Run()
		}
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
	redactedCapture := redactSecrets(output.rawString(), secretValues)
	logs, outputs, outputErr := extractTaskOutputs(redactedCapture, a.OutputSchema, r.cfg.MaxLogBytes)
	if outputErr == nil && containsSecretValue(string(outputs), secretValues) {
		outputErr = errors.New("task output contains a configured secret value")
		outputs = nil
	}
	state, msg, exit = applyOutputContractResult(state, msg, exit, taskRan, outputErr)
	if outputs == nil {
		outputs = json.RawMessage(`{}`)
	}
	if state == "succeeded" && taskRan && outputErr == nil {
		uploadCtx, uploadCancel := context.WithTimeout(taskCtx, 60*time.Second)
		if uploadErr := r.copyAndUploadArtifacts(uploadCtx, a, name); uploadErr != nil {
			state = "unknown"
			msg = "artifact upload could not be confirmed; operator reconciliation required"
		}
		uploadCancel()
	}
	// The stopped task container remains running with its bounded tmpfs mounted
	// until artifacts have been collected and persisted.
	select {
	case hbErr = <-heartbeatLost:
		state = "unknown"
		msg = "attempt ownership could not be confirmed after artifact collection; operator reconciliation required"
	case <-cancelRequested:
		if state == "succeeded" {
			state = "unknown"
			msg = "cancellation was requested while artifact collection was in progress; operator reconciliation required"
		}
	default:
	}
	var observedUsage *resource.ObservedUsage
	if stopUsageSampling != nil {
		observedUsage = stopUsageSampling()
	}
	cancel()
	var stopErr error
	if containerMayExist {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 8*time.Second)
		stopErr = r.stopAndVerify(stopCtx, name)
		stopCancel()
	}
	if stopErr != nil {
		state = "unknown"
		msg = "container termination could not be confirmed; operator reconciliation required"
	}
	msg = redactSecrets(msg, secretValues)
	var exitPtr *int
	if state != "unknown" && state != "timed_out" {
		exitPtr = &exit
	}
	completionCtx, completionCancel := completionContext(parent)
	var publishedOutputs json.RawMessage
	if state == "succeeded" {
		publishedOutputs = outputs
	}
	postErr := r.complete(completionCtx, a, completion{RunnerID: r.cfg.RunnerID, FencingToken: a.FencingToken, State: state, ExitCode: exitPtr, Logs: logs, Error: msg, Outputs: publishedOutputs, ObservedUsage: observedUsage})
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

const taskOutputMarker = "\n__INTERVALIS_OUTPUT_V1__"
const taskInputFilePath = "/tmp/intervalis-input.json"
const taskOutputFilePath = "/tmp/intervalis-output.json"
const taskSecretsFilePath = "/tmp/intervalis-secrets.json"
const taskArtifactDirPath = "/tmp/intervalis-artifacts"
const maxTaskInputSnapshot = 32 * 1024
const maxTaskOutputSnapshot = 64 * 1024
const maxTaskExecutionEnvelope = 1024 * 1024

type taskExecutionEnvelope struct {
	Source  string            `json:"source"`
	Input   json.RawMessage   `json:"input"`
	Secrets map[string]string `json:"secrets,omitempty"`
}

func marshalTaskEnvelope(source string, input json.RawMessage) ([]byte, error) {
	return marshalTaskEnvelopeWithSecrets(source, input, nil)
}

func marshalTaskEnvelopeWithSecrets(source string, input json.RawMessage, secrets map[string]string) ([]byte, error) {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	if len(input) > maxTaskInputSnapshot {
		return nil, errors.New("task input exceeds the configured size limit")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(input, &object); err != nil || object == nil {
		return nil, errors.New("task input must be a JSON object")
	}
	if len(secrets) > 32 {
		return nil, errors.New("task secret bindings exceed the configured limit")
	}
	secretCopy := make(map[string]string, len(secrets))
	secretBytes := 0
	for name, value := range secrets {
		if !workflow.ValidEnvironmentName(name) || value == "" || len(value) > 32*1024 {
			clearSecretValues(secretCopy)
			return nil, errors.New("task secret payload is invalid")
		}
		secretBytes += len(value)
		if secretBytes > 32*1024 {
			clearSecretValues(secretCopy)
			return nil, errors.New("task secret payload exceeds the configured size limit")
		}
		secretCopy[name] = value
	}
	encoded, err := json.Marshal(taskExecutionEnvelope{Source: source, Input: input, Secrets: secretCopy})
	clearSecretValues(secretCopy)
	if err != nil {
		return nil, errors.New("task input could not be encoded")
	}
	if len(encoded) > maxTaskExecutionEnvelope {
		return nil, errors.New("task execution payload exceeds the configured size limit")
	}
	return encoded, nil
}

func clearSecretValues(values map[string]string) {
	for name := range values {
		values[name] = ""
	}
}

func redactSecrets(value string, secrets map[string]string) string {
	values := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret != "" {
			values = append(values, secret)
		}
	}
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, secret := range values {
		value = strings.ReplaceAll(value, secret, "[REDACTED]")
	}
	return value
}

func containsSecretValue(value string, secrets map[string]string) bool {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(value, secret) {
			return true
		}
	}
	return false
}

func runtimeWrapper(runtime string) (string, []string, error) {
	entrypoint, err := runtimeEntrypoint(runtime)
	if err != nil {
		return "", nil, err
	}
	switch runtime {
	case "python":
		return entrypoint, []string{"-c", pythonTaskWrapper}, nil
	case "node":
		return entrypoint, []string{"-e", nodeTaskWrapper}, nil
	default:
		return "", nil, fmt.Errorf("unsupported runtime %q", runtime)
	}
}

func runtimeIdleArguments(runtime string) ([]string, error) {
	switch runtime {
	case "python":
		return []string{"-c", "import time; time.sleep(86400)"}, nil
	case "node":
		return []string{"-e", "setInterval(()=>{},3600000)"}, nil
	default:
		return nil, fmt.Errorf("unsupported runtime %q", runtime)
	}
}

func applyOutputContractResult(state, message string, exit int, taskRan bool, outputErr error) (string, string, int) {
	// Preserve cancellation, timeout and unknown evidence when Docker exec is
	// interrupted before it can emit the trusted output frame.
	if outputErr != nil && taskRan && (state == "succeeded" || state == "failed") {
		return "failed", "task output did not match the declared output contract", 1
	}
	return state, message, exit
}

const maxArtifactCount = 20
const maxArtifactSize = 16 << 20

func (r *runner) checkArtifactArchiveSupport(ctx context.Context, containerName string) error {
	// Use the same portable option order as collection below. Alpine images
	// commonly provide BusyBox tar, which supports the archive operation but
	// does not implement GNU tar's -T file-list option.
	cmd := exec.CommandContext(ctx, "docker", "exec", containerName, "tar", "-C", "/tmp", "-cf", "/dev/null", ".")
	if err := cmd.Run(); err != nil {
		return errors.New("pinned runtime image must provide tar for bounded artifact handling")
	}
	return nil
}

func (r *runner) copyAndUploadArtifacts(ctx context.Context, a store.Attempt, containerName string) error {
	// Docker's copy API omits files from tmpfs mounts. Stream a tar archive from
	// inside the live constrained task container instead; only bounded bytes
	// cross into Runner memory and no host directory is mounted into the task.
	cmd := exec.CommandContext(ctx, "docker", "exec", containerName, "tar", "-C", taskArtifactDirPath, "-cf", "-", ".")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr cappedBuffer
	stderr.max = 4096
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	parseErr := r.uploadArtifactArchive(ctx, a, stdout)
	if parseErr != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if parseErr != nil {
		return parseErr
	}
	if waitErr != nil {
		return fmt.Errorf("artifact archive collection failed: %s", redactSecrets(strings.TrimSpace(stderr.rawString()), a.SecretValues))
	}
	return nil
}

func (r *runner) uploadArtifactArchive(ctx context.Context, a store.Attempt, source io.Reader) error {
	tr := tar.NewReader(io.LimitReader(source, maxArtifactSize+int64(maxArtifactCount*1024)+1))
	count := 0
	var total int64
	names := map[string]bool{}
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("invalid artifact archive")
		}
		name := path.Clean(strings.TrimPrefix(header.Name, "./"))
		if name == "." {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return errors.New("artifact archive contains an unsafe path")
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			return errors.New("artifact archive contains a non-regular file")
		}
		if header.Size < 1 || header.Size > maxArtifactSize || total+header.Size > maxArtifactSize {
			return errors.New("artifact archive exceeds the bounded size")
		}
		filename := path.Base(name)
		if filename == "." || filename == ".." || len(filename) > 255 || names[filename] {
			return errors.New("artifact archive contains an invalid or duplicate filename")
		}
		if containsSecretValue(filename, a.SecretValues) {
			return errors.New("artifact filename contains a configured secret value")
		}
		count++
		if count > maxArtifactCount {
			return errors.New("artifact archive exceeds the file count limit")
		}
		names[filename] = true
		total += header.Size
		contentType := mime.TypeByExtension(path.Ext(filename))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		fileBytes, readErr := io.ReadAll(io.LimitReader(tr, header.Size))
		if readErr != nil || int64(len(fileBytes)) != header.Size {
			return errors.New("artifact archive file was truncated")
		}
		if containsSecretValue(string(fileBytes), a.SecretValues) {
			return errors.New("artifact contains a configured secret value")
		}
		if err := r.uploadArtifact(ctx, a, filename, contentType, bytes.NewReader(fileBytes), header.Size); err != nil {
			return err
		}
	}
}

func (r *runner) uploadArtifact(ctx context.Context, a store.Attempt, filename, contentType string, body io.Reader, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/internal/v1/attempts/%s/artifacts", strings.TrimRight(r.cfg.RunnerAddr, "/"), a.ID), io.NopCloser(io.LimitReader(body, size)))
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", "Bearer "+r.cfg.RunnerToken)
	req.Header.Set("X-Intervalis-Runner-ID", r.cfg.RunnerID)
	req.Header.Set("X-Intervalis-Fencing-Token", strconv.FormatInt(a.FencingToken, 10))
	req.Header.Set("X-Intervalis-Filename", filename)
	req.Header.Set("Content-Type", contentType)
	uploadClient := *r.client
	uploadClient.Timeout = 45 * time.Second
	resp, err := uploadClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("artifact upload rejected with status %d", resp.StatusCode)
	}
	return nil
}

const pythonTaskWrapper = `import base64,json,os,subprocess,sys
e=json.load(sys.stdin.buffer)
with open(os.environ['INTERVALIS_INPUT_FILE'],'wb') as f: f.write(json.dumps(e['input'],separators=(',',':')).encode())
sf=os.open(os.environ['INTERVALIS_SECRETS_FILE'],os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
with os.fdopen(sf,'wb') as f: f.write(json.dumps(e.get('secrets',{}),separators=(',',':')).encode())
os.makedirs(os.environ['INTERVALIS_ARTIFACT_DIR'],mode=0o700,exist_ok=True)
s='/tmp/intervalis-task.py'
with open(s,'wb') as f: f.write(e['source'].encode())
p=subprocess.Popen([sys.executable,s],stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
limit=max(0,int(os.environ.get('INTERVALIS_TASK_LOG_LIMIT','65536'))); used=0; truncated=False
while True:
 b=p.stdout.read(8192)
 if not b: break
 n=min(len(b),max(0,limit-used))
 if n: sys.stdout.buffer.write(b[:n]); used+=n
 if n<len(b): truncated=True
if truncated: sys.stdout.write('\n[output truncated]')
o=b'{}'
try:
 with open(os.environ['INTERVALIS_OUTPUT_FILE'],'rb') as f: o=f.read(65537)
except FileNotFoundError: pass
if len(o)>65536: o=b''
sys.stdout.write('\n__INTERVALIS_OUTPUT_V1__'+base64.b64encode(o).decode()+'\n')
sys.exit(p.wait())`

const nodeTaskWrapper = `const fs=require('fs'),cp=require('child_process');let b='';process.stdin.setEncoding('utf8');process.stdin.on('data',x=>{b+=x});process.stdin.on('end',()=>{const e=JSON.parse(b);fs.writeFileSync(process.env.INTERVALIS_INPUT_FILE,JSON.stringify(e.input));fs.writeFileSync(process.env.INTERVALIS_SECRETS_FILE,JSON.stringify(e.secrets||{}),{mode:0o600});fs.mkdirSync(process.env.INTERVALIS_ARTIFACT_DIR,{recursive:true,mode:0o700});const s='/tmp/intervalis-task.js';fs.writeFileSync(s,e.source);const p=cp.spawn(process.execPath,[s],{stdio:['ignore','pipe','pipe']});let used=0,limit=Math.max(0,Number(process.env.INTERVALIS_TASK_LOG_LIMIT)||65536),truncated=false;const log=x=>{const room=Math.max(0,limit-used),y=x.subarray(0,room);if(y.length){process.stdout.write(y);used+=y.length}if(y.length<x.length)truncated=true};p.stdout.on('data',log);p.stderr.on('data',log);p.on('error',()=>{process.exitCode=127});p.on('close',code=>{if(truncated)process.stdout.write('\n[output truncated]');let o=Buffer.from('{}');try{o=fs.readFileSync(process.env.INTERVALIS_OUTPUT_FILE);if(o.length>65536)o=Buffer.alloc(0)}catch{}process.stdout.write('\n__INTERVALIS_OUTPUT_V1__'+o.toString('base64')+'\n');process.exitCode=code||0})})`

func extractTaskOutputs(captured string, schema json.RawMessage, maxLogs int) (string, json.RawMessage, error) {
	marker := strings.LastIndex(captured, taskOutputMarker)
	if marker < 0 {
		logs := captured
		if len(logs) > maxLogs {
			logs = logs[:maxLogs]
		}
		return logs, nil, errors.New("output marker missing")
	}
	logs := captured[:marker]
	if len(logs) > maxLogs {
		logs = logs[:maxLogs] + "\n[output truncated]"
	}
	encoded := strings.TrimSpace(captured[marker+len(taskOutputMarker):])
	if strings.ContainsAny(encoded, "\r\n \t") {
		return logs, nil, errors.New("output marker has trailing data")
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) > maxTaskOutputSnapshot {
		return logs, nil, errors.New("output payload is invalid")
	}
	var output map[string]json.RawMessage
	if err := json.Unmarshal(decoded, &output); err != nil || output == nil {
		return logs, nil, errors.New("output must be a JSON object")
	}
	if len(schema) == 0 {
		schema = json.RawMessage(`{}`)
	}
	if err := workflow.ValidateValues(decoded, schema); err != nil {
		return logs, nil, err
	}
	canonical, err := json.Marshal(output)
	if err != nil {
		return logs, nil, errors.New("output could not be encoded")
	}
	return logs, canonical, nil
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
