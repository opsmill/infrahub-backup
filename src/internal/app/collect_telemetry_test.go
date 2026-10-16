package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// telemetryBackend scripts the probe and the infrahubctl telemetry export
// exec and the copy-out, and records the cleanup rm, so collectTelemetry can be
// exercised without a real container.
type telemetryBackend struct {
	fakeCollectBackend
	probeErr    error
	probeOutput string
	probes      int
	execErr     error
	execOutput  string
	ranCommands [][]string
	copyContent string
	copiedSrc   string
	copiedDest  string
	rmPaths     []string
}

// ExecContext scripts the probe and the export and records the bounded rm
// cleanup. The probe and the cleanup run through cc.execDump → ExecContext (not
// the unbounded Exec), so both are separated out here rather than counted as
// export runs.
func (b *telemetryBackend) ExecContext(ctx context.Context, timeout time.Duration, service string, command []string, opts *ExecOptions) (string, error) {
	if reflect.DeepEqual(command, telemetryProbeCommand) {
		b.probes++
		return b.probeOutput, b.probeErr
	}
	if len(command) > 0 && command[0] == "rm" {
		b.rmPaths = append(b.rmPaths, command[len(command)-1])
		return "", nil
	}
	b.ranCommands = append(b.ranCommands, command)
	return b.execOutput, b.execErr
}

func (b *telemetryBackend) CopyFromContext(ctx context.Context, timeout time.Duration, service, src, dest string) error {
	b.copiedSrc = src
	b.copiedDest = dest
	return os.WriteFile(dest, []byte(b.copyContent), 0644)
}

func newTelemetryBackend() *telemetryBackend {
	b := &telemetryBackend{fakeCollectBackend: *newFakeCollectBackend()}
	b.replicas["task-worker"] = []Replica{{Service: "task-worker", Container: "task-worker-1"}}
	return b
}

var (
	_ contextExecer  = (*telemetryBackend)(nil)
	_ contextCopier  = (*telemetryBackend)(nil)
	_ collectBackend = (*telemetryBackend)(nil)
)

func TestTelemetryStartDate(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 30, 0, 0, time.UTC)
	tests := []struct {
		name string
		days int
		want string
	}{
		{name: "default window", days: 30, want: "2026-06-10"},
		{name: "custom window", days: 7, want: "2026-07-03"},
		{name: "zero falls back to 30", days: 0, want: "2026-06-10"},
		{name: "negative falls back to 30", days: -5, want: "2026-06-10"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := telemetryStartDate(now, tt.days); got != tt.want {
				t.Errorf("telemetryStartDate(%v, %d) = %q, want %q", now, tt.days, got, tt.want)
			}
		})
	}
}

func TestTelemetryExportCommand(t *testing.T) {
	cmd := telemetryExportCommand("/tmp/export.json", "2026-06-10")
	want := []string{
		"infrahubctl", "telemetry", "export",
		"--output", "/tmp/export.json",
		"--start-date", "2026-06-10",
	}
	if !reflect.DeepEqual(cmd, want) {
		t.Errorf("telemetryExportCommand = %v, want %v", cmd, want)
	}
}

// Two runs against the same deployment must not share the in-container export
// file, or one run's cleanup deletes the other's export before it is copied.
func TestNewTelemetryExportContainerPath_UniquePerRun(t *testing.T) {
	first := newTelemetryExportContainerPath()
	second := newTelemetryExportContainerPath()
	for _, path := range []string{first, second} {
		if !strings.HasPrefix(path, telemetryExportContainerPrefix) || !strings.HasSuffix(path, ".json") {
			t.Errorf("container path %q, want %q<token>.json", path, telemetryExportContainerPrefix)
		}
	}
	if first == second {
		t.Errorf("two runs got the same container path %q", first)
	}
}

// exportOutputArg returns the --output value of a recorded export command.
func exportOutputArg(t *testing.T, command []string) string {
	t.Helper()
	for i, arg := range command {
		if arg == "--output" && i+1 < len(command) {
			return command[i+1]
		}
	}
	t.Fatalf("export command %v has no --output value", command)
	return ""
}

func newTelemetryCC(t *testing.T, backend EnvironmentBackend, opts CollectOptions) *collectContext {
	t.Helper()
	return &collectContext{ctx: context.Background(), backend: backend, bundleDir: t.TempDir(), opts: opts}
}

