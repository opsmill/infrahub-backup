package app

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestDockerCopy_KeepsDockerError checks that a failed `docker compose cp`
// reports what docker said, not only "exit status 1", in every copy primitive.
func TestDockerCopy_KeepsDockerError(t *testing.T) {
	const notRunning = `Error response from daemon: container 4f2a is not running`
	installFakeCLI(t, "docker", `echo '`+notRunning+`' >&2; exit 1
`)
	d := NewDockerBackend(&Configuration{}, NewCommandExecutor())
	dest := filepath.Join(t.TempDir(), "neo4j.log")

	copies := map[string]func() error{
		"CopyFromContext": func() error {
			return d.CopyFromContext(context.Background(), collectTransferTimeout, "database", "/logs/neo4j.log", dest)
		},
		"CopyFrom": func() error { return d.CopyFrom("database", "/logs/neo4j.log", dest) },
		"CopyTo":   func() error { return d.CopyTo("database", dest, "/tmp/neo4j.log") },
	}
	for name, copyFn := range copies {
		t.Run(name, func(t *testing.T) {
			err := copyFn()
			if err == nil {
				t.Fatal("copy succeeded, want the failed docker compose cp to fail")
			}
			if want := "exit status 1: " + notRunning; err.Error() != want {
				t.Errorf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

func TestParseComposePSContainers(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    []composePSContainer
		wantErr string
	}{
		{
			name:   "empty output yields no containers",
			output: "",
			want:   []composePSContainer{},
		},
		{
			name:   "whitespace-only output yields no containers",
			output: "\n  \n",
			want:   []composePSContainer{},
		},
		{
			name: "NDJSON lines (compose >= 2.21)",
			output: `{"Name":"proj-cache-1","Service":"cache","State":"running","Labels":"com.docker.compose.oneoff=False"}
{"Name":"proj-task-worker-2","Service":"task-worker","State":"running","Labels":"com.docker.compose.oneoff=False"}
`,
			want: []composePSContainer{
				{Name: "proj-cache-1", Service: "cache", State: "running", Labels: "com.docker.compose.oneoff=False"},
				{Name: "proj-task-worker-2", Service: "task-worker", State: "running", Labels: "com.docker.compose.oneoff=False"},
			},
		},
		{
			name:   "JSON array (older compose releases)",
			output: `[{"Name":"proj-cache-1","Service":"cache","State":"exited"}]`,
			want: []composePSContainer{
				{Name: "proj-cache-1", Service: "cache", State: "exited"},
			},
		},
		{
			name: "one-off run containers are excluded",
			output: `{"Name":"proj-task-worker-1","Service":"task-worker","State":"running","Labels":"com.docker.compose.oneoff=False"}
{"Name":"proj-task-worker-run-ab12","Service":"task-worker","State":"exited","Labels":"com.docker.compose.oneoff=True"}
`,
			want: []composePSContainer{
				{Name: "proj-task-worker-1", Service: "task-worker", State: "running", Labels: "com.docker.compose.oneoff=False"},
			},
		},
		{
			name:   "leading slash in the container name is stripped",
			output: `{"Name":"/proj-database-1","Service":"database","State":"running"}`,
			want: []composePSContainer{
				{Name: "proj-database-1", Service: "database", State: "running"},
			},
		},
		{
			name:   "image is parsed (used for edition detection)",
			output: `{"Name":"proj-infrahub-server-1","Service":"infrahub-server","State":"running","Image":"registry.opsmill.io/opsmill/infrahub-enterprise:1.5.2"}`,
			want: []composePSContainer{
				{Name: "proj-infrahub-server-1", Service: "infrahub-server", State: "running", Image: "registry.opsmill.io/opsmill/infrahub-enterprise:1.5.2"},
			},
		},
		{
			name:    "invalid JSON line",
			output:  "not-json\n",
			wantErr: "failed to parse docker compose ps line",
		},
		{
			name:    "invalid JSON array",
			output:  `[{"Name":]`,
			wantErr: "failed to parse docker compose ps output",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseComposePSContainers(tt.output)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("parseComposePSContainers(%q) succeeded, want error containing %q", tt.output, tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseComposePSContainers(%q) failed: %v", tt.output, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseComposePSContainers(%q) = %+v, want %+v", tt.output, got, tt.want)
			}
		})
	}
}

func TestReplicasFromComposePS(t *testing.T) {
	containers := []composePSContainer{
		{Name: "proj-task-worker-2", Service: "task-worker", State: "running"},
		{Name: "proj-cache-1", Service: "cache", State: "running"},
		{Name: "proj-task-worker-1", Service: "task-worker", State: "running"},
		{Name: "", Service: "task-worker", State: "running"}, // nameless entries are dropped
		{Name: "proj-task-manager-1", Service: "task-manager", State: "exited"},
	}

	tests := []struct {
		name    string
		service string
		want    []Replica
	}{
		{
			name:    "every replica of a scaled service appears, sorted by name",
			service: "task-worker",
			want: []Replica{
				{Service: "task-worker", Container: "proj-task-worker-1"},
				{Service: "task-worker", Container: "proj-task-worker-2"},
			},
		},
		{
			name:    "single-replica service",
			service: "cache",
			want: []Replica{
				{Service: "cache", Container: "proj-cache-1"},
			},
		},
		{
			name:    "a container that is not running is marked stopped",
			service: "task-manager",
			want: []Replica{
				{Service: "task-manager", Container: "proj-task-manager-1", Stopped: true},
			},
		},
		{
			name:    "service without containers yields an empty slice",
			service: "task-manager-background-svc",
			want:    []Replica{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := replicasFromComposePS(tt.service, containers)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("replicasFromComposePS(%q) = %+v, want %+v", tt.service, got, tt.want)
			}
			for _, replica := range got {
				if replica.Pod != "" || replica.Restarted {
					t.Errorf("docker replica %+v must have empty Pod and Restarted=false", replica)
				}
			}
		})
	}
}

func TestDockerReplicaCopyArgs(t *testing.T) {
	replica := Replica{Service: "task-worker", Container: "proj-task-worker-2"}

	got := dockerReplicaCopyArgs(replica, "/tmp/export.json", "/bundle/export.json")
	// docker cp by container name, not docker compose cp by service: the
	// compose form reads from whichever replica the daemon lists first.
	want := []string{"cp", "proj-task-worker-2:/tmp/export.json", "/bundle/export.json"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("dockerReplicaCopyArgs() = %v, want %v", got, want)
	}
}

func TestDockerLogArgs(t *testing.T) {
	replica := Replica{Service: "task-worker", Container: "proj-task-worker-1"}

	got := dockerLogArgs(replica, 500)
	want := []string{"logs", "--tail", "500", "proj-task-worker-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("dockerLogArgs() = %v, want %v", got, want)
	}
}

func TestDockerReplicaLogs_PreviousIsUnavailable(t *testing.T) {
	backend := NewDockerBackend(&Configuration{}, NewCommandExecutor())

	reader, wait, err := backend.ReplicaLogs(Replica{Service: "cache", Container: "proj-cache-1"}, 100, true)
	if err == nil {
		t.Fatal("ReplicaLogs(previous=true) succeeded on docker, want error")
	}
	if reader != nil || wait != nil {
		t.Error("ReplicaLogs(previous=true) returned a stream despite the error")
	}
	if !strings.Contains(err.Error(), "not available on docker") {
		t.Errorf("error = %q, want it to mention previous logs are unavailable on docker", err)
	}
}

// TestDockerBackendHasService checks the inventory a restore reads before it
// starts message-queue. A stack whose message bus runs on Redis has no
// message-queue container, and `docker compose start cache message-queue`
// then fails with "no such service" and starts neither.
func TestDockerBackendHasService(t *testing.T) {
	t.Run("services with and without a container", func(t *testing.T) {
		// The fake answers as Docker Compose 5.4.0 does for a project with a
		// stopped cache, a running server and a stopped container that
		// `docker compose run message-queue` left behind. `ps --services`
		// names message-queue for that container, yet `docker compose start
		// message-queue` fails with "no such service". The JSON listing
		// follows a warning Compose writes on stderr.
		dir := installFakeCommand(t, "docker", `case "$*" in
*--services*)
	printf 'cache\ninfrahub-server\nmessage-queue\n' ;;
*)
	echo 'WARN[0000] The "INFRAHUB_LICENSE_KEY" variable is not set. Defaulting to a blank string.' >&2
	cat <<'JSON'
{"Name":"infrahub-cache-1","Service":"cache","State":"exited","Labels":"com.docker.compose.oneoff=False,com.docker.compose.project=infrahub"}
{"Name":"infrahub-infrahub-server-1","Service":"infrahub-server","State":"running","Labels":"com.docker.compose.oneoff=False,com.docker.compose.project=infrahub"}
{"Name":"infrahub-message-queue-run-551e881990ca","Service":"message-queue","State":"exited","Labels":"com.docker.compose.oneoff=True,com.docker.compose.project=infrahub"}
JSON
	;;
esac
`)
		d := NewDockerBackend(&Configuration{}, NewCommandExecutor())
		d.project = "infrahub"

		for service, want := range map[string]bool{"cache": true, "infrahub-server": true, "message-queue": false} {
			got, err := d.HasService(service)
			if err != nil {
				t.Fatalf("HasService(%q) = %v, want no error", service, err)
			}
			if got != want {
				t.Errorf("HasService(%q) = %t, want %t", service, got, want)
			}
		}

		// No service filter: the answer must not depend on how Compose treats
		// a filter that names no container.
		for _, call := range nonEmptyLines(readCalls(t, dir)) {
			if call != "compose -p infrahub ps -a --format json" {
				t.Errorf("docker %s, want the project's containers listed without a service filter", call)
			}
		}
	})

	t.Run("a failed listing is an error, not an absent service", func(t *testing.T) {
		installFakeCommand(t, "docker", "echo 'Cannot connect to the Docker daemon' >&2\nexit 1\n")
		d := NewDockerBackend(&Configuration{}, NewCommandExecutor())
		d.project = "infrahub"

		got, err := d.HasService("message-queue")
		if err == nil {
			t.Fatalf("HasService() = %t, nil, want the failure reported", got)
		}
		if !strings.Contains(err.Error(), "Cannot connect to the Docker daemon") {
			t.Errorf("err = %v, want it to carry what docker printed", err)
		}
	})

	// The restore falls back to restarting message-queue when the inventory
	// cannot be read, so a Compose call that hangs has to end as an error.
	t.Run("a hung listing ends within its bound", func(t *testing.T) {
		// Not `exec sleep`: the sleep is a child that keeps the output pipe
		// open after the killed shell, as the compose plugin does under the
		// docker CLI.
		installFakeCommand(t, "docker", "sleep 30\n")
		d := NewDockerBackend(&Configuration{}, NewCommandExecutor())
		d.project = "infrahub"

		began := time.Now()
		_, err := d.hasServiceWithin(300*time.Millisecond, "message-queue")
		if elapsed := time.Since(began); elapsed > 10*time.Second {
			t.Fatalf("hasServiceWithin returned after %s, want it bounded", elapsed)
		}
		if err == nil || !strings.Contains(err.Error(), "timed out after") {
			t.Errorf("err = %v, want a timeout", err)
		}
	})
}
