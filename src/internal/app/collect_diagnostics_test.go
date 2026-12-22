package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCollectPlanOrdering(t *testing.T) {
	iops := NewInfrahubOps()
	plan := iops.collectPlan(CollectOptions{})

	want := []string{
		"logs/infrahub-server",
		"logs/task-worker",
		"logs/database",
		"logs/message-queue",
		"logs/cache",
		"logs/task-manager",
		"logs/task-manager-db",
		"logs/task-manager-background-svc",
		"database-logs",
		"message-queue-status",
		"cache-status",
		"task-worker-state",
		"task-manager-state",
		"server-info",
		"telemetry",
		"traces",
		"metrics",
		// Opt-in extras stay last: the benchmark generates load, and the
		// include-backup collector may stop/restart application containers
		// (inherited backup behavior), so backup stays last of all.
		"benchmark",
		"backup",
	}

	if len(plan) != len(want) {
		names := make([]string, len(plan))
		for i, c := range plan {
			names[i] = c.name
		}
		t.Fatalf("plan has %d collectors %v, want %d %v", len(plan), names, len(want), want)
	}
	for i, name := range want {
		if plan[i].name != name {
			t.Errorf("plan[%d].name = %q, want %q", i, plan[i].name, name)
		}
		if plan[i].run == nil {
			t.Errorf("plan[%d] (%s) has no run function", i, name)
		}
	}

	// Every service-bound collector must carry an absent-service skip
	// precondition; metrics applies to the whole deployment and has none.
	for i, c := range plan {
		wantSkip := c.name != "metrics"
		if (c.skip != nil) != wantSkip {
			t.Errorf("plan[%d] (%s) skip precondition presence = %v, want %v", i, c.name, c.skip != nil, wantSkip)
		}
	}
}

func TestSkipWhenServiceAbsent(t *testing.T) {
	tests := []struct {
		name       string
		cc         *collectContext
		service    string
		wantSkip   bool
		wantReason string
	}{
		{
			name:       "service with replicas is not skipped",
			cc:         &collectContext{backend: newFakeCollectBackend()},
			service:    "infrahub-server",
			wantSkip:   false,
			wantReason: "",
		},
		{
			name:       "service without replicas is skipped",
			cc:         &collectContext{backend: newFakeCollectBackend()},
			service:    "task-manager-background-svc",
			wantSkip:   true,
			wantReason: "service not deployed",
		},
		{
			name:       "backend without collect primitives defers to run",
			cc:         &collectContext{backend: &bareBackend{name: "docker"}},
			service:    "cache",
			wantSkip:   false,
			wantReason: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			skip, reason := skipWhenServiceAbsent(tt.service)(tt.cc)
			if skip != tt.wantSkip || reason != tt.wantReason {
				t.Errorf("skipWhenServiceAbsent(%q) = (%v, %q), want (%v, %q)",
					tt.service, skip, reason, tt.wantSkip, tt.wantReason)
			}
		})
	}
}

func TestMessageQueueDumps(t *testing.T) {
	dumps := messageQueueDumps()

	wantFiles := []string{
		"queues.txt", "exchanges.txt", "bindings.txt",
		"connections.txt", "channels.txt", "status.txt", "environment.txt",
	}
	if len(dumps) != len(wantFiles) {
		t.Fatalf("messageQueueDumps() has %d dumps, want %d", len(dumps), len(wantFiles))
	}

	masked := map[string]bool{"status.txt": true, "environment.txt": true}
	for i, dump := range dumps {
		if dump.filename != wantFiles[i] {
			t.Errorf("dumps[%d].filename = %q, want %q", i, dump.filename, wantFiles[i])
		}
		if dump.command[0] != "rabbitmqctl" {
			t.Errorf("dumps[%d] (%s) command = %v, want a rabbitmqctl invocation", i, dump.filename, dump.command)
		}
		if masked[dump.filename] {
			if dump.mask == nil {
				t.Errorf("dumps[%d] (%s) has no mask, want Erlang-config masking (research R5)", i, dump.filename)
				continue
			}
			got := dump.mask(`{default_pass,<<"guest">>}`)
			if want := "{default_pass," + maskedValue + "}"; got != want {
				t.Errorf("dumps[%d] (%s) mask output = %q, want %q", i, dump.filename, got, want)
			}
		} else if dump.mask != nil {
			t.Errorf("dumps[%d] (%s) is masked, want raw output", i, dump.filename)
		}
	}
}

