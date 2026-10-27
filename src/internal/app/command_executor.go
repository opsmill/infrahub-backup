package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// CommandExecutor handles command execution
type CommandExecutor struct{}

func NewCommandExecutor() *CommandExecutor {
	return &CommandExecutor{}
}

type lineLogger struct {
	buf     bytes.Buffer
	logFunc func(string)
}

func newLineLogger(logFunc func(string)) *lineLogger {
	return &lineLogger{logFunc: logFunc}
}

func (l *lineLogger) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		if idx := bytes.IndexByte(p, '\n'); idx >= 0 {
			l.buf.Write(p[:idx])
			l.flush()
			p = p[idx+1:]
			continue
		}
		l.buf.Write(p)
		break
	}
	return total, nil
}

func (l *lineLogger) flush() {
	if l.buf.Len() == 0 {
		return
	}
	l.logFunc(l.buf.String())
	l.buf.Reset()
}

func (l *lineLogger) Flush() {
	l.flush()
}

func (ce *CommandExecutor) runCommand(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	output, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(output)), err
}

// runCommandSeparate is runCommand with the output streams kept apart: stdout
// first, stderr second. It is the unbounded sibling of
// runCommandSeparateContext, for the same callers — those that parse stdout as
// data — when no bound applies; see that function for what a merged stream does
// to such a caller.
func (ce *CommandExecutor) runCommandSeparate(name string, args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), err
}

// withCommandOutput appends a failed command's actionable output line (see
// commandErrorLine) to its error, so what kubectl or docker reported — for
// example an RBAC Forbidden from the API server — reaches the caller instead of
// only the exit status. The original error stays wrapped, so a *timeoutError is
// still found by errors.As.
func withCommandOutput(err error, output string) error {
	line := commandErrorLine(output)
	if line == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, line)
}

// timeoutError marks a command that exceeded its allotted execution time. Its
// message is exactly "timed out after <duration>" so orchestrators can surface
// it verbatim (e.g. as a bundle manifest failure reason).
type timeoutError struct {
	timeout time.Duration
}

func (e *timeoutError) Error() string {
	return "timed out after " + formatCommandTimeout(e.timeout)
}

// formatCommandTimeout renders whole-second durations as plain seconds
// ("60s", "300s") to match the documented reason format; sub-second
// durations fall back to Go's default formatting.
func formatCommandTimeout(d time.Duration) string {
	if d == d.Truncate(time.Second) {
		return fmt.Sprintf("%ds", int64(d/time.Second))
	}
	return d.String()
}

// runCommandContext is the timeout-bounded variant of runCommand: the command
// is killed once timeout elapses (or ctx is cancelled) and the returned error
// is a *timeoutError when the timeout expired.
func (ce *CommandExecutor) runCommandContext(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	return ce.runBounded(ctx, timeout, false, name, args...)
}

// runCommandContextKillGroup is runCommandContext for a command whose
// children must not outlive its timeout: the command runs in a process group
// of its own and the whole group is killed when the timeout expires, so a
// `docker compose start` reported as timed out has stopped. On Windows only
// the command itself is killed. The command no longer receives the
// terminal's Ctrl-C, so it is kept to the bounded docker calls of the
// database readiness wait rather than applied to every bounded command.
func (ce *CommandExecutor) runCommandContextKillGroup(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	return ce.runBounded(ctx, timeout, true, name, args...)
}

func (ce *CommandExecutor) runBounded(ctx context.Context, timeout time.Duration, killGroup bool, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cctx, name, args...)
	if killGroup {
		killProcessGroupOnCancel(cmd)
	}
	// Killing the command does not close the output pipe that a child it
	// spawned still holds (the docker CLI runs `compose` as a plugin child), so
	// without a bound on that wait the call outlives its timeout.
	cmd.WaitDelay = commandWaitDelay
	output, err := cmd.CombinedOutput()
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return strings.TrimSpace(string(output)), &timeoutError{timeout: timeout}
	}
	return strings.TrimSpace(string(output)), err
}

// commandWaitDelay is how long runBounded waits for a killed command's
// output pipe to close before it abandons it.
const commandWaitDelay = 2 * time.Second

// runCommandSeparateContext is the timeout-bounded variant of runCommand that
// keeps the command's output streams apart: stdout is returned first, stderr
// second. Callers that write a command's stdout to a file need this — merged
// output (runCommandContext) lets any stderr line the tool or the container
// runtime emits land inside the payload, which corrupts structured dumps
// (e.g. kubectl's `Defaulted container "x" out of: …` notice prepended to a
// JSON document). The returned error is a *timeoutError when the timeout
// expired.
func (ce *CommandExecutor) runCommandSeparateContext(ctx context.Context, timeout time.Duration, name string, args ...string) (string, string, error) {
	return ce.runCommandSeparateInputContext(ctx, timeout, "", name, args...)
}

