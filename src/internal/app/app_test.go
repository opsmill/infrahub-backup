package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// inventoryBackend is a deployment that says which services it has, and
// records every stop and start it is asked for, one entry per call.
//
// A service in absent is one the deployment does not have: starting or
// stopping it fails the whole call, as `docker compose start` does with "no
// such service" and as the Kubernetes backend does when it finds no workload.
type inventoryBackend struct {
	bareBackend

	absent map[string]bool
	// inventoryErr fails HasService, standing in for a deployment that cannot
	// say which services it has.
	inventoryErr error
	// startErr fails a start that names the service.
	startErr map[string]error

	stops  [][]string
	starts [][]string
}

func newInventoryBackend() *inventoryBackend {
	return &inventoryBackend{
		bareBackend: bareBackend{name: "docker"},
		absent:      map[string]bool{},
		startErr:    map[string]error{},
	}
}

func (b *inventoryBackend) HasService(service string) (bool, error) {
	if b.inventoryErr != nil {
		return false, b.inventoryErr
	}
	return !b.absent[service], nil
}

func (b *inventoryBackend) Stop(services ...string) error {
	b.stops = append(b.stops, services)
	for _, service := range services {
		if b.absent[service] {
			return fmt.Errorf("no such service: %q: not found", service)
		}
	}
	return nil
}

func (b *inventoryBackend) Start(services ...string) error {
	b.starts = append(b.starts, services)
	for _, service := range services {
		if b.absent[service] {
			return fmt.Errorf("no such service: %q: not found", service)
		}
		if err, ok := b.startErr[service]; ok {
			return err
		}
	}
	return nil
}

// named reports whether any recorded call names service.
func named(calls [][]string, service string) bool {
	for _, call := range calls {
		if slices.Contains(call, service) {
			return true
		}
	}
	return false
}

// TestRestartDependencies is the restart every restore path runs after it has
// restored the task manager database. A deployment whose message bus runs on
// Redis has no message-queue service, and the restart named it anyway: Docker
// Compose refused the whole start, so the restore failed with the cache still
// stopped.
func TestRestartDependencies(t *testing.T) {
	t.Run("a deployment without message-queue restarts the cache alone", func(t *testing.T) {
		backend := newInventoryBackend()
		backend.absent["message-queue"] = true
		iops := &InfrahubOps{config: &Configuration{}, backend: backend, executor: NewCommandExecutor()}

		if err := iops.restartDependencies(); err != nil {
			t.Fatalf("restartDependencies() = %v, want nil: the deployment has every service the restart needs", err)
		}
		if named(backend.stops, "message-queue") || named(backend.starts, "message-queue") {
			t.Errorf("stops = %v, starts = %v, want message-queue never named: the deployment does not have it", backend.stops, backend.starts)
		}
		if !named(backend.stops, "cache") || !named(backend.starts, "cache") {
			t.Errorf("stops = %v, starts = %v, want the cache stopped and started", backend.stops, backend.starts)
		}
		if !named(backend.starts, "task-manager") {
			t.Errorf("starts = %v, want the task manager restarted after the cache", backend.starts)
		}
	})

	t.Run("a deployment with message-queue restarts it with the cache", func(t *testing.T) {
		backend := newInventoryBackend()
		iops := &InfrahubOps{config: &Configuration{}, backend: backend, executor: NewCommandExecutor()}

		if err := iops.restartDependencies(); err != nil {
			t.Fatalf("restartDependencies() = %v, want nil", err)
		}
		// Each service is stopped in a call of its own, so a stop that fails
		// for one cannot leave the other running.
		wantStops := [][]string{{"cache"}, {"message-queue"}}
		if !slices.EqualFunc(backend.stops[:2], wantStops, slices.Equal[[]string]) {
			t.Errorf("first stops = %v, want %v", backend.stops[:2], wantStops)
		}
		if !slices.Equal(backend.starts[0], []string{"cache", "message-queue"}) {
			t.Errorf("first start = %v, want cache and message-queue", backend.starts[0])
		}
	})

	t.Run("a message-queue that will not start still fails the restore", func(t *testing.T) {
		backend := newInventoryBackend()
		backend.startErr["message-queue"] = errors.New("container infrahub-message-queue-1 exited (1)")
		iops := &InfrahubOps{config: &Configuration{}, backend: backend, executor: NewCommandExecutor()}

		err := iops.restartDependencies()
		if err == nil {
			t.Fatal("restartDependencies() = nil, want the failed start of a service the deployment has reported")
		}
		if !strings.Contains(err.Error(), "failed to restart cache and message-queue") || !strings.Contains(err.Error(), "exited (1)") {
			t.Errorf("err = %v, want it to name both services and carry the start failure", err)
		}
	})

	// A deployment that cannot say which services it has is not evidence
	// that message-queue is absent, so it is restarted as it always was, and
	// whatever the start reports is what the restore reports.
	t.Run("an unanswered inventory restarts message-queue as before", func(t *testing.T) {
		backend := newInventoryBackend()
		backend.inventoryErr = errors.New("docker compose ps failed: exit status 1")
		iops := &InfrahubOps{config: &Configuration{}, backend: backend, executor: NewCommandExecutor()}

		if err := iops.restartDependencies(); err != nil {
			t.Fatalf("restartDependencies() = %v, want nil: every start succeeded", err)
		}
		if !named(backend.starts, "message-queue") {
			t.Errorf("starts = %v, want message-queue restarted when the inventory could not be read", backend.starts)
		}
	})

	t.Run("a backend that keeps no inventory restarts message-queue as before", func(t *testing.T) {
		backend := newQuiescingBackend()
		iops := newQuiescingOps(backend)

		if err := iops.restartDependencies(); err != nil {
			t.Fatalf("restartDependencies() = %v, want nil", err)
		}
		if !slices.Contains(backend.started, "message-queue") {
			t.Errorf("started = %v, want message-queue restarted", backend.started)
		}
	})
}