func TestCacheDumps(t *testing.T) {
	dumps := cacheDumps()

	wantFiles := []string{"info.txt", "clients.txt", "config.txt", "slowlog.txt", "dbsize.txt"}
	if len(dumps) != len(wantFiles) {
		t.Fatalf("cacheDumps() has %d dumps, want %d", len(dumps), len(wantFiles))
	}

	for i, dump := range dumps {
		if dump.filename != wantFiles[i] {
			t.Errorf("dumps[%d].filename = %q, want %q", i, dump.filename, wantFiles[i])
		}
		if dump.command[0] != "redis-cli" {
			t.Errorf("dumps[%d] (%s) command = %v, want a redis-cli invocation", i, dump.filename, dump.command)
		}
		if dump.filename == "config.txt" {
			if dump.mask == nil {
				t.Errorf("config.txt has no mask, want key/value-pair masking (research R5)")
				continue
			}
			got := dump.mask("requirepass\nhunter2")
			if want := "requirepass\n" + maskedValue; got != want {
				t.Errorf("config.txt mask output = %q, want %q", got, want)
			}
		} else if dump.mask != nil {
			t.Errorf("dumps[%d] (%s) is masked, want raw output", i, dump.filename)
		}
	}
}

func TestTaskWorkerDumps(t *testing.T) {
	dumps := taskWorkerDumps()

	wantFiles := []string{"version.txt", "config.txt", "work-pools.txt"}
	if len(dumps) != len(wantFiles) {
		t.Fatalf("taskWorkerDumps() has %d dumps, want %d", len(dumps), len(wantFiles))
	}

	for i, dump := range dumps {
		if dump.filename != wantFiles[i] {
			t.Errorf("dumps[%d].filename = %q, want %q", i, dump.filename, wantFiles[i])
		}
		if dump.command[0] != "prefect" {
			t.Errorf("dumps[%d] (%s) command = %v, want a prefect invocation", i, dump.filename, dump.command)
		}
	}

	// The worker configuration can carry Prefect API credentials.
	config := dumps[1]
	if config.mask == nil {
		t.Fatal("config.txt has no mask, want env-style masking (research R5)")
	}
	got := config.mask("PREFECT_API_KEY='abc123'")
	if want := "PREFECT_API_KEY=" + maskedValue; got != want {
		t.Errorf("config.txt mask output = %q, want %q", got, want)
	}
}

func TestPrefectServerCommand(t *testing.T) {
	cmd := prefectServerCommand("prefect", "work-pool", "ls")

	if len(cmd) != 7 {
		t.Fatalf("prefectServerCommand produced %d elements %v, want 7", len(cmd), cmd)
	}
	if cmd[0] != "sh" || cmd[1] != "-c" {
		t.Errorf("command prefix = %v, want a sh -c wrapper", cmd[:2])
	}
	script := cmd[2]
	if !strings.Contains(script, `${PREFECT_API_URL:-`+prefectServerAPIFallback+`}`) {
		t.Errorf("wrapper script %q does not default PREFECT_API_URL to %s", script, prefectServerAPIFallback)
	}
	if !strings.Contains(script, `exec "$@"`) {
		t.Errorf("wrapper script %q does not exec the wrapped command", script)
	}
	wantTail := []string{"sh", "prefect", "work-pool", "ls"}
	for i, arg := range wantTail {
		if cmd[3+i] != arg {
			t.Errorf("cmd[%d] = %q, want %q", 3+i, cmd[3+i], arg)
		}
	}
}