// runCommandSeparateInputContext is runCommandSeparateContext with input
// written to the command's stdin. An empty input leaves stdin empty.
func (ce *CommandExecutor) runCommandSeparateInputContext(ctx context.Context, timeout time.Duration, input string, name string, args ...string) (string, string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(cctx, name, args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	out, errOut := strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String())
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return out, errOut, &timeoutError{timeout: timeout}
	}
	return out, errOut, err
}

// runCommandPipeContext is the timeout-bounded variant of runCommandPipe. The
// caller must read from stdout and then call wait() to get the exit status;
// wait() returns a *timeoutError when the timeout expired before the command
// finished. The internal context is released when wait() is called.
func (ce *CommandExecutor) runCommandPipeContext(ctx context.Context, timeout time.Duration, name string, args ...string) (io.ReadCloser, func() error, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)

	cmd := exec.CommandContext(cctx, name, args...)
	logrus.Debugf("exec pipe (timeout %s): %s %s", timeout, name, strings.Join(args, " "))

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, nil, err
	}

	// Capture stderr for error reporting
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, nil, err
	}

	wait := func() error {
		defer cancel()
		if err := cmd.Wait(); err != nil {
			if errors.Is(cctx.Err(), context.DeadlineExceeded) {
				return &timeoutError{timeout: timeout}
			}
			stderrStr := strings.TrimSpace(stderrBuf.String())
			if stderrStr != "" {
				return fmt.Errorf("%w: %s", err, stderrStr)
			}
			return err
		}
		return nil
	}

	return stdout, wait, nil
}

// runCommandCombinedPipeContext is runCommandPipeContext with the command's
// stderr merged into the returned stream. `docker logs` demuxes a container's
// output onto the matching process streams and Infrahub services log to
// stderr, so capturing stdout alone would drop most of the log content. The
// caller must drain the reader and then call wait(); wait() returns a
// *timeoutError when the timeout expired before the command finished.
func (ce *CommandExecutor) runCommandCombinedPipeContext(ctx context.Context, timeout time.Duration, name string, args ...string) (io.ReadCloser, func() error, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)

	cmd := exec.CommandContext(cctx, name, args...)
	logrus.Debugf("exec combined pipe (timeout %s): %s %s", timeout, name, strings.Join(args, " "))

	reader, writer, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	cmd.Stdout = writer
	cmd.Stderr = writer

	if err := cmd.Start(); err != nil {
		cancel()
		if closeErr := reader.Close(); closeErr != nil {
			logrus.Debugf("Failed to close pipe reader: %v", closeErr)
		}
		if closeErr := writer.Close(); closeErr != nil {
			logrus.Debugf("Failed to close pipe writer: %v", closeErr)
		}
		return nil, nil, err
	}

	// The child process holds its own descriptor; closing the parent's copy
	// lets the reader observe EOF as soon as the command exits.
	if closeErr := writer.Close(); closeErr != nil {
		logrus.Debugf("Failed to close pipe writer: %v", closeErr)
	}

	wait := func() error {
		defer cancel()
		if err := cmd.Wait(); err != nil {
			if errors.Is(cctx.Err(), context.DeadlineExceeded) {
				return &timeoutError{timeout: timeout}
			}
			return err
		}
		return nil
	}

	return reader, wait, nil
}

func (ce *CommandExecutor) runCommandQuiet(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	return cmd.Run()
}

// runCommandPipe starts a command and returns the stdout pipe, a wait function, and any startup error.
// The caller must read from stdout and then call wait() to get the exit status.
func (ce *CommandExecutor) runCommandPipe(name string, args ...string) (io.ReadCloser, func() error, error) {
	cmd := exec.Command(name, args...)
	logrus.Debugf("exec pipe: %s %s", name, strings.Join(args, " "))

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}

	// Capture stderr for error reporting
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}

	wait := func() error {
		if err := cmd.Wait(); err != nil {
			stderrStr := strings.TrimSpace(stderrBuf.String())
			if stderrStr != "" {
				return fmt.Errorf("%w: %s", err, stderrStr)
			}
			return err
		}
		return nil
	}

	return stdout, wait, nil
}

// runCommandWritePipe starts a command with stdin connected to the provided reader.
// The caller must call wait() after the reader is fully consumed to get the exit status.
func (ce *CommandExecutor) runCommandWritePipe(stdin io.Reader, name string, args ...string) (func() error, error) {
	cmd := exec.Command(name, args...)
	logrus.Debugf("exec write-pipe: %s %s", name, strings.Join(args, " "))

	cmd.Stdin = stdin

	// Capture stderr for error reporting
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	wait := func() error {
		if err := cmd.Wait(); err != nil {
			stderrStr := strings.TrimSpace(stderrBuf.String())
			if stderrStr != "" {
				return fmt.Errorf("%w: %s", err, stderrStr)
			}
			return err
		}
		return nil
	}

	return wait, nil
}