func TestCollectTelemetry_Success(t *testing.T) {
	backend := newTelemetryBackend()
	backend.copyContent = `{"snapshots":[{"version":"1.5.2"}]}`
	cc := newTelemetryCC(t, backend, CollectOptions{TelemetryDays: 7})

	if err := collectTelemetry(cc); err != nil {
		t.Fatalf("collectTelemetry failed: %v", err)
	}

	// The probe ran once, then the export ran with the fixed structure and an
	// ISO-date --start-date.
	if backend.probes != 1 {
		t.Errorf("probe ran %d times, want 1", backend.probes)
	}
	if len(backend.ranCommands) != 1 {
		t.Fatalf("ran %d commands %v, want exactly the export", len(backend.ranCommands), backend.ranCommands)
	}
	got := backend.ranCommands[0]
	containerPath := exportOutputArg(t, got)
	if !strings.HasPrefix(containerPath, telemetryExportContainerPrefix) {
		t.Errorf("export --output = %q, want a path under %q", containerPath, telemetryExportContainerPrefix)
	}
	wantPrefix := []string{"infrahubctl", "telemetry", "export", "--output", containerPath, "--start-date"}
	if len(got) != len(wantPrefix)+1 {
		t.Fatalf("export command = %v, want the fixed prefix plus a start-date value", got)
	}
	for i, arg := range wantPrefix {
		if got[i] != arg {
			t.Errorf("export command[%d] = %q, want %q", i, got[i], arg)
		}
	}
	if _, err := time.Parse(telemetryStartDateLayout, got[len(got)-1]); err != nil {
		t.Errorf("--start-date %q is not an ISO 8601 date: %v", got[len(got)-1], err)
	}

	// The export was copied out of the path it was written to into the bundle.
	if backend.copiedSrc != containerPath {
		t.Errorf("copied from %q, want %q", backend.copiedSrc, containerPath)
	}
	exportPath := filepath.Join(cc.bundleDir, telemetryBundleDir, telemetryExportFilename)
	data, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatalf("telemetry export missing from bundle: %v", err)
	}
	if string(data) != backend.copyContent {
		t.Errorf("export content = %q, want %q", data, backend.copyContent)
	}

	// The in-container export file is cleaned up.
	if !reflect.DeepEqual(backend.rmPaths, []string{containerPath}) {
		t.Errorf("cleanup rm paths = %v, want [%q]", backend.rmPaths, containerPath)
	}

	// A successful export leaves no failure record.
	if _, statErr := os.Stat(dumpFailurePath(exportPath)); !os.IsNotExist(statErr) {
		t.Errorf("a failure record was staged despite the export succeeding (stat err: %v)", statErr)
	}
}

func TestCollectTelemetry_ExportFailureSkips(t *testing.T) {
	tests := []struct {
		name       string
		execOutput string
		execErr    error
		wantReason string
		wantErrTxt string
	}{
		{
			name:       "no snapshots degrades to a friendly skip",
			execOutput: "No telemetry snapshots found.",
			execErr:    fmt.Errorf("exit status 2"),
			wantReason: "no telemetry snapshots found in the requested window",
			wantErrTxt: "No telemetry snapshots found.",
		},
		{
			name:       "other CLI error keeps the reported line",
			execOutput: "Usage: infrahubctl telemetry [OPTIONS]\nError: No such command 'export'.",
			execErr:    fmt.Errorf("exit status 2"),
			wantReason: "infrahubctl telemetry export could not be run: Error: No such command 'export'.",
			wantErrTxt: "No such command",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := newTelemetryBackend()
			backend.execOutput = tt.execOutput
			backend.execErr = tt.execErr
			cc := newTelemetryCC(t, backend, CollectOptions{TelemetryDays: 30})

			err := collectTelemetry(cc)

			// A failing export degrades to skipped, not failed.
			var skip *collectSkipError
			if !errors.As(err, &skip) {
				t.Fatalf("collectTelemetry returned %v, want a *collectSkipError", err)
			}
			if skip.reason != tt.wantReason {
				t.Errorf("skip reason = %q, want %q", skip.reason, tt.wantReason)
			}

			// The failure record holds the command, the error, and the CLI's
			// combined output, like every other failed dump; no export.json
			// is staged.
			exportPath := filepath.Join(cc.bundleDir, telemetryBundleDir, telemetryExportFilename)
			errData, readErr := os.ReadFile(dumpFailurePath(exportPath))
			if readErr != nil {
				t.Fatalf("telemetry failure record missing from bundle: %v", readErr)
			}
			for _, want := range []string{"command: infrahubctl telemetry export", "error: exit status 2", tt.wantErrTxt} {
				if !strings.Contains(string(errData), want) {
					t.Errorf("failure record = %q, want it to contain %q", errData, want)
				}
			}
			if _, statErr := os.Stat(exportPath); !os.IsNotExist(statErr) {
				t.Errorf("a telemetry-export.json was staged despite the export failing (stat err: %v)", statErr)
			}

			// Cleanup still runs on the failure path, through the bounded
			// path, against the file the export was told to write.
			containerPath := exportOutputArg(t, backend.ranCommands[0])
			if !reflect.DeepEqual(backend.rmPaths, []string{containerPath}) {
				t.Errorf("cleanup rm paths = %v, want [%q]", backend.rmPaths, containerPath)
			}
		})
	}
}

