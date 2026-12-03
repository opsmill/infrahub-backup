package app

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// Task manager database queries (specs/archive/006-taskmgr-db-storage):
//   - the service and bundle directory, and the application name every session
//     reports to PostgreSQL, so an operator can find and stop it;
//   - the time limits: each breakdown table gets collectDBQueryTimeout and the
//     storage query collectExecTimeout. PostgreSQL enforces both, and the
//     tool-side bound adds collectDBQueryGrace so PostgreSQL's own timeout error
//     arrives first (research R3);
//   - dbQueryTimeoutEnvVar, which lowers both limits for the end-to-end tests
//     and is not documented for operators (contracts/cli.md);
//   - the skip reason when task-manager-db has no replica on Docker Compose
//     (FR-010): the task manager may then use a PostgreSQL server outside the
//     deployment, which the tool reaches on Kubernetes only.
const (
	taskManagerDBBundleDir         = "task-manager-db"
	taskManagerDBAppName           = "infrahub-collect"
	collectDBQueryTimeout          = 5 * time.Minute
	collectDBQueryGrace            = 15 * time.Second
	dbQueryTimeoutEnvVar           = "INFRAHUB_TASK_MANAGER_DB_QUERY_TIMEOUT"
	taskManagerDBNotDeployedReason = "service not deployed; the task manager may use an external PostgreSQL server"
)

// Where resolveTaskManagerDBCredentials found the credentials, also named by
// the warning about a connection URL that does not parse. Only the source is
// ever logged, never a value.
const (
	dbCredentialsFromOperator    = "operator environment"
	dbCredentialsFromTaskManager = "task-manager environment"
	dbCredentialsFromDatabase    = "task-manager-db environment"
	dbCredentialsFromDefaults    = "defaults"
)

// taskManagerDBCredentials is the login the task manager database queries use,
// and where it was found.
type taskManagerDBCredentials struct {
	user     string
	password string
	database string
	source   string
}

// resolveTaskManagerDBCredentials returns the login for the task manager
// database, resolving it on the first call of a run and caching it on the
// collect context so every collector shares one lookup (critique E1). It tries,
// in order (research R8):
//  1. a Prefect connection URL in the operator's environment;
//  2. a Prefect connection URL in the task-manager container's environment;
//  3. POSTGRES_USER or POSTGRES_PASSWORD, and POSTGRES_DB or
//     POSTGRES_DATABASE, in the task-manager-db container's environment, which
//     still answers when the Prefect server is down (critique X1), unless the
//     database runs outside the deployment and there is no such container;
//  4. the defaults the backup tool uses.
//
// It neither reads nor changes iops.config, so the backup tool's credentials
// stay separate. The `env` output of both containers holds secrets: it is
// parsed here and never written to the bundle or the log.
func resolveTaskManagerDBCredentials(cc *collectContext) taskManagerDBCredentials {
	if cc.dbCredentials != nil {
		return *cc.dbCredentials
	}

	creds := lookupTaskManagerDBCredentials(cc)
	logrus.Debugf("Using task manager database credentials from the %s", creds.source)
	cc.dbCredentials = &creds
	return creds
}

func lookupTaskManagerDBCredentials(cc *collectContext) taskManagerDBCredentials {
	for _, name := range prefectConnectionEnvVars {
		if conn := os.Getenv(name); conn != "" {
			if creds, ok := credentialsFromPrefectConnection(name, conn, dbCredentialsFromOperator); ok {
				return creds
			}
			break
		}
	}

	external := taskManagerDBIsExternal(cc)

	if envOut, err := cc.execDumpTimeout(collectExecTimeout, componentTaskManager, []string{"env"}); err != nil {
		logrus.Debugf("Could not read the task-manager environment for database credentials: %v", err)
	} else if name, conn := prefectConnectionFromEnv(envOut); conn != "" {
		if creds, ok := credentialsFromPrefectConnection(name, conn, dbCredentialsFromTaskManager); ok {
			if external {
				recordTaskManagerCredentialSource(cc, envOut, conn)
			}
			return creds
		}
	}

	if !external {
		if envOut, err := cc.execDumpTimeout(collectExecTimeout, serviceTaskManagerDB, []string{"env"}); err != nil {
			logrus.Debugf("Could not read the %s environment for database credentials: %v", serviceTaskManagerDB, err)
		} else if creds, ok := credentialsFromPostgresEnv(envOut); ok {
			return creds
		}
	}

	return taskManagerDBCredentials{
		user:     defaultPostgresUsername,
		password: defaultPostgresPassword,
		database: defaultPostgresDatabase,
		source:   dbCredentialsFromDefaults,
	}
}

