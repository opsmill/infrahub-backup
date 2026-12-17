package app

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// locatingCollectBackend is a collect backend that answers where
// task-manager-db runs, as the Kubernetes backend does.
type locatingCollectBackend struct {
	fakeCollectBackend
	location EndpointLocation
	err      error
}

func (b *locatingCollectBackend) locateService(service string) (EndpointLocation, error) {
	if service != serviceTaskManagerDB {
		return EndpointLocationInternal, nil
	}
	return b.location, b.err
}

var _ serviceLocator = (*locatingCollectBackend)(nil)

func TestSkipTaskManagerDBCollector(t *testing.T) {
	deployed := map[string][]Replica{serviceTaskManagerDB: {{Service: serviceTaskManagerDB, Container: "task-manager-db-1"}}}
	tests := []struct {
		name       string
		backend    *locatingCollectBackend
		allowJob   bool
		wantSkip   bool
		wantReason string
	}{
		{
			name:    "inside the deployment with a replica",
			backend: &locatingCollectBackend{fakeCollectBackend: fakeCollectBackend{replicas: deployed}, location: EndpointLocationInternal},
		},
		{
			name:       "inside the deployment without a replica",
			backend:    &locatingCollectBackend{location: EndpointLocationInternal},
			wantSkip:   true,
			wantReason: taskManagerDBNotDeployedReason,
		},
		{
			name:       "outside the deployment without the flag",
			backend:    &locatingCollectBackend{location: EndpointLocationExternal},
			wantSkip:   true,
			wantReason: taskManagerDBExternalReason,
		},
		{
			name:     "outside the deployment with the flag",
			backend:  &locatingCollectBackend{location: EndpointLocationExternal},
			allowJob: true,
		},
		{
			name:    "location not established: run() records the failure",
			backend: &locatingCollectBackend{err: errors.New("pods is forbidden")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cc := &collectContext{ctx: context.Background(), backend: tt.backend, opts: CollectOptions{AllowExternalDBJob: tt.allowJob}}
			skip, reason := skipTaskManagerDBCollector(cc)
			if skip != tt.wantSkip || reason != tt.wantReason {
				t.Errorf("skipTaskManagerDBCollector() = %v, %q, want %v, %q", skip, reason, tt.wantSkip, tt.wantReason)
			}
		})
	}
}

// TestSkipTaskManagerDBCollector_InProcess covers direct mode: a pod in the
// namespace with psql queries an external database without the flag, since it
// creates nothing.
func TestSkipTaskManagerDBCollector_InProcess(t *testing.T) {
	for _, tt := range []struct {
		name      string
		namespace string
		wantSkip  bool
	}{
		{name: "pod in the target namespace", namespace: "infrahub"},
		{name: "not a pod", wantSkip: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := newTestKubernetesBackend()
			k.serviceLocations[serviceTaskManagerDB] = EndpointLocationExternal
			iops := NewInfrahubOps()
			iops.backend = k
			iops.directModeHost = newDirectTestHost(t, tt.namespace).directModeHost

			cc := &collectContext{ctx: context.Background(), iops: iops, backend: k}
			if skip, reason := skipTaskManagerDBCollector(cc); skip != tt.wantSkip {
				t.Errorf("skipTaskManagerDBCollector() = %v, %q, want skip %v", skip, reason, tt.wantSkip)
			}
		})
	}
}

func TestBuildExternalPsqlCommand(t *testing.T) {
	session := &taskManagerDBSession{
		db: &externalTaskManagerDB{endpoint: &DatabaseEndpoint{
			Service: serviceTaskManagerDB,
			Hosts:   []HostPort{{Host: "pg-1.example.net", Port: 5432}, {Host: "pg-2.example.net", Port: 6432}},
		}},
		target:    "infrahub-backup-xdb-postgres-query-0a1b2c3d-xyz",
		clientEnv: map[string]string{"PGSSLMODE": "verify-full", "PGSSLROOTCERT": "system"},
	}

	command, env := buildExternalPsqlCommand(session, "prefect", dbQuery{sql: "SELECT 1", limit: collectDBQueryTimeout, breakdown: true})

	want := []string{
		"psql", "-h", "pg-1.example.net,pg-2.example.net", "-p", "5432,6432", "-d", "prefect",
		"-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-c", "SELECT 1",
	}
	if !slices.Equal(command, want) {
		t.Errorf("command = %q, want %q", command, want)
	}
	for key, value := range map[string]string{
		"PGAPPNAME":     taskManagerDBAppName,
		"PGSSLMODE":     "verify-full",
		"PGSSLROOTCERT": "system",
	} {
		if env[key] != value {
			t.Errorf("env[%s] = %q, want %q", key, env[key], value)
		}
	}
	for _, part := range []string{"default_transaction_read_only=on", "statement_timeout=300000", "enable_hashjoin=off"} {
		if !strings.Contains(env["PGOPTIONS"], part) {
			t.Errorf("PGOPTIONS = %q, want it to hold %q", env["PGOPTIONS"], part)
		}
	}
	for _, key := range []string{"PGUSER", "PGPASSWORD"} {
		if _, ok := env[key]; ok {
			t.Errorf("env holds %s; the login comes from the workload's environment", key)
		}
	}
}