// telemetryTimeoutBackend times out the export exec (the probe succeeds),
// proving an export timeout also degrades to skipped with the timeout surfaced
// in the reason.
type telemetryTimeoutBackend struct {
	telemetryBackend
	timeout time.Duration
}

func (b *telemetryTimeoutBackend) ExecContext(ctx context.Context, timeout time.Duration, service string, command []string, opts *ExecOptions) (string, error) {
	if reflect.DeepEqual(command, telemetryProbeCommand) {
		return "", nil
	}
	return "", &timeoutError{timeout: b.timeout}
}

var _ contextExecer = (*telemetryTimeoutBackend)(nil)

func TestCollectTelemetry_TimeoutSkips(t *testing.T) {
	iops := NewInfrahubOps()
	backend := &telemetryTimeoutBackend{
		telemetryBackend: *newTelemetryBackend(),
		timeout:          collectTransferTimeout,
	}
	outputDir := filepath.Join(t.TempDir(), "bundles")
	opts := CollectOptions{OutputDir: outputDir, LogLines: 100000, TelemetryDays: 30}

	if err := iops.runCollectPlan(backend, opts, []collector{telemetryCollector()}); err != nil {
		t.Fatalf("runCollectPlan failed: %v", err)
	}

	manifest, _ := extractBundleManifest(t, findArchive(t, outputDir))
	if len(manifest.Collectors) != 1 {
		t.Fatalf("manifest has %d entries %+v, want 1", len(manifest.Collectors), manifest.Collectors)
	}
	got := manifest.Collectors[0]
	if got.Name != "telemetry" || got.Status != collectorStatusSkipped {
		t.Fatalf("collector result = %+v, want telemetry skipped", got)
	}
	if !strings.Contains(got.Reason, "timed out after 300s") {
		t.Errorf("skip reason = %q, want it to surface the timeout", got.Reason)
	}
}

// replicaFSBackend models a scaled task-worker whose containers each have their
// own filesystem: the export writes its file only into the container it runs
// in, and a copy finds the file only there. Service-level calls resolve the way
// Docker Compose does on a scaled service — `docker compose exec` to the
// lowest-numbered running container, `docker compose cp` to the first
// container the daemon lists (the newest) — so a collector that mixes
// service-level exec and copy loses the export.
type replicaFSBackend struct {
	fakeCollectBackend
	files map[string]map[string]string // container name → in-container path → content
	calls []string                     // "<step> <container>" in call order
}

func newReplicaFSBackend(replicas ...Replica) *replicaFSBackend {
	b := &replicaFSBackend{fakeCollectBackend: *newFakeCollectBackend(), files: map[string]map[string]string{}}
	b.replicas["task-worker"] = replicas
	for _, replica := range replicas {
		b.files[replica.Container] = map[string]string{}
	}
	return b
}

func (b *replicaFSBackend) run(container string, command []string) (string, error) {
	switch {
	case reflect.DeepEqual(command, telemetryProbeCommand):
		b.calls = append(b.calls, "probe "+container)
	case len(command) > 0 && command[0] == "rm":
		b.calls = append(b.calls, "rm "+container)
		delete(b.files[container], command[len(command)-1])
	case len(command) > 0 && command[0] == "infrahubctl":
		b.calls = append(b.calls, "export "+container)
		output := slices.Index(command, "--output")
		if output < 0 || output+1 >= len(command) {
			return "", fmt.Errorf("export command %v has no --output path", command)
		}
		b.files[container][command[output+1]] = `{"snapshots":[]}`
	default:
		return "", fmt.Errorf("unexpected command %v", command)
	}
	return "", nil
}

func (b *replicaFSBackend) copy(container, src, dest string) error {
	b.calls = append(b.calls, "copy "+container)
	content, ok := b.files[container][src]
	if !ok {
		return fmt.Errorf("could not find the file %s in container %s", src, container)
	}
	return os.WriteFile(dest, []byte(content), 0644)
}