// runCommandWritePipeContext is the timeout-bounded variant of
// runCommandWritePipe: the command is killed once timeout elapses (or ctx is
// cancelled) and wait() returns a *timeoutError when the timeout expired. The
// internal context is released when wait() is called.
//
// It exists because a manifest piped to `kubectl create` is how a transient
// external-database workload is created, and that call had no bound at all
// (FR-025).
func (ce *CommandExecutor) runCommandWritePipeContext(ctx context.Context, timeout time.Duration, stdin io.Reader, name string, args ...string) (func() error, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)

	cmd := exec.CommandContext(cctx, name, args...)
	logrus.Debugf("exec write-pipe (timeout %s): %s %s", timeout, name, strings.Join(args, " "))

	cmd.Stdin = stdin

	// Capture stderr for error reporting
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}

	wait := func() error {
		defer cancel()
		if err := cmd.Wait(); err != nil {
			if errors.Is(cctx.Err(), context.DeadlineExceeded) {
				return &timeoutError{timeout: timeout}
			}
			stderrStr := strings.TrimSpace(stderrBuf.String())
			if stderrStr != "" {
				return fmt.Errorf("%w: %s", err, stderrStr)
			}
			return err
		}
		return nil
	}

	return wait, nil
}

func (ce *CommandExecutor) runCommandWithStream(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}

	if err := cmd.Start(); err != nil {
		return "", err
	}

	var stdoutBuf bytes.Buffer
	stdoutLogger := newLineLogger(func(line string) {
		logrus.Info(line)
	})
	stderrLogger := newLineLogger(func(line string) {
		logrus.Info(line)
	})

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		if _, copyErr := io.Copy(io.MultiWriter(&stdoutBuf, stdoutLogger), stdout); copyErr != nil {
			logrus.WithError(copyErr).Warn("failed reading command stdout")
		}
		stdoutLogger.Flush()
	}()

	go func() {
		defer wg.Done()
		if _, copyErr := io.Copy(stderrLogger, stderr); copyErr != nil {
			logrus.WithError(copyErr).Warn("failed reading command stderr")
		}
		stderrLogger.Flush()
	}()

	wg.Wait()

	err = cmd.Wait()
	return stdoutBuf.String(), err
}

// runCommandStdinSeparateContext is the timeout-bounded variant of
// runCommandWritePipe for the collect path: it writes stdin to the command and
// returns its stdout and stderr apart. The returned error is a *timeoutError
// when the timeout expired. It passes a secret to a command without putting it
// on the command line.
func (ce *CommandExecutor) runCommandStdinSeparateContext(ctx context.Context, timeout time.Duration, stdin []byte, name string, args ...string) (string, string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(cctx, name, args...)
	// A child process that keeps the output pipes open must not hold Wait
	// past the time limit.
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	out, errOut := strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String())
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return out, errOut, &timeoutError{timeout: timeout}
	}
	return out, errOut, err
}

// lockedBuffer is a bytes.Buffer safe for one writer goroutine and one reader.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startBackgroundCommand starts a long-running command, such as kubectl
// port-forward, and waits until ready returns a value for a line of its
// stdout. It returns that value and a stop function that ends the command.
// When the command exits first, the error holds its stderr; when ready finds
// nothing before startTimeout, the command is stopped and a *timeoutError is
// returned.
func (ce *CommandExecutor) startBackgroundCommand(ctx context.Context, startTimeout time.Duration, ready func(line string) (string, bool), name string, args ...string) (string, func(), error) {
	cctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(cctx, name, args...)
	logrus.Debugf("exec background: %s %s", name, strings.Join(args, " "))

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return "", nil, err
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		cancel()
		return "", nil, err
	}

	found := make(chan string, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		reader := bufio.NewReader(stdout)
		sent := false
		for {
			line, readErr := reader.ReadString('\n')
			if !sent {
				if value, ok := ready(strings.TrimSpace(line)); ok {
					found <- value
					sent = true
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	waitDone := make(chan error, 1)
	go func() {
		<-readDone
		waitDone <- cmd.Wait()
	}()

	stop := func() {
		cancel()
		<-waitDone
	}

	timer := time.NewTimer(startTimeout)
	defer timer.Stop()
	select {
	case value := <-found:
		return value, stop, nil
	case waitErr := <-waitDone:
		cancel()
		message := strings.TrimSpace(stderr.String())
		if waitErr == nil {
			waitErr = errors.New("command exited")
		}
		if message != "" {
			return "", nil, fmt.Errorf("%w: %s", waitErr, message)
		}
		return "", nil, waitErr
	case <-timer.C:
		stop()
		return "", nil, &timeoutError{timeout: startTimeout}
	}
}