func TestClassifyDBQueryFailure_ExternalConnections(t *testing.T) {
	exit2 := errors.New("exit status 2")
	tests := []struct {
		name   string
		stderr string
		want   dbQueryErrorKind
	}{
		{
			name:   "unknown certificate authority",
			stderr: `psql: error: connection to server at "pg.example.net" (10.0.0.5), port 5432 failed: SSL error: certificate verify failed`,
			want:   dbQueryTLSFailed,
		},
		{
			name:   "host name mismatch",
			stderr: `psql: error: connection to server at "10.0.0.5", port 5432 failed: server certificate for "pg.example.net" does not match host name "10.0.0.5"`,
			want:   dbQueryTLSFailed,
		},
		{
			name:   "server without TLS",
			stderr: `psql: error: connection to server at "pg.example.net" (10.0.0.5), port 5432 failed: server does not support SSL, but SSL was required`,
			want:   dbQueryTLSFailed,
		},
		{
			name:   "unknown host",
			stderr: `psql: error: could not translate host name "pg.example.net" to address: Name or service not known`,
			want:   dbQueryNotReachable,
		},
		{
			name:   "refused connection",
			stderr: `psql: error: connection to server at "pg.example.net" (10.0.0.5), port 5432 failed: Connection refused`,
			want:   dbQueryNotReachable,
		},
		{
			name:   "wrong password",
			stderr: `psql: error: connection to server at "pg.example.net" (10.0.0.5), port 5432 failed: FATAL:  password authentication failed for user "prefect"`,
			want:   dbQueryLoginRejected,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyDBQueryFailure(exit2, "", tt.stderr, collectExecTimeout)
			if got.kind != tt.want {
				t.Errorf("kind = %q, want %q (detail %q)", got.kind, tt.want, got.detail)
			}
			if !strings.HasPrefix(got.Error(), string(tt.want)+": ") {
				t.Errorf("reason = %q, want it to start with the kind", got.Error())
			}
		})
	}
}

func TestQueryWorkloadSpec(t *testing.T) {
	cfg := &Configuration{ExternalDB: ExternalDBConfig{Image: "registry.example.net/infrahub-backup:2.7.0"}}
	credentials := map[string]string{"PGUSER": "prefect", "PGPASSWORD": "pg-s3cr3t-value"}
	deadline := externalDBWorkloadDeadline(8, collectDBQueryTimeout+collectDBQueryGrace)

	spec, err := queryWorkloadSpec(cfg, credentials, "infrahub", "0a1b2c3d", serviceTaskManagerDB, deadline)
	if err != nil {
		t.Fatalf("queryWorkloadSpec() = %v", err)
	}
	if err := spec.validate(); err != nil {
		t.Errorf("validate() = %v, want the query role accepted", err)
	}
	if spec.Role != workloadRoleQuery || spec.Deadline != deadline || spec.ScratchSize != externalDBProbeScratch {
		t.Errorf("spec = role %q, deadline %s, scratch %q; want %q, %s, %q", spec.Role, spec.Deadline, spec.ScratchSize, workloadRoleQuery, deadline, externalDBProbeScratch)
	}
	if !maps.Equal(spec.Credentials, credentials) {
		t.Errorf("credentials = %v, want the ones given", spec.Credentials)
	}
	if name := spec.jobName(); !strings.Contains(name, "-postgres-query-") {
		t.Errorf("job name = %q, want the database and the role in it", name)
	}

	pod, err := buildTransientWorkloadManifest(spec)
	if err != nil {
		t.Fatalf("buildTransientWorkloadManifest() = %v", err)
	}
	if strings.Contains(string(pod), "pg-s3cr3t-value") {
		t.Errorf("the Job manifest holds the password; it belongs in the Secret only:\n%s", pod)
	}
}