// credentialsFromPrefectConnection parses the Prefect connection URL that the
// variable name holds in source. A URL that does not parse is ignored with a
// warning, and the lookup moves on to the next source. A user, password or
// database that the URL leaves out takes the default, as applyPostgresDefaults
// does for the backup tool.
func credentialsFromPrefectConnection(name, connStr, source string) (taskManagerDBCredentials, bool) {
	conn, err := parsePrefectConnection(connStr)
	if err != nil {
		warnUnparsablePrefectConnection(name, source, err)
		return taskManagerDBCredentials{}, false
	}
	return taskManagerDBCredentials{
		user:     cmp.Or(conn.user, defaultPostgresUsername),
		password: cmp.Or(conn.password, defaultPostgresPassword),
		database: cmp.Or(conn.database, defaultPostgresDatabase),
		source:   source,
	}, true
}

// credentialsFromPostgresEnv reads the database owner from the `env` output of
// task-manager-db. The official image names the database POSTGRES_DB, the
// bitnami image POSTGRES_DATABASE. The login is used when the user or the
// password is set. Without POSTGRES_USER, both images create the user
// postgres; without POSTGRES_PASSWORD, as when the image reads the password
// from POSTGRES_PASSWORD_FILE, the password takes the default.
func credentialsFromPostgresEnv(envOutput string) (taskManagerDBCredentials, bool) {
	user := envOutputValue(envOutput, "POSTGRES_USER")
	password := envOutputValue(envOutput, "POSTGRES_PASSWORD")
	if user == "" && password == "" {
		logrus.Debugf("The %s environment names neither a database user nor a password", serviceTaskManagerDB)
		return taskManagerDBCredentials{}, false
	}

	user = cmp.Or(user, defaultPostgresUsername)
	return taskManagerDBCredentials{
		user:     user,
		password: cmp.Or(password, defaultPostgresPassword),
		// Without POSTGRES_DB, the official image names the database after the user.
		database: cmp.Or(envOutputValue(envOutput, "POSTGRES_DB"), envOutputValue(envOutput, "POSTGRES_DATABASE"), user),
		source:   dbCredentialsFromDatabase,
	}, true
}

// passwordMask returns the mask for the password of c (research R10). A
// password equal to the user or the database name is not masked: that name is
// in the command and in PostgreSQL's error messages anyway, and masking it
// would hide only the name, for example the database in
// `database "prefect" does not exist` with the default login, whose password
// is also "prefect".
func (c taskManagerDBCredentials) passwordMask() func(string) string {
	if c.password == c.user || c.password == c.database {
		return maskSecretValue("")
	}
	return maskSecretValue(c.password)
}

// dbQuery is one query against the task manager database: the SQL, the time
// limit PostgreSQL enforces on it, and whether it reads every row of a table,
// which turns on the breakdown planner settings (research R4).
type dbQuery struct {
	sql       string
	limit     time.Duration
	breakdown bool
}

// dbSessionParameterAllowlist names every session parameter the tool may set
// through PGOPTIONS. PostgreSQL rejects the whole connection when the login may
// not set one of them (research R2), so each name here must be settable by any
// user: check that on a database owner without superuser rights before adding
// one. A unit test fails when buildPsqlCommand sets a name missing here.
var dbSessionParameterAllowlist = []string{
	"default_transaction_read_only",
	"statement_timeout",
	"TimeZone",
	"enable_hashjoin",
	"enable_mergejoin",
	"max_parallel_workers_per_gather",
}

// psqlWithPasswordFromStdin is the shell script that buildPsqlCommand runs in
// task-manager-db: it reads the password from the first line of stdin into
// PGPASSWORD, then runs psql with the script's arguments. The password is then
// in the environment of psql only, and in no argument of the docker, kubectl
// or psql process (ADR 0019).
const psqlWithPasswordFromStdin = `IFS= read -r PGPASSWORD; export PGPASSWORD; exec psql "$@"`

