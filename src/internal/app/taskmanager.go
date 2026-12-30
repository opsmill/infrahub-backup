package app

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sirupsen/logrus"
)

const (
	defaultFlowRunsRetention  = 30
	defaultStaleRunsRetention = 2
	defaultBatchSize          = 200
)

type flushConfig struct {
	commandType       string
	scriptName        string
	scriptPath        string
	defaultDaysToKeep int
}

var (
	flowRunsConfig = flushConfig{
		commandType:       "flow-runs",
		scriptName:        "clean_old_tasks.py",
		scriptPath:        "/tmp/infrahubops_clean_old_tasks.py",
		defaultDaysToKeep: defaultFlowRunsRetention,
	}
	staleRunsConfig = flushConfig{
		commandType:       "stale-runs",
		scriptName:        "clean_stale_tasks.py",
		scriptPath:        "/tmp/infrahubops_clean_stale_tasks.py",
		defaultDaysToKeep: defaultStaleRunsRetention,
	}
)

// FlushFlowRuns only deletes runs when the deployment honors the requested days to keep.
func (iops *InfrahubOps) FlushFlowRuns(daysToKeep, batchSize int) error {
	// Check before deleting. On 1.13 the configured retention can be shorter than the requested window.
	opts := iops.buildTaskWorkerExecOpts(&ExecOptions{Env: map[string]string{"COLUMNS": "200"}})
	output, err := iops.Exec("task-worker", []string{"infrahub", "tasks", "flush", "flow-runs", "--help"}, opts)
	help := ansiEscapeRe.ReplaceAllString(output, "")
	switch {
	case taskCommandNotFound(err, help):
		// Older installations without the command still use the existing script fallback.
	case err != nil:
		return fmt.Errorf("could not check infrahub tasks flush flow-runs options: %w", err)
	case strings.Contains(help, "--days-to-keep") && strings.Contains(help, "--batch-size"):
		// Only the legacy command accepts both flags. The new command also supports --days-to-keep.
	case strings.Contains(help, "--rewrite"):
		logrus.Warn("No flow runs were deleted. On Infrahub 1.13 and later, check INFRAHUB_TASK_MANAGER_RETENTION_TASK_HISTORY " +
			"and run 'infrahub tasks flush flow-runs' in the Infrahub server container.")
		return nil
	default:
		return fmt.Errorf("unrecognized infrahub tasks flush flow-runs help, no runs were deleted")
	}
	return iops.flushTaskRuns(flowRunsConfig, daysToKeep, batchSize)
}

// FlushStaleRuns cancels running Prefect flow runs that exceeded retention.
func (iops *InfrahubOps) FlushStaleRuns(daysToKeep, batchSize int) error {
	return iops.flushTaskRuns(staleRunsConfig, daysToKeep, batchSize)
}

func (iops *InfrahubOps) flushTaskRuns(config flushConfig, daysToKeep, batchSize int) error {
	if err := iops.checkPrerequisites(); err != nil {
		return err
	}
	if err := iops.DetectEnvironment(); err != nil {
		return err
	}

	if daysToKeep < 0 {
		daysToKeep = config.defaultDaysToKeep
	}
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}

	// Clamp the batch size to the task-manager cap so a large --batch-size cannot be
	// rejected by Prefect with a 422. The cleanup scripts pass batchSize straight to
	// read_flow_runs, so clamping up front is simpler than a reactive retry.
	if maxLimit, ok := iops.discoverPrefectPaginationLimit(); ok && batchSize > maxLimit {
		logrus.Warnf("Requested batch size %d exceeds the task-manager cap of %d; clamping to %d", batchSize, maxLimit, maxLimit)
		batchSize = maxLimit
	}

	logrus.Infof("Flushing Prefect flow runs older than %d days (batch size %d)...", daysToKeep, batchSize)

	primaryCmd := []string{"infrahub", "tasks", "flush", config.commandType, "--days-to-keep", strconv.Itoa(daysToKeep), "--batch-size", strconv.Itoa(batchSize)}
	scriptArgs := []string{"python", "-u", config.scriptPath, strconv.Itoa(daysToKeep), strconv.Itoa(batchSize)}

	if err := iops.runTaskCommandWithFallback(primaryCmd, config.scriptName, config.scriptPath, scriptArgs); err != nil {
		return err
	}

	logrus.Info("Flow runs cleanup completed")

	return nil
}

func taskCommandNotFound(err error, output string) bool {
	return err != nil && (strings.Contains(strings.ToLower(err.Error()), "no such command") ||
		strings.Contains(strings.ToLower(output), "no such command"))
}

func (iops *InfrahubOps) runTaskCommandWithFallback(primaryCmd []string, scriptName, scriptTarget string, scriptExecArgs []string) error {
	commandLabel := strings.Join(primaryCmd, " ")
	execOpts := iops.buildTaskWorkerExecOpts(nil)
	output, err := iops.Exec("task-worker", primaryCmd, execOpts)
	if err == nil {
		if trimmed := strings.TrimSpace(output); trimmed != "" {
			logrus.Info(trimmed)
		}
		return nil
	}

	if taskCommandNotFound(err, output) {
		logrus.Infof("infrahub CLI command not available in task-worker, falling back to %s", scriptName)
		scriptContent, readErr := readEmbeddedScript(scriptName)
		if readErr != nil {
			return fmt.Errorf("could not retrieve script: %w", readErr)
		}
		if _, execErr := iops.executeScriptWithOpts("task-worker", string(scriptContent), scriptTarget, execOpts, scriptExecArgs...); execErr != nil {
			return execErr
		}
		return nil
	}

	return fmt.Errorf("failed to execute %s: %w\n%s", commandLabel, err, output)
}