// TestTaskManagerQueryCommand covers which container gets the localhost
// default. In a task-worker of Infrahub 1.13 and later the variable is not set
// and Infrahub derives the URL itself, so a default there would send the
// query to the worker instead of the task manager.
func TestTaskManagerQueryCommand(t *testing.T) {
	t.Run("leaves a task-worker to its own configuration", func(t *testing.T) {
		got := taskManagerQueryCommand("task-worker", "prefect", "work-pool", "ls")

		want := []string{"prefect", "work-pool", "ls"}
		if !equalStrings(got, want) {
			t.Errorf("taskManagerQueryCommand(task-worker) = %v, want %v", got, want)
		}
	})

	t.Run("defaults to the local API inside the task-manager", func(t *testing.T) {
		got := taskManagerQueryCommand("task-manager", "prefect", "work-pool", "ls")

		want := prefectServerCommand("prefect", "work-pool", "ls")
		if !equalStrings(got, want) {
			t.Errorf("taskManagerQueryCommand(task-manager) = %v, want %v", got, want)
		}
		if !strings.Contains(got[2], prefectServerAPIFallback) {
			t.Errorf("wrapper script %q does not default to %s", got[2], prefectServerAPIFallback)
		}
	})
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestTaskManagerDumps(t *testing.T) {
	dumps := taskManagerDumps("task-manager")

	// Only `flow-run ls` accepts --output json, so the flow-run dumps are JSON
	// and every other list command stays plain text.
	want := []struct {
		file string
		json bool
	}{
		{"work-pools.txt", false},
		{"work-queues.txt", false},
		{"flow-runs.json", true},
		{"flow-runs-pending-running.json", true},
		{"task-runs-pending-running.txt", false},
		{"automations.txt", false},
	}
	if len(dumps) != len(want) {
		t.Fatalf("taskManagerDumps() has %d dumps, want %d", len(dumps), len(want))
	}

	// The same dumps run unwrapped in a task-worker, which must not get the
	// localhost default.
	for i, dump := range taskManagerDumps("task-worker") {
		if dump.filename != want[i].file {
			t.Errorf("task-worker dumps[%d].filename = %q, want %q", i, dump.filename, want[i].file)
		}
		if dump.command[0] != "prefect" {
			t.Errorf("task-worker dumps[%d] (%s) command = %v, want an unwrapped prefect invocation", i, dump.filename, dump.command)
		}
	}

	for i, dump := range dumps {
		if dump.filename != want[i].file {
			t.Errorf("dumps[%d].filename = %q, want %q", i, dump.filename, want[i].file)
		}
		if dump.command[0] != "sh" || !contains(dump.command, "prefect") {
			t.Errorf("dumps[%d] (%s) command = %v, want a wrapped prefect invocation", i, dump.filename, dump.command)
		}
		// The .json dumps must request JSON output; the .txt dumps must not
		// (their CLI commands have no --output option).
		if got := jsonRequested(dump.command); got != want[i].json {
			t.Errorf("dumps[%d] (%s) JSON output = %v, want %v", i, dump.filename, got, want[i].json)
		}
	}

	// The pending/running dumps must filter both flow runs and task runs on the
	// in-flight state types; every other dump is unfiltered.
	byFile := map[string][]string{}
	for _, dump := range dumps {
		byFile[dump.filename] = dump.command
	}
	for _, tc := range []struct{ file, resource string }{
		{"flow-runs-pending-running.json", "flow-run"},
		{"task-runs-pending-running.txt", "task-run"},
	} {
		command := byFile[tc.file]
		if !contains(command, tc.resource) || !contains(command, "ls") {
			t.Errorf("%s command = %v, want a %q ls invocation", tc.file, command, tc.resource)
		}
		for _, state := range []string{"PENDING", "RUNNING"} {
			if !stateTypeFiltered(command, state) {
				t.Errorf("%s command = %v, want --state-type %s", tc.file, command, state)
			}
		}
	}
}

// jsonRequested reports whether command selects JSON output (`--output json`).
func jsonRequested(command []string) bool {
	for i := 0; i+1 < len(command); i++ {
		if command[i] == "--output" && command[i+1] == "json" {
			return true
		}
	}
	return false
}

// stateTypeFiltered reports whether command contains a `--state-type <state>`
// pair.
func stateTypeFiltered(command []string, state string) bool {
	for i := 0; i+1 < len(command); i++ {
		if command[i] == "--state-type" && command[i+1] == state {
			return true
		}
	}
	return false
}

func TestServerAPITargets(t *testing.T) {
	targets := serverAPITargets()

	want := []struct {
		filename string
		path     string
		masked   bool
	}{
		{"info.json", "/api/info", false},
		{"config.json", "/api/config", true},
		{"schema.json", "/api/schema", false},
	}
	if len(targets) != len(want) {
		t.Fatalf("serverAPITargets() has %d targets, want %d", len(targets), len(want))
	}

	for i, tt := range want {
		target := targets[i]
		if target.filename != tt.filename || target.path != tt.path {
			t.Errorf("targets[%d] = {%q %q}, want {%q %q}", i, target.filename, target.path, tt.filename, tt.path)
		}
		if (target.mask != nil) != tt.masked {
			t.Errorf("targets[%d] (%s) mask presence = %v, want %v", i, tt.filename, target.mask != nil, tt.masked)
			continue
		}
		if tt.masked {
			got := target.mask(`{"security":{"secret_key":"abc123"}}`)
			if strings.Contains(got, "abc123") || !strings.Contains(got, maskedValue) {
				t.Errorf("config mask output %q still leaks the secret", got)
			}
		}
	}
}

func TestServerAPIFetchCommand(t *testing.T) {
	url := "http://infrahub-server:8000/api/config"
	cmd := serverAPIFetchCommand(url)

	if len(cmd) != 4 || cmd[0] != "python" || cmd[1] != "-c" {
		t.Fatalf("serverAPIFetchCommand = %v, want a python -c invocation with the URL argument", cmd)
	}
	if cmd[3] != url {
		t.Errorf("URL argument = %q, want %q", cmd[3], url)
	}
	script := cmd[2]
	for _, fragment := range []string{"httpx", "sys.argv[1]", "resp.status_code >= 400", "sys.exit(1)"} {
		if !strings.Contains(script, fragment) {
			t.Errorf("fetch script missing %q:\n%s", fragment, script)
		}
	}
}

func TestServerGraphQLFetchCommand(t *testing.T) {
	address := "http://infrahub-server:8000"
	cmd := serverGraphQLFetchCommand(address, infrahubStatusQuery)

	if len(cmd) != 5 || cmd[0] != "python" || cmd[1] != "-c" {
		t.Fatalf("serverGraphQLFetchCommand = %v, want a python -c invocation with address and query arguments", cmd)
	}
	if cmd[3] != address {
		t.Errorf("address argument = %q, want %q", cmd[3], address)
	}
	if cmd[4] != infrahubStatusQuery {
		t.Errorf("query argument = %q, want the InfrahubStatus query", cmd[4])
	}
	script := cmd[2]
	// The query runs through the bundled Infrahub SDK, which resolves the
	// /graphql endpoint and auth header; the token comes from the container env,
	// and any failure exits non-zero so the collector records it.
	for _, fragment := range []string{"infrahub_sdk", "InfrahubClientSync", "execute_graphql", "sys.argv[1]", "sys.argv[2]", "INFRAHUB_API_TOKEN", "sys.exit(1)"} {
		if !strings.Contains(script, fragment) {
			t.Errorf("GraphQL fetch script missing %q:\n%s", fragment, script)
		}
	}
	// The SDK builds the endpoint and sends auth; the collector must not hardcode
	// an httpx POST or the endpoint path.
	if strings.Contains(script, "httpx") {
		t.Errorf("GraphQL fetch script should use the Infrahub SDK, not httpx:\n%s", script)
	}
	if strings.Contains(strings.Join(cmd, " "), "/graphql") {
		t.Errorf("command should pass the bare base address; the SDK appends /graphql:\n%v", cmd)
	}
	if !strings.Contains(infrahubStatusQuery, "InfrahubStatus") || !strings.Contains(infrahubStatusQuery, "schema_hash_synced") {
		t.Errorf("infrahubStatusQuery does not request InfrahubStatus.summary.schema_hash_synced:\n%s", infrahubStatusQuery)
	}
}

func TestStripKubectlExecNotices(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{
			name:   "no notice passes through trimmed",
			output: "  http://infrahub-server:8000\n",
			want:   "http://infrahub-server:8000",
		},
		{
			// The reported bug: the notice merged ahead of the value left a
			// newline embedded in the URL httpx was given.
			name:   "strips the defaulted-container notice ahead of the value",
			output: "Defaulted container \"task-worker\" out of: task-worker, task-worker-init\nhttp://infrahub-server:8000",
			want:   "http://infrahub-server:8000",
		},
		{
			name:   "strips the notice ahead of a version string",
			output: "Defaulted container \"infrahub-server\" out of: infrahub-server, init\n1.2.3",
			want:   "1.2.3",
		},
		{
			name:   "empty output stays empty",
			output: "",
			want:   "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stripKubectlExecNotices(tt.output); got != tt.want {
				t.Errorf("stripKubectlExecNotices(%q) = %q, want %q", tt.output, got, tt.want)
			}
		})
	}
}