// buildPsqlCommand returns the command, the environment and the stdin for one
// psql query in task-manager-db (research R1, R2, R4). PostgreSQL enforces
// both the read-only transaction and the time limit through PGOPTIONS, so a
// query the tool stops waiting for still stops on the server. Breakdown
// queries also turn off hash joins, merge joins and parallel workers, so their
// joins use the primary-key index and never write temporary files to a disk
// that may be nearly full. The password goes on stdin, which
// psqlWithPasswordFromStdin reads into PGPASSWORD. The environment variables
// in env are not secret: docker and kubectl pass them as arguments.
func buildPsqlCommand(creds taskManagerDBCredentials, q dbQuery) (command []string, env map[string]string, stdin string) {
	command = append([]string{
		"sh", "-c", psqlWithPasswordFromStdin, "sh",
		"-h", "localhost", "-U", creds.user, "-d", creds.database,
	}, psqlQueryArgs(q)...)

	return command, psqlSessionEnv(q), creds.password + "\n"
}

// buildExternalPsqlCommand returns the command and the environment for one
// psql query against a task manager database outside the deployment, from the
// workload of session. The client connects to every host of the endpoint in
// order, on the TLS settings of session. The login is already in the
// workload's environment as PGUSER and PGPASSWORD, from its Secret or, in
// direct mode, from this process, so neither the command nor env holds it.
func buildExternalPsqlCommand(session *taskManagerDBSession, database string, q dbQuery) (command []string, env map[string]string) {
	hosts := make([]string, 0, len(session.db.endpoint.Hosts))
	ports := make([]string, 0, len(session.db.endpoint.Hosts))
	for _, host := range session.db.endpoint.Hosts {
		hosts = append(hosts, host.Host)
		ports = append(ports, strconv.Itoa(host.Port))
	}

	command = append([]string{
		"psql", "-h", strings.Join(hosts, ","), "-p", strings.Join(ports, ","), "-d", database,
	}, psqlQueryArgs(q)...)

	env = psqlSessionEnv(q)
	maps.Copy(env, session.clientEnv)
	return command, env
}

// psqlQueryArgs are the psql arguments that run q and print its result alone:
// no .psqlrc, no alignment, no header, and an error that stops psql.
func psqlQueryArgs(q dbQuery) []string {
	return []string{"-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-c", q.sql}
}

// psqlSessionEnv is the environment of one psql session for q: its name in
// PostgreSQL, the connection timeout, and the session parameters through
// PGOPTIONS.
func psqlSessionEnv(q dbQuery) map[string]string {
	options := []string{
		"default_transaction_read_only=on",
		fmt.Sprintf("statement_timeout=%d", statementTimeoutMillis(q.limit)),
		"TimeZone=UTC",
	}
	if q.breakdown {
		options = append(options, "enable_hashjoin=off", "enable_mergejoin=off", "max_parallel_workers_per_gather=0")
	}

	return map[string]string{
		"PGAPPNAME":         taskManagerDBAppName,
		"PGCONNECT_TIMEOUT": "10",
		"PGOPTIONS":         "-c " + strings.Join(options, " -c "),
	}
}

// statementTimeoutMillis renders a limit for statement_timeout, rounded up to a
// whole millisecond and never below 1: PostgreSQL reads 0 as no limit at all.
func statementTimeoutMillis(limit time.Duration) int64 {
	return max(1, (limit + time.Millisecond - 1).Milliseconds())
}

// dbQueryLimit returns the time limit of one query: base, or the value of
// dbQueryTimeoutEnvVar when it is shorter. The variable lets the end-to-end
// tests reach both limits in seconds and can never raise one
// (contracts/cli.md). It is read on the first call of a run and cached on the
// collect context, so a value that is not valid is reported once.
func (cc *collectContext) dbQueryLimit(base time.Duration) time.Duration {
	if cc.dbQueryLimitOverride == nil {
		override := dbQueryLimitOverrideFromEnv(os.Getenv)
		cc.dbQueryLimitOverride = &override
	}
	if *cc.dbQueryLimitOverride > 0 {
		return min(base, *cc.dbQueryLimitOverride)
	}
	return base
}

