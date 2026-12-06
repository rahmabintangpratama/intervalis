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

func TestRunnerHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var targetRequests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetRequests.Add(1)
		body, _ := io.ReadAll(r.Body)
		t.Errorf("redirect target received credentials or body: authorization=%q body=%q", r.Header.Get("Authorization"), body)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	client := newRunnerHTTPClient(5 * time.Second)
	client.Transport = origin.Client().Transport
	req, err := http.NewRequest(http.MethodPost, origin.URL, strings.NewReader("synthetic-artifact-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer synthetic-runner-token")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("redirect response status=%d, want %d", resp.StatusCode, http.StatusTemporaryRedirect)
	}
	if got := targetRequests.Load(); got != 0 {
		t.Fatalf("redirect target received %d requests, want none", got)
	}
}

func TestAdministratorUnlimitedTaskContextStillCancels(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	ctx, cancel := taskContext(parent, 0)
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("zero timeout unexpectedly imposed a deadline")
	}
	cancel()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("unlimited task context did not remain cancellable")
	}
}

func TestQueueEmptyLongPollDoesNotAddDelay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &runner{cfg: config.Config{PollInterval: 2 * time.Second}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	start := time.Now()
	r.wait(ctx, "queue_empty")
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("long poll added another idle delay: %s", elapsed)
	}
	if r.waitReason != "queue_empty" {
		t.Fatalf("wait reason = %q", r.waitReason)
	}
	r.wait(ctx, "capacity")
}