func TestServerPackagesCommand(t *testing.T) {
	cmd := serverPackagesCommand()

	if len(cmd) != 3 || cmd[0] != "python" || cmd[1] != "-c" {
		t.Fatalf("serverPackagesCommand = %v, want a python -c invocation", cmd)
	}
	script := cmd[2]
	// The whole point of the fix: list via the venv's python + stdlib metadata,
	// never `pip list` (which resolves to a base interpreter in a uv venv).
	if strings.Contains(script, "pip") {
		t.Errorf("packages script must not shell out to pip:\n%s", script)
	}
	for _, fragment := range []string{"importlib.metadata", "distributions()", "dist.version"} {
		if !strings.Contains(script, fragment) {
			t.Errorf("packages script missing %q:\n%s", fragment, script)
		}
	}
}

// timeoutExecBackend is a collect backend whose bounded exec always times out,
// used to prove a command timeout survives a real aggregating collector's
// string aggregation and reaches the manifest as the bare contract reason
// (FIX-4).
type timeoutExecBackend struct {
	fakeCollectBackend
	timeout time.Duration
}

func (b *timeoutExecBackend) ExecContext(ctx context.Context, timeout time.Duration, service string, command []string, opts *ExecOptions) (string, error) {
	return "", &timeoutError{timeout: b.timeout}
}