// newExternalTaskManagerDBOps returns an InfrahubOps on a Kubernetes backend
// whose task-manager-db is external at pg.example.net:6432, as discovery
// would have recorded it, with the direct-mode host given.
func newExternalTaskManagerDBOps(host *directTestHost) (*InfrahubOps, *KubernetesBackend) {
	k := newTestKubernetesBackend()
	k.serviceLocations[serviceTaskManagerDB] = EndpointLocationExternal
	iops := NewInfrahubOps()
	iops.backend = k
	iops.directModeHost = host.directModeHost
	iops.discoveredPostgres.Address = "pg.example.net"
	iops.discoveredPostgres.ClientPort = 6432
	iops.discoveredPostgres.read = true
	return iops, k
}

// TestExternalStorageCollectors_InProcess runs both storage collectors against
// an external database in direct mode: psql runs as a child of this process
// with the login in its environment, against the discovered endpoint with
// verified TLS, nothing is created in the namespace, and the scratch space is
// removed once each collector is done.
func TestExternalStorageCollectors_InProcess(t *testing.T) {
	tlsLog := filepath.Join(t.TempDir(), "tls")
	argvLog, envLog, kubectlLog := writeFakeTools(t, map[string]string{
		"psql": `printf '%s %s\n' "$PGSSLMODE" "$PGSSLROOTCERT" >> '` + tlsLog + `'
case "$*" in
*database_bytes*) echo '{"database" : "prefect", "database_bytes" : 1024, "stats_reset" : null, "tables" : []}' ;;
*to_regclass*) echo '{"events" : true, "flow_run" : false, "task_run" : false, "flow_run_state" : false, "task_run_state" : false, "log" : false, "artifact" : false}' ;;
*) echo '[]' ;;
esac`,
	})
	host := newDirectTestHost(t, "infrahub")
	iops, k := newExternalTaskManagerDBOps(host)

	cc := &collectContext{
		ctx:           context.Background(),
		iops:          iops,
		backend:       k,
		bundleDir:     t.TempDir(),
		opts:          CollectOptions{IncludeTaskManagerStorage: true},
		dbCredentials: &taskManagerDBCredentials{user: "prefect-user", password: "pg-s3cr3t-value", database: "prefect", source: dbCredentialsFromTaskManager},
	}

	if skip, reason := skipTaskManagerDBCollector(cc); skip {
		t.Fatalf("skipTaskManagerDBCollector() = skipped, %q; want a run in this process", reason)
	}
	if err := collectTaskManagerDBStorage(cc); err != nil {
		t.Fatalf("collectTaskManagerDBStorage() = %v", err)
	}
	if err := collectTaskManagerDBStorageBreakdown(cc); err != nil {
		t.Fatalf("collectTaskManagerDBStorageBreakdown() = %v", err)
	}

	for _, name := range []string{storageFilename, storageBreakdownFilename} {
		if _, err := os.Stat(filepath.Join(cc.bundleDir, taskManagerDBBundleDir, name)); err != nil {
			t.Errorf("%s was not written: %v", name, err)
		}
	}

	argv := readLog(t, argvLog)
	if !strings.Contains(argv, "-h pg.example.net -p 6432 -d prefect") {
		t.Errorf("psql was not pointed at the discovered endpoint:\n%s", argv)
	}
	if strings.Contains(argv, "pg-s3cr3t-value") {
		t.Errorf("a psql argv carried the password:\n%s", argv)
	}
	if env := readLog(t, envLog); !strings.Contains(env, "PGUSER=prefect-user PGPASSWORD=pg-s3cr3t-value") {
		t.Errorf("psql environment = %q, want the login there", env)
	}
	if tls := readLog(t, tlsLog); !strings.HasPrefix(tls, "verify-full system\n") {
		t.Errorf("psql TLS settings = %q, want verify-full against the system trust store", tls)
	}
	if calls := readLog(t, kubectlLog); calls != "" {
		t.Errorf("kubectl was called:\n%s", calls)
	}
	if left := host.scratchEntries(t); len(left) != 0 {
		t.Errorf("scratch left behind: %v", left)
	}
	if cc.taskManagerDBSession != nil {
		t.Error("the session outlived the collectors")
	}
}