// dbQueryLimitOverrideFromEnv returns the value of dbQueryTimeoutEnvVar, or 0
// when it is not set. A value that does not parse or is not positive is
// ignored with a warning.
func dbQueryLimitOverrideFromEnv(getenv func(string) string) time.Duration {
	value := strings.TrimSpace(getenv(dbQueryTimeoutEnvVar))
	if value == "" {
		return 0
	}
	limit, err := time.ParseDuration(value)
	if err != nil || limit <= 0 {
		logrus.Warnf("Ignoring %s=%q: not a positive duration; using the default limits", dbQueryTimeoutEnvVar, value)
		return 0
	}
	return limit
}

// dbQueryErrorKind names the cause of a failed task manager database query
// (research R9). It starts the text of every *dbQueryError except a timeout's:
// the manifest reason of a failed storage query or breakdown catalog query,
// and the reason of a failed table in storage-breakdown.json. The breakdown
// collector's manifest reason for failed tables starts with
// "partial storage breakdown:" instead.
type dbQueryErrorKind string

const (
	dbQueryTimedOut      dbQueryErrorKind = "timed out"
	dbQueryPsqlMissing   dbQueryErrorKind = "psql missing"
	dbQueryLoginRejected dbQueryErrorKind = "login rejected"
	dbQueryTLSFailed     dbQueryErrorKind = "TLS failed"
	dbQueryNotReachable  dbQueryErrorKind = "not reachable"
	dbQueryFailed        dbQueryErrorKind = "query failed"
)

// dbQueryError is a failed task manager database query: its kind, the line of
// the error output that names the cause, and the limit PostgreSQL enforced.
type dbQueryError struct {
	kind   dbQueryErrorKind
	detail string
	limit  time.Duration
}

// Error returns the manifest reason: "timed out after <limit>", the format
// every collector uses for a timeout, or "<kind>: <detail>".
func (e *dbQueryError) Error() string {
	if e.kind == dbQueryTimedOut {
		return (&timeoutError{timeout: e.limit}).Error()
	}
	return string(e.kind) + ": " + e.detail
}

// Unwrap exposes a timeout as a *timeoutError, so the orchestrator and the
// aggregating helpers recognize it as they do for every other collector.
func (e *dbQueryError) Unwrap() error {
	if e.kind == dbQueryTimedOut {
		return &timeoutError{timeout: e.limit}
	}
	return nil
}

// exitCoder is the part of *exec.ExitError the classifier reads, so tests can
// stand in for a failed docker or kubectl exec.
type exitCoder interface {
	ExitCode() int
}

var _ exitCoder = (*exec.ExitError)(nil)

// execNoticePrefixes start the lines kubectl writes around the command's own
// error output: the container it picked in a multi-container pod, such as a
// CloudNativePG pod (critique E5), and the exit code it propagates. Neither
// names the cause, so the classifier never picks them as the detail.
var execNoticePrefixes = []string{"Defaulted container", "command terminated with exit code"}

// lineMarker matches one line of error output that contains every one of its
// parts. Parts are lower case and lines are compared in lower case, and a
// marker never matches across lines.
type lineMarker []string

func (m lineMarker) matches(line string) bool {
	lower := strings.ToLower(line)
	for _, part := range m {
		if !strings.Contains(lower, part) {
			return false
		}
	}
	return true
}

// Error output the classifier recognizes (research R2, R8, R9).
var (
	dbStatementTimeoutMarkers = []lineMarker{{"canceling statement due to statement timeout"}}
	// How sh reports a missing psql when psqlWithPasswordFromStdin runs it:
	// `sh: 1: exec: psql: not found` in dash, `sh: line 1: exec: psql: not
	// found` in bash, `sh: exec: line 0: psql: not found` in busybox.
	dbPsqlMissingMarkers   = []lineMarker{{"psql: not found"}}
	dbLoginRejectedMarkers = []lineMarker{
		{"password authentication failed"},
		{"no pg_hba.conf entry"},
		{`role "`, "does not exist"},
		{`database "`, "does not exist"},
	}
	// How libpq reports a TLS handshake or certificate check that failed,
	// which on a database outside the deployment is fixed through its
	// certificate authority or --external-db-insecure-tls, not the login.
	dbTLSFailedMarkers = []lineMarker{
		{"ssl error"},
		{"certificate verify failed"},
		{"server certificate for", "does not match host name"},
		{"server does not support ssl"},
		{"root certificate file"},
	}
	// "timeout expired" is how psql reports PGCONNECT_TIMEOUT running out.
	dbNotReachableMarkers = []lineMarker{
		{"could not connect to server"},
		{"could not translate host name"},
		{"connection refused"},
		{"connection timed out"},
		{"no route to host"},
		{"network is unreachable"},
		{"timeout expired"},
		{"is not running"},
		{"no pods found"},
		{"pod", "not found"},
	}
	// A line with one of these, compared as is, reads as the error itself.
	dbErrorDetailMarkers = []string{"ERROR", "FATAL", "psql:", "error", "Error"}
)