var _ contextExecer = (*timeoutExecBackend)(nil)

// TestAggregatingCollector_TimeoutReasonSurvivesAggregation drives the real
// message-queue collector (execDumpCollector → runExecDumps → execDumpsInto)
// against a backend whose exec times out, and asserts the manifest reason is
// exactly the CLI contract's bare "timed out after 60s" — not a verbose
// composite (FIX-4).
func TestAggregatingCollector_TimeoutReasonSurvivesAggregation(t *testing.T) {
	iops := NewInfrahubOps()
	backend := &timeoutExecBackend{
		fakeCollectBackend: *newFakeCollectBackend(),
		timeout:            collectExecTimeout,
	}
	// message-queue must have a replica so the collector runs instead of being
	// skipped as not deployed.
	backend.replicas["message-queue"] = []Replica{{Service: "message-queue", Container: "message-queue-1"}}
	outputDir := filepath.Join(t.TempDir(), "bundles")
	opts := CollectOptions{OutputDir: outputDir, LogLines: 100000}

	if err := iops.runCollectPlan(backend, opts, []collector{messageQueueCollector()}); err != nil {
		t.Fatalf("runCollectPlan failed: %v", err)
	}

	manifest, _ := extractBundleManifest(t, findArchive(t, outputDir))
	if len(manifest.Collectors) != 1 {
		t.Fatalf("manifest has %d entries %+v, want 1", len(manifest.Collectors), manifest.Collectors)
	}
	want := CollectorResult{Name: "message-queue-status", Status: collectorStatusFailed, Reason: "timed out after 60s"}
	if manifest.Collectors[0] != want {
		t.Errorf("collector result = %+v, want %+v (bare timeout reason per contracts/cli.md, FIX-4)", manifest.Collectors[0], want)
	}
}

// copyRecordingBackend records the source paths passed to CopyFromContext and
// scripts the Neo4j log-directory listing, exercising collectDatabaseLogs
// without a real container (FIX-T2, FIX-7).
type copyRecordingBackend struct {
	bareBackend
	copied   []string
	logFiles string
}

func (b *copyRecordingBackend) CopyFromContext(ctx context.Context, timeout time.Duration, service, src, dest string) error {
	b.copied = append(b.copied, src)
	return nil
}

func (b *copyRecordingBackend) ExecContext(ctx context.Context, timeout time.Duration, service string, command []string, opts *ExecOptions) (string, error) {
	return b.logFiles, nil
}

var (
	_ contextCopier = (*copyRecordingBackend)(nil)
	_ contextExecer = (*copyRecordingBackend)(nil)
)

// TestCollectDatabaseLogs_IncludeQueries covers the FR-004 --include-queries
// path: the default run copies exactly neo4j.log+debug.log, --include-queries
// copies the live-enumerated set including query logs, and an empty enumeration
// falls back to the default set rather than recording an empty success (FIX-7).
func TestCollectDatabaseLogs_IncludeQueries(t *testing.T) {
	newCC := func(backend EnvironmentBackend, opts CollectOptions) *collectContext {
		return &collectContext{ctx: context.Background(), backend: backend, bundleDir: t.TempDir(), opts: opts}
	}

	t.Run("default copies only the Neo4j server logs", func(t *testing.T) {
		backend := &copyRecordingBackend{bareBackend: bareBackend{name: "docker"}}
		if err := collectDatabaseLogs(newCC(backend, CollectOptions{})); err != nil {
			t.Fatalf("collectDatabaseLogs failed: %v", err)
		}
		want := []string{"/logs/neo4j.log", "/logs/debug.log"}
		if !reflect.DeepEqual(backend.copied, want) {
			t.Errorf("copied = %v, want %v", backend.copied, want)
		}
	})

	t.Run("include-queries copies the enumerated set including query logs", func(t *testing.T) {
		backend := &copyRecordingBackend{
			bareBackend: bareBackend{name: "docker"},
			logFiles:    "neo4j.log\ndebug.log\nquery.log\nquery.log.1\n",
		}
		if err := collectDatabaseLogs(newCC(backend, CollectOptions{IncludeQueries: true})); err != nil {
			t.Fatalf("collectDatabaseLogs failed: %v", err)
		}
		want := []string{"/logs/neo4j.log", "/logs/debug.log", "/logs/query.log", "/logs/query.log.1"}
		if !reflect.DeepEqual(backend.copied, want) {
			t.Errorf("copied = %v, want %v", backend.copied, want)
		}
	})

	t.Run("empty enumeration falls back to the default set (FIX-7)", func(t *testing.T) {
		backend := &copyRecordingBackend{bareBackend: bareBackend{name: "docker"}, logFiles: ""}
		if err := collectDatabaseLogs(newCC(backend, CollectOptions{IncludeQueries: true})); err != nil {
			t.Fatalf("collectDatabaseLogs failed: %v", err)
		}
		want := []string{"/logs/neo4j.log", "/logs/debug.log"}
		if !reflect.DeepEqual(backend.copied, want) {
			t.Errorf("copied = %v, want %v (empty enumeration must fall back, not record an empty success)", backend.copied, want)
		}
	})
}

