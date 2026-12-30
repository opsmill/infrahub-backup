package app

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestFlushFlowRuns(t *testing.T) {
	const probe = "infrahub tasks flush flow-runs --help"
	for _, tc := range []struct {
		name        string
		help        string
		probeErr    error
		days, batch int
		wantCommand string
		wantWarning bool
		wantErr     bool
	}{
		{
			name: "1.12 keeps explicit arguments", help: "--days-to-keep INTEGER  --batch-size INTEGER",
			days: 7, batch: 100, wantCommand: "infrahub tasks flush flow-runs --days-to-keep 7 --batch-size 100",
		},
		{
			name: "1.12 keeps defaults with colored help", help: "\x1b[36m-\x1b[0m-days-to-keep INTEGER  --batch-size INTEGER",
			days: 30, batch: 200, wantCommand: "infrahub tasks flush flow-runs --days-to-keep 30 --batch-size 200",
		},
		{
			name: "1.13 warns even with defaults", help: "--rewrite    Return disk space.",
			days: 30, batch: 200, wantWarning: true,
		},
		{
			name: "1.13 never substitutes server retention for requested days", help: "\x1b[36m-\x1b[0m-rewrite",
			days: 90, batch: 100, wantWarning: true,
		},
		{
			name: "1.13 supports one-off retention but no batch size", help: "--days-to-keep INTEGER  --rewrite",
			days: 7, batch: 100, wantWarning: true,
		},
		{name: "incomplete help", help: "--days-to-keep INTEGER", wantErr: true},
		{name: "empty help", wantErr: true},
		{name: "unrecognized help", help: "--help", wantErr: true},
		{name: "failed probe", probeErr: errors.New("task worker offline"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			var commands []string
			backend := newFakeCollectBackend()
			backend.execFn = func(service string, cmd []string, opts *ExecOptions) (string, error) {
				if service != "task-worker" || cmd[0] == "printenv" {
					return "", nil
				}
				command := strings.Join(cmd, " ")
				commands = append(commands, command)
				if command == probe {
					return tc.help, tc.probeErr
				}
				return "", nil
			}
			ops := NewInfrahubOps()
			ops.backend = backend
			if err := ops.FlushFlowRuns(tc.days, tc.batch); (err != nil) != tc.wantErr {
				t.Fatalf("FlushFlowRuns() error = %v, wantErr %t", err, tc.wantErr)
			}
			want := []string{probe}
			if tc.wantCommand != "" {
				want = append(want, tc.wantCommand)
			}
			if !slices.Equal(commands, want) {
				t.Fatalf("worker commands = %q, want %q", commands, want)
			}
			if tc.wantWarning {
				for _, word := range []string{"No flow runs were deleted", "infrahub tasks flush flow-runs", "INFRAHUB_TASK_MANAGER_RETENTION_TASK_HISTORY"} {
					if !strings.Contains(logs.String(), word) {
						t.Errorf("missing %q in %s", word, logs)
					}
				}
				if strings.Contains(logs.String(), "cleanup completed") {
					t.Errorf("reported a cleanup on 1.13: %s", logs)
				}
			}
		})
	}
}