// classifyDBQueryFailure turns a failed psql exec into a *dbQueryError (research
// R9). A tool-side *timeoutError and PostgreSQL's statement timeout both give
// the timeout kind with the PostgreSQL limit, so the reason is the same
// whichever side stopped the query. The detail is the last line of the error
// output that reads as an error, else its last line, else the Go error text.
// The caller masks the password in the detail.
func classifyDBQueryFailure(err error, stdout, stderr string, limit time.Duration) *dbQueryError {
	stderrLines, stdoutLines := errorOutputLines(stderr), errorOutputLines(stdout)
	// The error output is stderr; a runtime that writes its own errors to
	// stdout leaves stderr empty.
	output := stderrLines
	if len(output) == 0 {
		output = stdoutLines
	}

	evidence := slices.Concat(stderrLines, stdoutLines)
	if err != nil {
		evidence = append(evidence, err.Error())
	}
	return &dbQueryError{
		kind:   dbQueryFailureKind(err, evidence),
		detail: dbQueryFailureDetail(err, output),
		limit:  limit,
	}
}

func dbQueryFailureKind(err error, evidence []string) dbQueryErrorKind {
	var timeout *timeoutError
	if errors.As(err, &timeout) || anyLineMatches(evidence, dbStatementTimeoutMarkers) {
		return dbQueryTimedOut
	}
	var coded exitCoder
	if errors.As(err, &coded) && coded.ExitCode() == 127 && anyLineMatches(evidence, dbPsqlMissingMarkers) {
		return dbQueryPsqlMissing
	}
	if anyLineMatches(evidence, dbLoginRejectedMarkers) {
		return dbQueryLoginRejected
	}
	if anyLineMatches(evidence, dbTLSFailedMarkers) {
		return dbQueryTLSFailed
	}
	if anyLineMatches(evidence, dbNotReachableMarkers) {
		return dbQueryNotReachable
	}
	return dbQueryFailed
}

func dbQueryFailureDetail(err error, output []string) string {
	for i := len(output) - 1; i >= 0; i-- {
		if slices.ContainsFunc(dbErrorDetailMarkers, func(marker string) bool { return strings.Contains(output[i], marker) }) {
			return output[i]
		}
	}
	if len(output) > 0 {
		return output[len(output)-1]
	}
	if err != nil {
		return err.Error()
	}
	return "no error output"
}