func TestReplicaBaseName(t *testing.T) {
	tests := []struct {
		name           string
		replica        Replica
		multiContainer bool
		want           string
	}{
		{
			name:    "docker container name",
			replica: Replica{Service: "task-worker", Container: "infrahub-task-worker-1"},
			want:    "infrahub-task-worker-1",
		},
		{
			name:    "kubernetes single-container pod",
			replica: Replica{Service: "task-worker", Pod: "task-worker-abc", Container: "task-worker"},
			want:    "task-worker-abc",
		},
		{
			name:           "kubernetes multi-container pod",
			replica:        Replica{Service: "database", Pod: "database-0", Container: "sidecar"},
			multiContainer: true,
			want:           "database-0_sidecar",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := replicaBaseName(tt.replica, tt.multiContainer); got != tt.want {
				t.Errorf("replicaBaseName(%+v, %v) = %q, want %q", tt.replica, tt.multiContainer, got, tt.want)
			}
		})
	}
}

// separateExecBackend implements the separated-stream exec capability with one
// scripted (stdout, stderr, err) triple, standing in for a container runtime
// that writes notices to stderr while the payload goes to stdout.
type separateExecBackend struct {
	fakeCollectBackend
	stdout string
	stderr string
	err    error
}

func (b *separateExecBackend) ExecSeparateContext(ctx context.Context, timeout time.Duration, service string, command []string, opts *ExecOptions) (string, string, error) {
	return b.stdout, b.stderr, b.err
}

func (b *separateExecBackend) ExecReplicaSeparate(ctx context.Context, timeout time.Duration, replica Replica, command []string) (string, string, error) {
	return b.stdout, b.stderr, b.err
}

var (
	_ separateExecer        = (*separateExecBackend)(nil)
	_ separateReplicaExecer = (*separateExecBackend)(nil)
)

// kubectlNotice is the stderr line kubectl emits when it execs into a
// multi-container pod without an explicit container. Merged into stdout it
// prepends prose to every dump — the defect that made task-manager/*.json
// unparseable in the field.
const kubectlNotice = `Defaulted container "prefect-server" out of: prefect-server, dynatrace-operator (init)`

// TestExecDumpsInto_PayloadExcludesStderr proves a JSON dump holds the
// command's stdout alone: the runtime's stderr notice must not reach the file,
// or the document no longer parses.
func TestExecDumpsInto_PayloadExcludesStderr(t *testing.T) {
	payload := `{"flow_runs": []}`
	backend := &separateExecBackend{
		fakeCollectBackend: *newFakeCollectBackend(),
		stdout:             payload,
		stderr:             kubectlNotice,
	}
	dir := t.TempDir()
	cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: dir}

	failures, timeout := cc.execDumpsInto("task-manager", dir, []execDumpSpec{
		{filename: "flow-runs.json", command: []string{"prefect", "flow-run", "ls", "--output", "json"}},
	})
	if len(failures) != 0 || timeout != nil {
		t.Fatalf("execDumpsInto failures = %v, timeout = %v, want none", failures, timeout)
	}

	content, err := os.ReadFile(filepath.Join(dir, "flow-runs.json"))
	if err != nil {
		t.Fatalf("reading dump: %v", err)
	}
	if strings.Contains(string(content), "Defaulted container") {
		t.Errorf("dump carries the kubectl stderr notice:\n%s", content)
	}
	var parsed map[string]any
	if err := json.Unmarshal(content, &parsed); err != nil {
		t.Errorf("dump does not parse as JSON (%v):\n%s", err, content)
	}
	if _, err := os.Stat(filepath.Join(dir, "flow-runs.err.txt")); !os.IsNotExist(err) {
		t.Errorf("a successful dump must not leave an .err.txt (stat err = %v)", err)
	}
}