func (b *replicaFSBackend) ExecContext(ctx context.Context, timeout time.Duration, service string, command []string, opts *ExecOptions) (string, error) {
	replicas := b.replicas[service]
	return b.run(replicas[0].Container, command)
}

func (b *replicaFSBackend) CopyFromContext(ctx context.Context, timeout time.Duration, service, src, dest string) error {
	replicas := b.replicas[service]
	return b.copy(replicas[len(replicas)-1].Container, src, dest)
}

func (b *replicaFSBackend) ExecReplica(ctx context.Context, timeout time.Duration, replica Replica, command []string) (string, error) {
	return b.run(replica.Container, command)
}

func (b *replicaFSBackend) CopyFromReplica(ctx context.Context, timeout time.Duration, replica Replica, src, dest string) error {
	return b.copy(replica.Container, src, dest)
}

var (
	_ contextExecer  = (*replicaFSBackend)(nil)
	_ contextCopier  = (*replicaFSBackend)(nil)
	_ replicaExecer  = (*replicaFSBackend)(nil)
	_ replicaCopier  = (*replicaFSBackend)(nil)
	_ collectBackend = (*replicaFSBackend)(nil)
)

func TestCollectTelemetry_ScaledServiceRunsOnOneReplica(t *testing.T) {
	backend := newReplicaFSBackend(
		Replica{Service: "task-worker", Container: "proj-task-worker-1"},
		Replica{Service: "task-worker", Container: "proj-task-worker-2"},
	)
	cc := newTelemetryCC(t, backend, CollectOptions{TelemetryDays: 30})

	if err := collectTelemetry(cc); err != nil {
		t.Fatalf("collectTelemetry failed on a 2-replica task-worker: %v", err)
	}

	// The probe, the export, the copy-out and the cleanup all target the same
	// container.
	want := []string{"probe proj-task-worker-1", "export proj-task-worker-1", "copy proj-task-worker-1", "rm proj-task-worker-1"}
	if !reflect.DeepEqual(backend.calls, want) {
		t.Errorf("calls = %v, want %v", backend.calls, want)
	}
	if _, err := os.Stat(filepath.Join(cc.bundleDir, telemetryBundleDir, telemetryExportFilename)); err != nil {
		t.Errorf("telemetry export missing from bundle: %v", err)
	}
	for container, files := range backend.files {
		if len(files) != 0 {
			t.Errorf("container %s still holds %v after cleanup", container, files)
		}
	}
}

func TestCollectTelemetry_NoReplicaFails(t *testing.T) {
	backend := newTelemetryBackend()
	backend.replicas["task-worker"] = nil
	cc := newTelemetryCC(t, backend, CollectOptions{TelemetryDays: 30})

	err := collectTelemetry(cc)

	// With no replica to run in there is nothing to export from: the collector
	// fails rather than skipping, and runs no command.
	var skip *collectSkipError
	if err == nil || errors.As(err, &skip) {
		t.Fatalf("collectTelemetry returned %v, want a failure", err)
	}
	if len(backend.ranCommands) != 0 || len(backend.rmPaths) != 0 {
		t.Errorf("ran commands %v and cleanup %v, want none", backend.ranCommands, backend.rmPaths)
	}
}

func TestPickTelemetryReplica(t *testing.T) {
	tests := []struct {
		name     string
		replicas []Replica
		want     string
	}{
		{
			name: "first replica when every replica is running",
			replicas: []Replica{
				{Service: "task-worker", Container: "proj-task-worker-1"},
				{Service: "task-worker", Container: "proj-task-worker-2"},
			},
			want: "proj-task-worker-1",
		},
		{
			name: "a stopped docker container is passed over",
			replicas: []Replica{
				{Service: "task-worker", Container: "proj-task-worker-1", Stopped: true},
				{Service: "task-worker", Container: "proj-task-worker-2"},
			},
			want: "proj-task-worker-2",
		},
		{
			name: "the task-worker container wins over a sidecar sorted before it",
			replicas: []Replica{
				{Service: "task-worker", Pod: "task-worker-abc", Container: "envoy"},
				{Service: "task-worker", Pod: "task-worker-abc", Container: "infrahub-task-worker"},
			},
			want: "infrahub-task-worker",
		},
		{
			name: "first replica when no container is named after the service",
			replicas: []Replica{
				{Service: "task-worker", Pod: "worker-abc", Container: "worker-a"},
				{Service: "task-worker", Pod: "worker-def", Container: "worker-b"},
			},
			want: "worker-a",
		},
		{
			name: "first replica when every replica is stopped",
			replicas: []Replica{
				{Service: "task-worker", Container: "proj-task-worker-1", Stopped: true},
				{Service: "task-worker", Container: "proj-task-worker-2", Stopped: true},
			},
			want: "proj-task-worker-1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pickTelemetryReplica(tt.replicas); got.Container != tt.want {
				t.Errorf("pickTelemetryReplica() = %+v, want container %q", got, tt.want)
			}
		})
	}
}