// errorOutputLines returns the non-empty lines of one output stream, trimmed,
// without kubectl's notices.
func errorOutputLines(output string) []string {
	lines := []string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		isNotice := slices.ContainsFunc(execNoticePrefixes, func(prefix string) bool { return strings.HasPrefix(line, prefix) })
		if line == "" || isNotice {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

func anyLineMatches(lines []string, markers []lineMarker) bool {
	for _, line := range lines {
		if slices.ContainsFunc(markers, func(m lineMarker) bool { return m.matches(line) }) {
			return true
		}
	}
	return false
}

// maskSecretValue returns a mask that replaces every occurrence of secret with
// maskedValue (research R10). It adds value-based masking to the key-name
// masking of ADR 0004. The password reaches psql on stdin and is in no command
// line, so no known output quotes it; the mask keeps it out of the bundle if
// an error message does. An empty secret masks nothing.
func maskSecretValue(secret string) func(string) string {
	if secret == "" {
		return func(s string) string { return s }
	}
	return func(s string) string { return strings.ReplaceAll(s, secret, maskedValue) }
}

// dbQueryResult is what one task manager database query returns: the command,
// for the failure diagnostics, and both output streams. The password is masked
// in the command and stderr, and in stdout when the query failed.
type dbQueryResult struct {
	command []string
	stdout  string
	stderr  string
}

// runTaskManagerDBQuery runs one read-only query with psql inside
// task-manager-db (research R1 to R3), or, while a collector holds a session
// on a database outside the deployment (openTaskManagerDB), in the workload of
// that session. The exec is bounded at the PostgreSQL limit plus
// collectDBQueryGrace, so PostgreSQL normally stops the query and reports it
// first, and the bound still catches a hung docker or kubectl. A failure is
// returned as a *dbQueryError. The password is masked in the returned command,
// stderr and the error text, and in stdout when the query failed (FR-017).
func runTaskManagerDBQuery(cc *collectContext, q dbQuery) (dbQueryResult, error) {
	creds := resolveTaskManagerDBCredentials(cc)
	mask := creds.passwordMask()

	if session := cc.taskManagerDBSession; session != nil {
		command, env := buildExternalPsqlCommand(session, creds.database, q)
		result := dbQueryResult{command: maskedCommand(command, mask)}
		stdout, stderr, err := cc.iops.execBoundedSeparate(cc.ctx, q.limit+collectDBQueryGrace, serviceTaskManagerDB, command, &ExecOptions{Pod: session.target, Env: env})
		return finishDBQuery(result, stdout, stderr, err, q.limit, mask)
	}

	command, env, stdin := buildPsqlCommand(creds, q)
	result := dbQueryResult{command: maskedCommand(command, mask)}

	// Only the bounded exec with stdin is allowed on the collect path; there is
	// no fallback to the unbounded Exec, or to an exec that would carry the
	// password in its arguments.
	execer, ok := cc.backend.(stdinExecer)
	if !ok {
		return result, &dbQueryError{
			kind:   dbQueryFailed,
			detail: fmt.Sprintf("%s environment does not support bounded exec with stdin for database queries", cc.backend.Name()),
			limit:  q.limit,
		}
	}

	stdout, stderr, err := execer.ExecStdinContext(cc.ctx, q.limit+collectDBQueryGrace, serviceTaskManagerDB, command, &ExecOptions{Env: env}, []byte(stdin))
	return finishDBQuery(result, stdout, stderr, err, q.limit, mask)
}

// maskedCommand returns command with mask applied to every argument.
func maskedCommand(command []string, mask func(string) string) []string {
	masked := make([]string, len(command))
	for i, arg := range command {
		masked[i] = mask(arg)
	}
	return masked
}

// finishDBQuery completes result from the outcome of one query exec, and
// classifies a failure into a *dbQueryError.
func finishDBQuery(result dbQueryResult, stdout, stderr string, err error, limit time.Duration, mask func(string) string) (dbQueryResult, error) {
	result.stderr = mask(stderr)
	if err != nil {
		// A failed query's stdout goes to <file>.err.txt as diagnostics.
		result.stdout = mask(stdout)
		// Classify the unmasked output, so a password that happens to be a word
		// of the error message cannot hide the cause, then mask the detail.
		queryErr := classifyDBQueryFailure(err, stdout, stderr, limit)
		queryErr.detail = mask(queryErr.detail)
		return result, queryErr
	}
	// A successful query's stdout is the query result the collectors parse, and
	// the command line never reaches it. Masking it would corrupt the result
	// when the password is a common word: with the default password "prefect",
	// the database name and event names such as prefect.flow-run.Completed.
	result.stdout = stdout
	return result, nil
}

// skipWhenTaskManagerDBAbsent is skipWhenServiceAbsent for task-manager-db,
// with a reason that points at the likely cause (FR-010): without the service,
// the task manager may use a PostgreSQL server outside the deployment, which
// the tool cannot reach. Enumeration errors leave the decision to run(), so the
// run records a real failure.
func skipWhenTaskManagerDBAbsent(cc *collectContext) (bool, string) {
	if skip, _ := skipWhenServiceAbsent(serviceTaskManagerDB)(cc); skip {
		return true, taskManagerDBNotDeployedReason
	}
	return false, ""
}