// TestExecDumpsInto_FailureWritesSiblingErrFile covers the field failure: a
// command killed inside the container must leave the .json path absent and its
// diagnostics in a sibling .err.txt, not error prose masquerading as the dump.
func TestExecDumpsInto_FailureWritesSiblingErrFile(t *testing.T) {
	backend := &separateExecBackend{
		fakeCollectBackend: *newFakeCollectBackend(),
		stdout:             "half a document",
		stderr:             kubectlNotice + "\ncommand terminated with exit code 137",
		err:                errors.New("exit status 137"),
	}
	dir := t.TempDir()
	cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: dir}

	failures, timeout := cc.execDumpsInto("task-manager", dir, []execDumpSpec{
		{filename: "flow-runs.json", command: []string{"prefect", "flow-run", "ls", "--output", "json"}},
	})
	if timeout != nil {
		t.Errorf("timeout = %v, want nil for a non-timeout failure", timeout)
	}
	want := []string{"flow-runs.json: exit status 137"}
	if !reflect.DeepEqual(failures, want) {
		t.Errorf("failures = %v, want %v", failures, want)
	}

	if _, err := os.Stat(filepath.Join(dir, "flow-runs.json")); !os.IsNotExist(err) {
		t.Errorf("a failed dump must not create its payload file (stat err = %v)", err)
	}
	content, err := os.ReadFile(filepath.Join(dir, "flow-runs.err.txt"))
	if err != nil {
		t.Fatalf("reading failure file: %v", err)
	}
	for _, fragment := range []string{
		"command: prefect flow-run ls --output json",
		"error: exit status 137",
		"command terminated with exit code 137",
		"half a document",
	} {
		if !strings.Contains(string(content), fragment) {
			t.Errorf("failure file missing %q:\n%s", fragment, content)
		}
	}
}

// TestExecDumpsInto_FailureWithoutOutput proves the bundle records the attempt
// even when the command produced nothing at all — the "container not found"
// case, which previously left support with no record beyond the manifest.
func TestExecDumpsInto_FailureWithoutOutput(t *testing.T) {
	backend := &separateExecBackend{
		fakeCollectBackend: *newFakeCollectBackend(),
		err:                errors.New(`unable to upgrade connection: container not found ("prefect-server")`),
	}
	dir := t.TempDir()
	cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: dir}

	if _, timeout := cc.execDumpsInto("task-manager", dir, []execDumpSpec{
		{filename: "task-runs-pending-running.txt", command: []string{"prefect", "task-run", "ls"}},
	}); timeout != nil {
		t.Errorf("timeout = %v, want nil", timeout)
	}

	content, err := os.ReadFile(filepath.Join(dir, "task-runs-pending-running.err.txt"))
	if err != nil {
		t.Fatalf("reading failure file: %v", err)
	}
	if !strings.Contains(string(content), "container not found") {
		t.Errorf("failure file missing the reported error:\n%s", content)
	}
}

// TestExecDumpsInto_FailureFileIsMasked proves a masked dump stays masked on
// the failure path: an error echoing the environment it choked on must not
// smuggle secrets into the bundle.
func TestExecDumpsInto_FailureFileIsMasked(t *testing.T) {
	backend := &separateExecBackend{
		fakeCollectBackend: *newFakeCollectBackend(),
		stdout:             "INFRAHUB_API_TOKEN=super-secret",
		err:                errors.New("exit status 1"),
	}
	dir := t.TempDir()
	cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: dir}

	cc.execDumpsInto("infrahub-server", dir, []execDumpSpec{
		{filename: "environment.txt", command: []string{"env"}, mask: maskEnvOutput},
	})

	content, err := os.ReadFile(filepath.Join(dir, "environment.err.txt"))
	if err != nil {
		t.Fatalf("reading failure file: %v", err)
	}
	if strings.Contains(string(content), "super-secret") {
		t.Errorf("failure file leaks a masked value:\n%s", content)
	}
}