// TestCollectTelemetry_ProbeFailureFails covers a container the tool cannot run
// commands in: an exec the API server refuses, or a probe that times out. Unlike
// a failing export, that is recorded as failed, with what kubectl reported in
// the reason, and the export never runs.
func TestCollectTelemetry_ProbeFailureFails(t *testing.T) {
	forbidden := `Error from server (Forbidden): pods "task-worker-0" is forbidden: User "system:serviceaccount:infrahub:infrahub-collect" cannot create resource "pods/exec" in API group "" in the namespace "infrahub"`
	tests := []struct {
		name        string
		probeOutput string
		probeErr    error
		wantReason  string
	}{
		{
			name:        "refused exec keeps the API server's message",
			probeOutput: forbidden,
			probeErr:    fmt.Errorf("exit status 1"),
			wantReason:  "cannot run commands in the task-worker container: exit status 1: " + forbidden,
		},
		{
			name:       "probe timeout collapses to the bare timeout reason",
			probeErr:   &timeoutError{timeout: collectExecTimeout},
			wantReason: "timed out after 60s",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			iops := NewInfrahubOps()
			backend := newTelemetryBackend()
			backend.probeOutput = tt.probeOutput
			backend.probeErr = tt.probeErr
			outputDir := filepath.Join(t.TempDir(), "bundles")
			opts := CollectOptions{OutputDir: outputDir, LogLines: 100000, TelemetryDays: 30}

			if err := iops.runCollectPlan(backend, opts, []collector{telemetryCollector()}); err != nil {
				t.Fatalf("runCollectPlan failed: %v", err)
			}

			manifest, extracted := extractBundleManifest(t, findArchive(t, outputDir))
			if len(manifest.Collectors) != 1 {
				t.Fatalf("manifest has %d entries %+v, want 1", len(manifest.Collectors), manifest.Collectors)
			}
			got := manifest.Collectors[0]
			if got.Name != "telemetry" || got.Status != collectorStatusFailed {
				t.Fatalf("collector result = %+v, want telemetry failed", got)
			}
			if got.Reason != tt.wantReason {
				t.Errorf("failure reason = %q, want %q", got.Reason, tt.wantReason)
			}

			// Nothing ran past the probe: no export, no cleanup, no staged
			// export, and no export failure record (no export was attempted).
			if len(backend.ranCommands) != 0 {
				t.Errorf("export ran despite the failed probe: %v", backend.ranCommands)
			}
			if len(backend.rmPaths) != 0 {
				t.Errorf("cleanup ran despite nothing being written: %v", backend.rmPaths)
			}
			exportPath := filepath.Join(extracted, "bundle", telemetryBundleDir, telemetryExportFilename)
			if _, statErr := os.Stat(exportPath); !os.IsNotExist(statErr) {
				t.Errorf("bundle contains %s despite the failed probe (stat err: %v)", telemetryExportFilename, statErr)
			}
			if _, statErr := os.Stat(dumpFailurePath(exportPath)); !os.IsNotExist(statErr) {
				t.Errorf("bundle contains an export failure record despite no export running (stat err: %v)", statErr)
			}
		})
	}
}

// A timeout produces no output at all; the bundle must still record the
// attempt rather than leave the export missing with no explanation.
func TestCollectTelemetry_TimeoutWritesFailureRecord(t *testing.T) {
	backend := &telemetryTimeoutBackend{
		telemetryBackend: *newTelemetryBackend(),
		timeout:          collectTransferTimeout,
	}
	cc := newTelemetryCC(t, backend, CollectOptions{TelemetryDays: 30})

	var skip *collectSkipError
	if err := collectTelemetry(cc); !errors.As(err, &skip) {
		t.Fatalf("collectTelemetry returned %v, want a *collectSkipError", err)
	}

	exportPath := filepath.Join(cc.bundleDir, telemetryBundleDir, telemetryExportFilename)
	errData, err := os.ReadFile(dumpFailurePath(exportPath))
	if err != nil {
		t.Fatalf("telemetry failure record missing after a timeout: %v", err)
	}
	for _, want := range []string{"command: infrahubctl telemetry export", "timed out after 300s"} {
		if !strings.Contains(string(errData), want) {
			t.Errorf("failure record = %q, want it to contain %q", errData, want)
		}
	}
}