// TestOpenTaskManagerDB_JobNotAllowed covers the run path of a collector that
// was not skipped although no Job was allowed and the queries cannot run in
// this process: it fails before anything is created.
func TestOpenTaskManagerDB_JobNotAllowed(t *testing.T) {
	_, _, kubectlLog := writeFakeTools(t, map[string]string{})
	iops, k := newExternalTaskManagerDBOps(newDirectTestHost(t, ""))
	cc := &collectContext{
		ctx:           context.Background(),
		iops:          iops,
		backend:       k,
		dbCredentials: &taskManagerDBCredentials{user: "prefect", password: "secret", database: "prefect"},
	}

	release, err := openTaskManagerDB(cc, 1, time.Minute)
	if !errors.Is(err, errExternalQueryJobNotAllowed) {
		t.Fatalf("openTaskManagerDB() = %v, want %v", err, errExternalQueryJobNotAllowed)
	}
	if release != nil || cc.taskManagerDBSession != nil {
		t.Error("a session was opened")
	}
	if calls := readLog(t, kubectlLog); calls != "" {
		t.Errorf("kubectl was called:\n%s", calls)
	}
}

// TestResolveTaskManagerDBCredentials_ExternalDatabase covers the lookup for a
// database outside the deployment: there is no task-manager-db container to
// read, and the variables that held the login of the task-manager URL are
// recorded, so a Job can reference the deployment's own Secret.
func TestResolveTaskManagerDBCredentials_ExternalDatabase(t *testing.T) {
	clearOperatorPrefectEnv(t)
	taskManagerEnv := "PREFECT_SERVER_DATABASE_CONNECTION_URL=postgresql+asyncpg://tm-owner:tm-secret@pg.example.net:5432/prefect\n" +
		"PREFECT_SERVER_DATABASE_USER=tm-owner\nPREFECT_SERVER_DATABASE_PASSWORD=tm-secret\n"
	envBackend := newEnvExecBackend(map[string]envExecResponse{componentTaskManager: {output: taskManagerEnv}})
	backend := &externalEnvExecBackend{envExecBackend: envBackend}
	iops := &InfrahubOps{config: &Configuration{}}
	cc := &collectContext{ctx: context.Background(), iops: iops, backend: backend}

	got := resolveTaskManagerDBCredentials(cc)
	want := taskManagerDBCredentials{user: "tm-owner", password: "tm-secret", database: "prefect", source: dbCredentialsFromTaskManager}
	if got != want {
		t.Errorf("resolveTaskManagerDBCredentials() = %+v, want %+v", got, want)
	}

	source, recorded := iops.deploymentCredentials[serviceTaskManagerDB]
	if !recorded || source.component != componentTaskManager ||
		!slices.Equal(source.username, []string{"PREFECT_SERVER_DATABASE_USER"}) ||
		!slices.Equal(source.password, []string{"PREFECT_SERVER_DATABASE_PASSWORD"}) {
		t.Errorf("recorded credential source = %+v, %v; want the two PREFECT_SERVER_DATABASE_* variables of task-manager", source, recorded)
	}

	clearOperatorPrefectEnv(t)
	failing := newEnvExecBackend(map[string]envExecResponse{componentTaskManager: {err: errors.New("exit status 1")}})
	cc = &collectContext{ctx: context.Background(), iops: &InfrahubOps{config: &Configuration{}}, backend: &externalEnvExecBackend{envExecBackend: failing}}
	if got := resolveTaskManagerDBCredentials(cc); got.source != dbCredentialsFromDefaults {
		t.Errorf("source = %q, want the defaults", got.source)
	}
	if calls := failing.calls[serviceTaskManagerDB]; calls != 0 {
		t.Errorf("read the environment of %s %d times; it does not run in the deployment", serviceTaskManagerDB, calls)
	}
}

// externalEnvExecBackend is envExecBackend on a deployment whose
// task-manager-db runs outside it.
type externalEnvExecBackend struct {
	*envExecBackend
}

func (b *externalEnvExecBackend) locateService(service string) (EndpointLocation, error) {
	if service == serviceTaskManagerDB {
		return EndpointLocationExternal, nil
	}
	return EndpointLocationInternal, nil
}