func TestDumpFailurePath(t *testing.T) {
	tests := []struct{ path, want string }{
		{"task-manager/flow-runs.json", "task-manager/flow-runs.err.txt"},
		{"task-manager/task-runs-pending-running.txt", "task-manager/task-runs-pending-running.err.txt"},
		{"task-manager/events.json", "task-manager/events.err.txt"},
		{"server/infrahub_status.json", "server/infrahub_status.err.txt"},
	}
	for _, tt := range tests {
		if got := dumpFailurePath(tt.path); got != tt.want {
			t.Errorf("dumpFailurePath(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

// TestCollectTaskWorkerState_FailureWritesSiblingErrFile covers the same
// contract on the per-replica path: a failing dump leaves an .err.txt beside
// the absent payload, and the collector still fails when nothing was collected.
func TestCollectTaskWorkerState_FailureWritesSiblingErrFile(t *testing.T) {
	backend := &separateExecBackend{
		fakeCollectBackend: *newFakeCollectBackend(),
		stderr:             "prefect: command not found",
		err:                errors.New("exit status 127"),
	}
	backend.replicas["task-worker"] = []Replica{{Service: "task-worker", Container: "task-worker-1"}}
	bundleDir := t.TempDir()
	cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: bundleDir}

	err := collectTaskWorkerState(cc)
	if err == nil {
		t.Fatal("collectTaskWorkerState succeeded, want a failure when no dump could be collected")
	}

	replicaDir := filepath.Join(bundleDir, taskWorkerBundleDir, "task-worker-1")
	for _, dump := range taskWorkerDumps() {
		if _, statErr := os.Stat(filepath.Join(replicaDir, dump.filename)); !os.IsNotExist(statErr) {
			t.Errorf("%s must not be created for a failed dump (stat err = %v)", dump.filename, statErr)
		}
		content, readErr := os.ReadFile(dumpFailurePath(filepath.Join(replicaDir, dump.filename)))
		if readErr != nil {
			t.Fatalf("reading failure file for %s: %v", dump.filename, readErr)
		}
		if !strings.Contains(string(content), "prefect: command not found") {
			t.Errorf("failure file for %s missing the command's stderr:\n%s", dump.filename, content)
		}
	}
}

// execHostBackend records which service each dump was executed against, so the
// tests can assert where the Prefect queries run rather than only what they ask
// for.
type execHostBackend struct {
	separateExecBackend
	services []string
}

func (b *execHostBackend) ExecSeparateContext(ctx context.Context, timeout time.Duration, service string, command []string, opts *ExecOptions) (string, string, error) {
	b.services = append(b.services, service)
	return b.separateExecBackend.ExecSeparateContext(ctx, timeout, service, command, opts)
}

// TestTaskManagerQueryService covers where the Prefect state queries run: a
// task-worker when one is deployed, so a heavy listing cannot OOM-kill the
// Prefect server and take the task pipeline down with it, and the task-manager
// itself otherwise.
func TestTaskManagerQueryService(t *testing.T) {
	t.Run("prefers a deployed task-worker", func(t *testing.T) {
		backend := newFakeCollectBackend()
		backend.replicas["task-worker"] = []Replica{{Service: "task-worker", Container: "task-worker-1"}}
		cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: t.TempDir()}

		if got := cc.taskManagerQueryService(); got != "task-worker" {
			t.Errorf("taskManagerQueryService() = %q, want %q", got, "task-worker")
		}
	})

	t.Run("falls back to the task-manager when no worker is deployed", func(t *testing.T) {
		backend := newFakeCollectBackend()
		cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: t.TempDir()}

		if got := cc.taskManagerQueryService(); got != "task-manager" {
			t.Errorf("taskManagerQueryService() = %q, want %q", got, "task-manager")
		}
	})

	t.Run("falls back on a backend without collect primitives", func(t *testing.T) {
		cc := &collectContext{ctx: context.Background(), backend: &bareBackend{name: "docker"}, bundleDir: t.TempDir()}

		if got := cc.taskManagerQueryService(); got != "task-manager" {
			t.Errorf("taskManagerQueryService() = %q, want %q", got, "task-manager")
		}
	})
}

// TestCollectTaskManagerState_RunsInTaskWorker drives the real collector and
// asserts every Prefect query — the CLI dumps and the events script — leaves the
// Prefect server alone while still landing in bundle/task-manager/.
func TestCollectTaskManagerState_RunsInTaskWorker(t *testing.T) {
	backend := &execHostBackend{separateExecBackend: separateExecBackend{
		fakeCollectBackend: *newFakeCollectBackend(),
		stdout:             "{}",
	}}
	backend.replicas["task-manager"] = []Replica{{Service: "task-manager", Container: "task-manager-1"}}
	backend.replicas["task-worker"] = []Replica{{Service: "task-worker", Container: "task-worker-1"}}
	bundleDir := t.TempDir()
	cc := &collectContext{ctx: context.Background(), backend: backend, bundleDir: bundleDir}

	if err := collectTaskManagerState(cc); err != nil {
		t.Fatalf("collectTaskManagerState failed: %v", err)
	}

	if len(backend.services) != len(taskManagerDumps("task-worker"))+1 {
		t.Fatalf("executed %d commands %v, want one per dump plus the events script", len(backend.services), backend.services)
	}
	for i, service := range backend.services {
		if service != "task-worker" {
			t.Errorf("command %d ran in %q, want %q", i, service, "task-worker")
		}
	}

	// The bundle layout is unchanged: only the exec host moved.
	for _, dump := range append(taskManagerDumps("task-worker"), execDumpSpec{filename: "events.json"}) {
		if _, err := os.Stat(filepath.Join(bundleDir, taskManagerBundleDir, dump.filename)); err != nil {
			t.Errorf("missing %s in bundle/task-manager/: %v", dump.filename, err)
		}
	}
}