func TestArtifactArchiveUploadsRegularFileWithFencedIdentity(t *testing.T) {
	var uploads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/attempts/"+testAttemptID+"/artifacts" {
			t.Errorf("unexpected upload request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer runner-token" || r.Header.Get("X-Intervalis-Runner-ID") != "runner-a" || r.Header.Get("X-Intervalis-Fencing-Token") != "7" {
			t.Errorf("missing runner fence headers: %#v", r.Header)
		}
		if r.Header.Get("X-Intervalis-Filename") != "result.json" || r.Header.Get("Content-Type") != "application/json" || r.ContentLength != int64(len(`{"ok":true}`)) {
			t.Errorf("unexpected file metadata: %#v length=%d", r.Header, r.ContentLength)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"ok":true}` {
			t.Errorf("unexpected artifact body %q err=%v", body, err)
		}
		uploads.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	contents := []byte(`{"ok":true}`)
	if err := tw.WriteHeader(&tar.Header{Name: "intervalis-artifacts/result.json", Mode: 0600, Size: int64(len(contents)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(contents); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerToken: "runner-token", RunnerID: "runner-a"}, client: srv.Client()}
	attempt := store.Attempt{ID: uuid.MustParse(testAttemptID), FencingToken: 7}
	if err := r.uploadArtifactArchive(context.Background(), attempt, &archive); err != nil {
		t.Fatal(err)
	}
	if uploads.Load() != 1 {
		t.Fatalf("uploads=%d want 1", uploads.Load())
	}
}

func TestArtifactArchiveRejectsTraversalSymlinksAndSecrets(t *testing.T) {
	r := &runner{}
	for _, header := range []tar.Header{
		{Name: "../escape.txt", Mode: 0600, Size: 1, Typeflag: tar.TypeReg},
		{Name: "intervalis-artifacts/link", Mode: 0777, Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink},
		{Name: "intervalis-artifacts/secret.txt", Mode: 0600, Size: int64(len("synthetic-secret")), Typeflag: tar.TypeReg},
	} {
		var archive bytes.Buffer
		tw := tar.NewWriter(&archive)
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			_, _ = tw.Write([]byte("synthetic-secret"))
		}
		_ = tw.Close()
		attempt := store.Attempt{ID: uuid.New(), SecretValues: map[string]string{"TOKEN": "synthetic-secret"}}
		if err := r.uploadArtifactArchive(context.Background(), attempt, &archive); err == nil {
			t.Fatalf("accepted unsafe artifact header %#v", header)
		}
	}
}

func TestArtifactUploadFailureCompletesAsUnknown(t *testing.T) {
	var completionBody completion
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/attempts/" + testAttemptID + "/artifacts":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/internal/v1/attempts/" + testAttemptID + "/complete":
			if err := json.NewDecoder(r.Body).Decode(&completionBody); err != nil {
				t.Errorf("decode completion: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	data := []byte("artifact")
	if err := tw.WriteHeader(&tar.Header{Name: "artifacts/file.txt", Mode: 0600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "artifacts.tar")
	if err := os.WriteFile(archivePath, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	dockerPath := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\ncase \"$1\" in\nrun) echo fake-container ;;\nexec) if [ \"$3\" = tar ]; then if [ \"$4\" = -cf ]; then exit 0; else cat \"$INTERVALIS_TEST_ARTIFACT_TAR\"; fi; else printf 'safe log\\n__INTERVALIS_OUTPUT_V1__e30=\\n'; fi ;;\nstop) exit 0 ;;\ninspect) echo false ;;\nrm) exit 0 ;;\n*) exit 2 ;;\nesac\n"
	if err := os.WriteFile(dockerPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(dockerPath)+":"+os.Getenv("PATH"))
	t.Setenv("INTERVALIS_TEST_ARTIFACT_TAR", archivePath)
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerToken: "token", RunnerID: "runner-a", PollInterval: time.Millisecond, MaxLogBytes: 1024}, client: srv.Client(), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	limits := resource.DefaultTaskLimits()
	attempt := store.Attempt{ID: uuid.MustParse(testAttemptID), Image: "python@sha256:" + strings.Repeat("a", 64), Script: "print('ok')", Runtime: "python", TimeoutSeconds: 3, FencingToken: 7, OutputSchema: json.RawMessage(`{}`), EffectiveLimits: &limits}
	r.execute(context.Background(), attempt, nil)
	if completionBody.State != "unknown" || !strings.Contains(completionBody.Error, "artifact upload could not be confirmed") {
		t.Fatalf("upload failure was not preserved as unknown: %#v", completionBody)
	}
}

func TestOutputMarkerFailurePreservesTerminalEvidence(t *testing.T) {
	markerErr := errors.New("output marker missing")
	for _, state := range []string{"cancelled", "timed_out", "unknown"} {
		gotState, gotMessage, gotExit := applyOutputContractResult(state, "execution ended before output marker", 0, true, markerErr)
		if gotState != state || gotMessage != "execution ended before output marker" || gotExit != 0 {
			t.Fatalf("output-marker failure overwrote %s evidence: state=%s message=%q exit=%d", state, gotState, gotMessage, gotExit)
		}
	}
	state, message, exit := applyOutputContractResult("succeeded", "", 0, true, markerErr)
	if state != "failed" || message != "task output did not match the declared output contract" || exit != 1 {
		t.Fatalf("missing output marker did not fail successful task: %s %q %d", state, message, exit)
	}
}

func TestCancellationBeforeOutputMarkerStaysCancelled(t *testing.T) {
	var completionBody completion
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			w.Header().Set("X-Intervalis-Cancel", "true")
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if err := json.NewDecoder(r.Body).Decode(&completionBody); err != nil {
				t.Errorf("decode completion: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dockerPath := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\ncase \"$1\" in\nrun) echo \"$*\" >> \"$INTERVALIS_TEST_DOCKER_ARGS\"; echo fake-container ;;\nexec) if [ \"$3\" = tar ]; then exit 0; else exec sleep 5; fi ;;\nstop) exit 0 ;;\ninspect) echo false ;;\nrm) exit 0 ;;\n*) exit 2 ;;\nesac\n"
	if err := os.WriteFile(dockerPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(dockerPath)+":"+os.Getenv("PATH"))
	argsPath := filepath.Join(t.TempDir(), "docker-args")
	t.Setenv("INTERVALIS_TEST_DOCKER_ARGS", argsPath)
	r := &runner{cfg: config.Config{RunnerAddr: srv.URL, RunnerToken: "token", RunnerID: "runner-a", PollInterval: time.Millisecond, MaxLogBytes: 1024}, client: srv.Client(), heartbeatInterval: 5 * time.Millisecond, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	limits := resource.DefaultTaskLimits()
	attempt := store.Attempt{ID: uuid.MustParse(testAttemptID), Image: "python@sha256:" + strings.Repeat("a", 64), Script: "print('must not run')", Runtime: "python", TimeoutSeconds: 10, FencingToken: 7, OutputSchema: json.RawMessage(`{}`), EffectiveLimits: &limits}
	r.execute(context.Background(), attempt, nil)
	if completionBody.State != "cancelled" || completionBody.Error != "execution cancelled by operator" {
		t.Fatalf("output marker absence overwrote cancellation evidence: %#v", completionBody)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"--pids-limit=64", "--memory=134217728", "--memory-swap=134217728", "--cpus=0.1", "size=16777216"} {
		if !strings.Contains(string(args), expected) {
			t.Errorf("Runner did not apply claimed task limit %q in Docker args: %s", expected, args)
		}
	}
}

const testAttemptID = "00000000-0000-0000-0000-000000000001"

func TestTaskEnvelopeBoundsAndRequiresJSONObject(t *testing.T) {
	encoded, err := marshalTaskEnvelopeWithSecrets("print('ok')", json.RawMessage(`{"count":3}`), map[string]string{"API_TOKEN": "synthetic-secret"})
	if err != nil {
		t.Fatal(err)
	}
	var envelope taskExecutionEnvelope
	if err := json.Unmarshal(encoded, &envelope); err != nil || envelope.Source != "print('ok')" || string(envelope.Input) != `{"count":3}` || envelope.Secrets["API_TOKEN"] != "synthetic-secret" {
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
	if _, err := marshalTaskEnvelopeWithSecrets("source", json.RawMessage(`{}`), map[string]string{"bad-name": "secret"}); err == nil {
		t.Fatal("accepted invalid secret environment name")
	}
	if _, err := marshalTaskEnvelopeWithSecrets("source", json.RawMessage(`{}`), map[string]string{"API_TOKEN": strings.Repeat("x", 32*1024), "OTHER_TOKEN": "y"}); err == nil {
		t.Fatal("accepted oversized aggregate secret payload")
	}
}

func TestSecretRedactionPrecedesLogTruncationAndBlocksStructuredOutput(t *testing.T) {
	secret := "synthetic-secret-value"
	raw := strings.Repeat("a", 40) + secret + strings.Repeat("b", 100)
	redacted := redactSecrets(raw, map[string]string{"API_TOKEN": secret})
	logs, _, err := extractTaskOutputs(redacted+taskOutputMarker+base64.StdEncoding.EncodeToString([]byte(`{}`)), json.RawMessage(`{}`), 48)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs, secret) || !strings.Contains(logs, "[REDACTE") {
		t.Fatalf("secret was not redacted before truncation: %q", logs)
	}
	outputs := `{"token":"synthetic-secret-value"}`
	if !containsSecretValue(outputs, map[string]string{"API_TOKEN": secret}) {
		t.Fatal("structured output containing a secret was not rejected")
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
		entrypoint, wrapper, err := store.RuntimeCommand(runtime, "", nil)
		if err != nil || len(wrapper) != 2 {
			t.Fatalf("RuntimeCommand(%q) = %q %v, %v", runtime, entrypoint, wrapper, err)
		}
		joined := strings.Join(wrapper, " ")
		if !strings.Contains(joined, "INTERVALIS_INPUT_FILE") || !strings.Contains(joined, "INTERVALIS_OUTPUT_FILE") || !strings.Contains(joined, "INTERVALIS_SECRETS_FILE") || !strings.Contains(joined, "INTERVALIS_ARTIFACT_DIR") || !strings.Contains(joined, taskOutputMarker[1:]) {
			t.Fatalf("runtime %q wrapper lacks structured input/output protocol: %s", runtime, joined)
		}
	}
	if taskInputFilePath != "/tmp/intervalis-input.json" || taskOutputFilePath != "/tmp/intervalis-output.json" || taskSecretsFilePath != "/tmp/intervalis-secrets.json" || taskArtifactDirPath != "/tmp/intervalis-artifacts" {
		t.Fatal("structured input/output paths must remain inside the bounded task tmpfs")
	}
}

func TestDeclarativeTaskArchiveStagesTheCommonContract(t *testing.T) {
	envelope, err := marshalTaskEnvelopeWithSecrets("printf test", json.RawMessage(`{"value":7}`), map[string]string{"API_TOKEN": "synthetic-secret"})
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := declarativeTaskArchive(envelope, "task.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer clear(archiveBytes)
	reader := tar.NewReader(bytes.NewReader(archiveBytes))
	files := map[string][]byte{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			files[header.Name], err = io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if string(files["task.sh"]) != "printf test" || string(files["intervalis-input.json"]) != `{"value":7}` || string(files["intervalis-secrets.json"]) != `{"API_TOKEN":"synthetic-secret"}` || string(files["intervalis-output.json"]) != `{}` {
		t.Fatalf("unexpected staged task files: %#v", files)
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
		{"python", "python:3.12-alpine", "import json,os\ni=json.load(open(os.environ['INTERVALIS_INPUT_FILE']))\ns=json.load(open(os.environ['INTERVALIS_SECRETS_FILE']))\nprint('input',i['value'])\nprint('token',s['API_TOKEN'])\nprint('x'*100000)\njson.dump({'result':i['value']+1},open(os.environ['INTERVALIS_OUTPUT_FILE'],'w'))\nopen(os.path.join(os.environ['INTERVALIS_ARTIFACT_DIR'],'result.txt'),'w').write('artifact from python')"},
		{"node", "node:22-alpine", "const fs=require('fs'),i=JSON.parse(fs.readFileSync(process.env.INTERVALIS_INPUT_FILE)),s=JSON.parse(fs.readFileSync(process.env.INTERVALIS_SECRETS_FILE));console.log('input',i.value);console.log('token',s.API_TOKEN);console.log('x'.repeat(100000));fs.writeFileSync(process.env.INTERVALIS_OUTPUT_FILE,JSON.stringify({result:i.value+1}));fs.writeFileSync(process.env.INTERVALIS_ARTIFACT_DIR+'/result.txt','artifact from node')"},
	}
	for _, tc := range cases {
		t.Run(tc.runtime, func(t *testing.T) {
			entrypoint, wrapper, err := store.RuntimeCommand(tc.runtime, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			secretValues := map[string]string{"API_TOKEN": "synthetic-secret-value"}
			envelope, err := marshalTaskEnvelopeWithSecrets(tc.source, json.RawMessage(`{"value":41}`), secretValues)
			if err != nil {
				t.Fatal(err)
			}
			name := "intervalis-artifact-" + uuid.NewString()[:8]
			defer exec.Command("docker", "rm", "--force", name).Run()
			filename, _, _, _ := store.DefaultRuntimeDefinition(tc.runtime)
			args := []string{"run", "--detach", "--name", name, "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--pids-limit=64", "--memory=128m", "--memory-swap=128m", "--cpus=0.10", "--user=65532:65532", "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=16m", "--env", "INTERVALIS_INPUT_FILE=" + taskInputFilePath, "--env", "INTERVALIS_OUTPUT_FILE=" + taskOutputFilePath, "--env", "INTERVALIS_SECRETS_FILE=" + taskSecretsFilePath, "--env", "INTERVALIS_SOURCE_FILENAME=" + filename, "--env", "INTERVALIS_ARTIFACT_DIR=" + taskArtifactDirPath, "--env", "INTERVALIS_TASK_LOG_LIMIT=128", "--entrypoint=/bin/sh", tc.image, "-c", idleContainerArguments}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			start := exec.CommandContext(ctx, "docker", args...)
			if startOutput, err := start.CombinedOutput(); err != nil {
				t.Fatalf("start disposable OCI task container: %v: %s", err, strings.TrimSpace(string(startOutput)))
			}
			runnerForArtifactCheck := &runner{}
			if err := runnerForArtifactCheck.checkArtifactArchiveSupport(ctx, name); err != nil {
				t.Fatalf("check archive support in disposable %s image: %v", tc.runtime, err)
			}
			execArgs := []string{"exec", "-i", name, entrypoint}
			execArgs = append(execArgs, wrapper...)
			cmd := exec.CommandContext(ctx, "docker", execArgs...)
			cmd.Stdin = strings.NewReader(string(envelope))
			captured, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("disposable OCI execution failed: %v: %s", err, strings.TrimSpace(string(captured)))
			}
			logs, outputs, err := extractTaskOutputs(redactSecrets(string(captured), secretValues), json.RawMessage(`{"result":{"type":"integer"}}`), 65536)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(logs, "input 41") || !strings.Contains(logs, "token [REDACTED]") || strings.Contains(logs, secretValues["API_TOKEN"]) || !strings.Contains(logs, "output truncated") || len(logs) > 160 || string(outputs) != `{"result":42}` {
				t.Fatalf("logs=%q outputs=%s", logs, outputs)
			}
			artifactServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/internal/v1/attempts/"+testAttemptID+"/artifacts" || r.Header.Get("X-Intervalis-Fencing-Token") != "7" {
					t.Errorf("artifact request lacks fenced attempt identity: %s %v", r.URL.Path, r.Header)
				}
				if r.Header.Get("X-Intervalis-Filename") != "result.txt" {
					t.Errorf("unexpected artifact filename: %q", r.Header.Get("X-Intervalis-Filename"))
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != "artifact from "+tc.runtime {
					t.Errorf("artifact body=%q err=%v", body, err)
				}
				w.WriteHeader(http.StatusCreated)
			}))
			defer artifactServer.Close()
			r := &runner{cfg: config.Config{RunnerAddr: artifactServer.URL, RunnerToken: "synthetic-token", RunnerID: "runner-oci"}, client: artifactServer.Client()}
			if err := r.copyAndUploadArtifacts(ctx, store.Attempt{ID: uuid.MustParse(testAttemptID), RunnerID: "runner-oci", FencingToken: 7}, name); err != nil {
				t.Fatalf("collect and upload OCI artifact: %v", err)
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

func TestRuntimeCommandAcceptsDeclarativeLaunchers(t *testing.T) {
	got, args, err := store.RuntimeCommand("ruby", "ruby", []string{"-e", "print(1)"})
	if err != nil || got != "ruby" || len(args) != 2 {
		t.Fatalf("declarative runtime = %q %v, %v", got, args, err)
	}
	if _, _, err := store.RuntimeCommand("unconfigured", "", nil); err == nil {
		t.Fatal("runtime without a declarative launcher was accepted")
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
			Profile                string `json:"profile"`
			Telemetry              string `json:"telemetry"`
			WaitReason             string `json:"wait_reason"`
			StorageTelemetry       string `json:"storage_telemetry"`
			DockerRootFreeBytes    int64  `json:"docker_root_free_bytes"`
			MinimumDockerFreeBytes int64  `json:"minimum_docker_free_bytes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode report: %v", err)
		}
		if payload.Profile != "development" || payload.Telemetry != "degraded" || payload.WaitReason != "host_memory_pressure" || payload.StorageTelemetry != "available" || payload.DockerRootFreeBytes != 2*resource.MiB || payload.MinimumDockerFreeBytes != resource.MiB {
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
	decision := resource.Decision{Telemetry: resource.TelemetryDegraded, EffectiveMemoryFreeBytes: 256 * resource.MiB, EffectiveCPUCores: 2, StorageTelemetry: resource.StorageTelemetryAvailable, DockerRootFreeBytes: 2 * resource.MiB, MinimumDockerFreeBytes: resource.MiB}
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

func TestDockerStorageMeasurementRequiresMatchingDaemonRootAndDefersWhenLow(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	rootOutput := filepath.Join(dir, "docker-root-output")
	script := "#!/bin/sh\n[ \"$1\" = info ] && [ \"$2\" = '--format={{.DockerRootDir}}' ] || exit 2\ncat \"$DOCKER_ROOT_OUTPUT\"\n"
	if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootOutput, []byte("/var/lib/docker\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DOCKER_ROOT_OUTPUT", rootOutput)

	freeBytes := int64(2 * 1024 * resource.MiB)
	measureCalls := 0
	r := &runner{
		cfg: config.Config{DockerDataRoot: "/var/lib/docker", DockerRootPath: "/run/intervalis/docker-root", MinimumDockerFreeBytes: 1024 * resource.MiB},
		dockerRootFreeBytes: func(path string) (int64, error) {
			measureCalls++
			if path != "/run/intervalis/docker-root" {
				t.Errorf("measured unexpected Docker root path %q", path)
			}
			return freeBytes, nil
		},
	}
	policy := testAdmissionPolicy()
	applyRunnerStoragePolicy(&policy, r.cfg)
	decisionFor := func() resource.Decision {
		t.Helper()
		snapshot := admissionTestSnapshot()
		r.observeDockerStorage(context.Background(), &snapshot)
		return resource.Decide(snapshot, policy.DefaultRequest(), resource.Reservations{}, policy)
	}
	if got := decisionFor(); !got.Admitted || got.StorageTelemetry != resource.StorageTelemetryAvailable {
		t.Fatalf("sufficient measured space should admit: %+v", got)
	}
	if got := decisionFor(); !got.Admitted || measureCalls != 1 {
		t.Fatalf("fresh storage sample should be reused between bounded measurement cycles: %+v calls=%d", got, measureCalls)
	}
	r.storageCheckedAt = time.Now().Add(-storageCheckInterval)
	freeBytes = 512 * resource.MiB
	if got := decisionFor(); got.Admitted || got.Reason != resource.WaitDockerStorageReserve || got.DockerRootFreeBytes != freeBytes {
		t.Fatalf("low measured space should defer: %+v", got)
	}
	if measureCalls != 2 {
		t.Fatalf("storage measurement calls=%d want 2", measureCalls)
	}

	if err := os.WriteFile(rootOutput, []byte("/var/lib/other\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r.storageCheckedAt = time.Now().Add(-storageCheckInterval)
	if got := decisionFor(); got.Admitted || got.Reason != resource.WaitDockerStorageUnavailable || got.StorageTelemetry != resource.StorageTelemetryInvalid {
		t.Fatalf("mismatched Docker daemon root should fail closed: %+v", got)
	}
	if measureCalls != 2 {
		t.Fatalf("mismatched root was measured; calls=%d want 2", measureCalls)
	}
	if err := os.WriteFile(rootOutput, []byte("/var/lib/docker\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r.storageCheckedAt = time.Now().Add(-storageCheckInterval)
	r.dockerRootFreeBytes = func(string) (int64, error) { return 0, errors.New("synthetic statfs failure") }
	if got := decisionFor(); got.Admitted || got.Reason != resource.WaitDockerStorageUnavailable || got.StorageTelemetry != resource.StorageTelemetryInvalid {
		t.Fatalf("failed filesystem measurement should fail closed: %+v", got)
	}
}

func TestRunnerStorageReservePropagatesToAdmissionPolicy(t *testing.T) {
	policy := testAdmissionPolicy()
	applyRunnerStoragePolicy(&policy, config.Config{MinimumDockerFreeBytes: 768 * resource.MiB})
	if policy.MinimumDockerFreeBytes != 768*resource.MiB {
		t.Fatalf("minimum Docker free bytes=%d want %d", policy.MinimumDockerFreeBytes, 768*resource.MiB)
	}
}

func testAdmissionPolicy() resource.Policy {
	policy, _ := resource.PolicyForProfile("development", true)
	return policy
}

func TestExecutionDisabledWaitIsBounded(t *testing.T) {
	r := &runner{cfg: config.Config{PollInterval: time.Millisecond}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	start := time.Now()
	r.wait(ctx, "execution_disabled")
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("disabled execution recheck did not honor context cancellation: %s", elapsed)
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
