package app

import (
	"fmt"
	"time"
)

// A task manager database outside the deployment has no task-manager-db
// container to run psql in. On Kubernetes, the storage collectors then reach it
// the way infrahub-backup does (external-database-backup.md): from this process
// when it runs as a pod in the namespace with psql (direct mode), or else from
// a short-lived Job of the tool's own, which the operator has to allow with
// --allow-external-db-job (ADR 0003). The endpoint and the TLS settings are
// the ones the backup tool resolves, and the queries are the same read-only,
// time-limited ones (ADR 0019).

// AllowExternalDBJobFlag is the infrahub-collect flag that lets the task
// manager database collectors create a short-lived Job in the namespace.
const AllowExternalDBJobFlag = "allow-external-db-job"

// taskManagerDBExternalReason is the skip reason of both storage collectors
// when the task manager database runs outside the deployment and the run may
// not create a Job to query it.
const taskManagerDBExternalReason = "the task manager database runs outside the deployment; set --" + AllowExternalDBJobFlag + " to query it from a short-lived Job in the namespace"

// externalTaskManagerDB is a task manager database outside the deployment,
// resolved once per run: where it is and what the client does about TLS.
type externalTaskManagerDB struct {
	endpoint *DatabaseEndpoint
	tls      externalTLSDecision
}

// taskManagerDBSession is where one collector's queries against an external
// task manager database run: the execution target, a Job's pod or this
// process, and the TLS settings of the client there.
type taskManagerDBSession struct {
	db        *externalTaskManagerDB
	target    string
	clientEnv map[string]string
}

// taskManagerDBIsExternal reports whether the task manager database was found
// to run outside the deployment. A location that could not be established is
// not external (ADR 0012): openTaskManagerDB reports it.
func taskManagerDBIsExternal(cc *collectContext) bool {
	location, err := locateServiceIn(cc.backend)(serviceTaskManagerDB)
	return err == nil && location == EndpointLocationExternal
}

// skipTaskManagerDBCollector is the skip precondition of both storage
// collectors. Inside the deployment, they are skipped when task-manager-db has
// no replica. Outside it, they are skipped when the queries cannot run in this
// process and the operator did not allow a Job. A location that could not be
// established leaves the decision to run(), so the run records a failure.
func skipTaskManagerDBCollector(cc *collectContext) (bool, string) {
	location, err := locateServiceIn(cc.backend)(serviceTaskManagerDB)
	if err != nil {
		return false, ""
	}
	if location != EndpointLocationExternal {
		return skipWhenTaskManagerDBAbsent(cc)
	}
	if cc.opts.AllowExternalDBJob || externalQueriesRunInProcess(cc) {
		return false, ""
	}
	return true, taskManagerDBExternalReason
}

// externalQueriesRunInProcess reports whether this process can run psql
// against an external database itself (direct mode, FR-032). It reads the host
// without recording a decision, so the log line that names where the tools
// run comes from startExternalQueryWorkload, when they do.
func externalQueriesRunInProcess(cc *collectContext) bool {
	k, ok := cc.backend.(*KubernetesBackend)
	if !ok || cc.iops == nil {
		return false
	}
	return cc.iops.directHost().detectDirectMode(k.namespace, []string{serviceTaskManagerDB}).direct
}

// resolveExternalTaskManagerDB resolves the endpoint and the TLS decision of
// the external task manager database on the first call of a run, and caches
// them on the collect context. The endpoint comes from the Prefect connection
// URL of the task-manager container, or from --postgres-address, as for
// infrahub-backup; resolving it reads that container's environment and
// creates nothing.
func resolveExternalTaskManagerDB(cc *collectContext) (*externalTaskManagerDB, error) {
	if cc.externalTaskManagerDB != nil {
		return cc.externalTaskManagerDB, nil
	}

	queries, err := cc.iops.deploymentQueries()
	if err != nil {
		return nil, err
	}
	endpoint, err := cc.iops.resolveEndpointWith(queries, serviceTaskManagerDB)
	if err != nil {
		return nil, err
	}

	tls := resolveExternalTLS(serviceTaskManagerDB, cc.iops.config.ExternalDB, cc.iops.config.ExternalDB.PostgresTLS)
	tls.Report()

	cc.externalTaskManagerDB = &externalTaskManagerDB{endpoint: endpoint, tls: tls}
	return cc.externalTaskManagerDB, nil
}

// openTaskManagerDB prepares the task manager database for the queries of one
// collector and returns how to give it back. Inside the deployment, there is
// nothing to prepare. Outside it, it starts the workload the queries run in,
// with a deadline for calls queries under bound each, places the deployment's
// certificate authority there, and holds the session on the collect context
// until the release.
func openTaskManagerDB(cc *collectContext, calls int, bound time.Duration) (func(), error) {
	location, err := locateServiceIn(cc.backend)(serviceTaskManagerDB)
	if err != nil {
		return nil, err
	}
	if location != EndpointLocationExternal {
		return func() {}, nil
	}

	db, err := resolveExternalTaskManagerDB(cc)
	if err != nil {
		return nil, err
	}

	creds := resolveTaskManagerDBCredentials(cc)
	userVar, passwordVar, err := transientCredentialNames(serviceTaskManagerDB)
	if err != nil {
		return nil, err
	}

	target, release, err := cc.iops.startExternalQueryWorkload(
		serviceTaskManagerDB,
		map[string]string{userVar: creds.user, passwordVar: creds.password},
		externalDBWorkloadDeadline(calls, bound),
		cc.opts.AllowExternalDBJob,
	)
	if err != nil {
		return nil, fmt.Errorf("could not start the client for the external %s database: %w", serviceTaskManagerDB, err)
	}

	cc.taskManagerDBSession = &taskManagerDBSession{
		db:        db,
		target:    target,
		clientEnv: cc.iops.postgresClientEnv(target, db.tls),
	}
	return func() {
		cc.taskManagerDBSession = nil
		release()
	}, nil
}

// recordTaskManagerCredentialSource records which variables of the
// task-manager environment held the user and the password of its Prefect
// connection URL connStr, so a Job can reference the deployment's own Secret
// for them instead of creating one (external_credential_refs.go). Nothing is
// recorded unless the URL states both: a default is not what any Secret of the
// deployment holds.
func recordTaskManagerCredentialSource(cc *collectContext, envOut, connStr string) {
	if cc.iops == nil {
		return
	}
	conn, err := parsePrefectConnection(connStr)
	if err != nil || conn.user == "" || conn.password == "" {
		return
	}

	env := envValues(envOut)
	cc.iops.recordDeploymentCredentials(serviceTaskManagerDB, deploymentCredentialSource{
		component: componentTaskManager,
		username:  envNamesHolding(env, conn.user, prefectUserEnvVars),
		password:  envNamesHolding(env, conn.password, prefectPasswordEnvVars),
	})
}
