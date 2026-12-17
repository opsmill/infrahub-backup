package app

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
)

func newTestOps() *InfrahubOps {
	return &InfrahubOps{config: &Configuration{}}
}

func TestApplyPrefectConnection(t *testing.T) {
	tests := []struct {
		name     string
		connStr  string
		database string
		username string
		password string
	}{
		{
			name:     "prefect-helm async driver",
			connStr:  "postgresql+asyncpg://prefect:prefect-rocks@release-postgresql:5432/prefect",
			database: "prefect",
			username: "prefect",
			password: "prefect-rocks",
		},
		{
			name:     "plain postgres scheme",
			connStr:  "postgres://prefect:s3cr3t@db:5432/server",
			database: "server",
			username: "prefect",
			password: "s3cr3t",
		},
		{
			name:    "empty connection string leaves config untouched",
			connStr: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			iops := newTestOps()
			iops.applyPrefectConnection(prefectConnectionEnvVars[0], dbCredentialsFromOperator, tt.connStr)

			if iops.config.PostgresDatabase != tt.database {
				t.Errorf("database = %q, want %q", iops.config.PostgresDatabase, tt.database)
			}
			if iops.config.PostgresUsername != tt.username {
				t.Errorf("username = %q, want %q", iops.config.PostgresUsername, tt.username)
			}
			if iops.config.PostgresPassword != tt.password {
				t.Errorf("password = %q, want %q", iops.config.PostgresPassword, tt.password)
			}
		})
	}
}

// TestLoadCredentialsFromEnvironmentPrefect3 verifies the Prefect 3.x env var
// (used by current prefect-helm) is discovered, not just the legacy 2.x name.
func TestLoadCredentialsFromEnvironmentPrefect3(t *testing.T) {
	t.Setenv("PREFECT_API_DATABASE_CONNECTION_URL", "")
	t.Setenv("PREFECT_SERVER_DATABASE_CONNECTION_URL", "postgresql+asyncpg://prefect:pw3@db:5432/prefect")

	iops := newTestOps()
	iops.loadCredentialsFromEnvironment()

	if iops.config.PostgresUsername != "prefect" {
		t.Errorf("username = %q, want %q", iops.config.PostgresUsername, "prefect")
	}
	if iops.config.PostgresPassword != "pw3" {
		t.Errorf("password = %q, want %q", iops.config.PostgresPassword, "pw3")
	}
}

// TestLoadCredentialsFromEnvironmentPrefect2 verifies the legacy env var still works.
func TestLoadCredentialsFromEnvironmentPrefect2(t *testing.T) {
	t.Setenv("PREFECT_SERVER_DATABASE_CONNECTION_URL", "")
	t.Setenv("PREFECT_API_DATABASE_CONNECTION_URL", "postgres://prefect:pw2@db:5432/prefect")

	iops := newTestOps()
	iops.loadCredentialsFromEnvironment()

	if iops.config.PostgresPassword != "pw2" {
		t.Errorf("password = %q, want %q", iops.config.PostgresPassword, "pw2")
	}
}

// TestLoadCredentialsFromEnvironmentPrefersServerName ensures the newer Prefect 3.x
// connection URL wins when both env vars are present.
func TestLoadCredentialsFromEnvironmentPrefersServerName(t *testing.T) {
	t.Setenv("PREFECT_SERVER_DATABASE_CONNECTION_URL", "postgres://prefect:server-pw@db:5432/prefect")
	t.Setenv("PREFECT_API_DATABASE_CONNECTION_URL", "postgres://prefect:api-pw@db:5432/prefect")

	iops := newTestOps()
	iops.loadCredentialsFromEnvironment()

	if iops.config.PostgresPassword != "server-pw" {
		t.Errorf("password = %q, want %q (PREFECT_SERVER_* should win)", iops.config.PostgresPassword, "server-pw")
	}
}

// TestApplyPrefectConnectionKeepsHostAndPort is T009's point: the host and port
// the connection URL carries are the deployment's only record of where the
// task-manager database lives, so they are kept instead of discarded. They land
// in the discovered endpoint rather than in the configured address, so that
// --postgres-address still overrides them.
func TestApplyPrefectConnectionKeepsHostAndPort(t *testing.T) {
	tests := []struct {
		name    string
		connStr string
		host    string
		port    int
	}{
		{
			name:    "external host and explicit port",
			connStr: "postgresql+asyncpg://prefect:prefect-rocks@pg.example.com:6432/prefect",
			host:    "pg.example.com",
			port:    6432,
		},
		{
			name:    "in-deployment service name",
			connStr: "postgres://prefect:s3cr3t@task-manager-db:5432/prefect",
			host:    "task-manager-db",
			port:    5432,
		},
		{
			name:    "empty connection string leaves the endpoint untouched",
			connStr: "",
		},
		{
			name:    "unparseable connection string leaves the endpoint untouched",
			connStr: "postgres://prefect:pw@[::1:5432/prefect",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			iops := newTestOps()
			iops.applyPrefectConnection(prefectConnectionEnvVars[0], dbCredentialsFromOperator, tt.connStr)

			if iops.discoveredPostgres.Address != tt.host {
				t.Errorf("discovered address = %q, want %q", iops.discoveredPostgres.Address, tt.host)
			}
			if iops.discoveredPostgres.ClientPort != tt.port {
				t.Errorf("discovered client port = %d, want %d", iops.discoveredPostgres.ClientPort, tt.port)
			}
			if iops.config.ExternalDB.PostgresAddress != "" {
				t.Errorf("configured address = %q, want it left to the operator's override", iops.config.ExternalDB.PostgresAddress)
			}
		})
	}
}

// TestApplyNeo4jEnvironment is T008's point: the address, port, protocol and TLS
// settings the deployment already exports are read rather than ignored.
func TestApplyNeo4jEnvironment(t *testing.T) {
	tests := []struct {
		name         string
		envOut       string
		wantAddress  string
		wantPort     int
		wantProtocol string
		wantTLS      ExternalDBTLS
	}{
		{
			name: "single external host",
			envOut: strings.Join([]string{
				"INFRAHUB_DB_ADDRESS=neo4j.example.com",
				"INFRAHUB_DB_PORT=7688",
				"INFRAHUB_DB_PROTOCOL=bolt",
			}, "\n"),
			wantAddress:  "neo4j.example.com",
			wantPort:     7688,
			wantProtocol: "bolt",
		},
		{
			name: "cluster member list and routed protocol",
			envOut: strings.Join([]string{
				"PATH=/usr/local/bin",
				"INFRAHUB_DB_ADDRESS=core-1:7688,core-2,core-3",
				"INFRAHUB_DB_PROTOCOL=neo4j",
			}, "\n"),
			wantAddress:  "core-1:7688,core-2,core-3",
			wantProtocol: "neo4j",
		},
		{
			name: "TLS settings are read as the deployment wrote them",
			envOut: strings.Join([]string{
				"INFRAHUB_DB_ADDRESS=neo4j.example.com",
				"INFRAHUB_DB_TLS_ENABLED=true",
				"INFRAHUB_DB_TLS_INSECURE=1",
				"INFRAHUB_DB_TLS_CA_FILE=/certs/ca.pem",
			}, "\n"),
			wantAddress: "neo4j.example.com",
			wantTLS:     ExternalDBTLS{Enabled: true, Insecure: true, CAFile: "/certs/ca.pem"},
		},
		{
			name: "TLS explicitly disabled stays disabled",
			envOut: strings.Join([]string{
				"INFRAHUB_DB_TLS_ENABLED=false",
			}, "\n"),
		},
		{
			name: "unreadable port and TLS switch are ignored rather than guessed",
			envOut: strings.Join([]string{
				"INFRAHUB_DB_ADDRESS=neo4j.example.com",
				"INFRAHUB_DB_PORT=bolt",
				"INFRAHUB_DB_TLS_ENABLED=maybe",
			}, "\n"),
			wantAddress: "neo4j.example.com",
		},
		{
			name: "empty values are treated as unset",
			envOut: strings.Join([]string{
				"INFRAHUB_DB_ADDRESS=",
				"INFRAHUB_DB_PORT=",
				"INFRAHUB_DB_PROTOCOL=",
				"INFRAHUB_DB_TLS_CA_FILE=",
			}, "\n"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			iops := newTestOps()
			iops.applyNeo4jEnvironment(tt.envOut)

			if iops.discoveredNeo4j.Address != tt.wantAddress {
				t.Errorf("discovered address = %q, want %q", iops.discoveredNeo4j.Address, tt.wantAddress)
			}
			if iops.discoveredNeo4j.ClientPort != tt.wantPort {
				t.Errorf("discovered client port = %d, want %d", iops.discoveredNeo4j.ClientPort, tt.wantPort)
			}
			if iops.config.ExternalDB.Neo4jProtocol != tt.wantProtocol {
				t.Errorf("protocol = %q, want %q", iops.config.ExternalDB.Neo4jProtocol, tt.wantProtocol)
			}
			if iops.config.ExternalDB.Neo4jTLS != tt.wantTLS {
				t.Errorf("TLS = %+v, want %+v", iops.config.ExternalDB.Neo4jTLS, tt.wantTLS)
			}
			if iops.config.ExternalDB.Neo4jAddress != "" {
				t.Errorf("configured address = %q, want it left to the operator's override", iops.config.ExternalDB.Neo4jAddress)
			}
		})
	}
}

// TestApplyNeo4jEnvironmentCredentialsUnchanged is FR-015: a deployment that sets
// none of the new settings behaves exactly as before. The credentials are read as
// they always were, an already-configured value is still not overwritten, and
// nothing external is engaged.
func TestApplyNeo4jEnvironmentCredentialsUnchanged(t *testing.T) {
	envOut := strings.Join([]string{
		"PATH=/usr/local/bin",
		"INFRAHUB_DB_DATABASE=infrahub",
		"INFRAHUB_DB_USERNAME=neo4j",
		"INFRAHUB_DB_PASSWORD=admin",
	}, "\n")

	iops := newTestOps()
	iops.applyNeo4jEnvironment(envOut)

	if iops.config.Neo4jDatabase != "infrahub" {
		t.Errorf("database = %q, want %q", iops.config.Neo4jDatabase, "infrahub")
	}
	if iops.config.Neo4jUsername != "neo4j" {
		t.Errorf("username = %q, want %q", iops.config.Neo4jUsername, "neo4j")
	}
	if iops.config.Neo4jPassword != "admin" {
		t.Errorf("password = %q, want %q", iops.config.Neo4jPassword, "admin")
	}
	if (iops.discoveredNeo4j != discoveredEndpoint{}) {
		t.Errorf("discovered endpoint = %+v, want nothing discovered", iops.discoveredNeo4j)
	}
	if (iops.config.ExternalDB != ExternalDBConfig{}) {
		t.Errorf("external configuration = %+v, want it untouched", iops.config.ExternalDB)
	}

	// An existing value still wins over the container's, as it did before.
	configured := newTestOps()
	configured.config.Neo4jPassword = "from-the-operator"
	configured.applyNeo4jEnvironment(envOut)

	if configured.config.Neo4jPassword != "from-the-operator" {
		t.Errorf("password = %q, want the already-configured value to survive", configured.config.Neo4jPassword)
	}
}

// TestApplyPrefectEndpointAdoptsOnlyAStatedHost is finding 18 at the point
// where it decides what the tool will connect to — and, on the restore path,
// write into.
//
// pgx.ParseConfig fills a Host and Port the connection string did not give it,
// from libpq's defaults: PGHOST and PGPORT out of the *operator's* own
// environment, and failing those a local socket directory. Adopting its parse
// therefore turned a URL with no host into a "discovered external database"
// pointing at whatever machine the tool was running on.
func TestApplyPrefectEndpointAdoptsOnlyAStatedHost(t *testing.T) {
	t.Setenv("PGHOST", "the-operators-laptop.local")
	t.Setenv("PGPORT", "15432")

	t.Run("a URL that states no host discovers nothing", func(t *testing.T) {
		iops := newTestOps()
		iops.applyPrefectConnection(prefectConnectionEnvVars[0], dbCredentialsFromOperator, "postgres:///prefect")
		if !iops.discoveredPostgres.read {
			t.Fatal("applyPrefectConnection() did not record the read, want it recorded: the URL is well-formed, it just names no host")
		}

		if iops.discoveredPostgres.Address != "" {
			t.Errorf("discovered address = %q, want none: the URL named no host, and the operator's PGHOST is not the deployment's database",
				iops.discoveredPostgres.Address)
		}
		if iops.discoveredPostgres.ClientPort != 0 {
			t.Errorf("discovered client port = %d, want none: the URL named no port", iops.discoveredPostgres.ClientPort)
		}
		// The credentials it did state are still applied.
		if iops.config.PostgresDatabase != "prefect" {
			t.Errorf("database = %q, want prefect: only the endpoint is withheld", iops.config.PostgresDatabase)
		}
	})

	t.Run("a URL that states a host discovers it", func(t *testing.T) {
		iops := newTestOps()
		iops.applyPrefectConnection(prefectConnectionEnvVars[0], dbCredentialsFromOperator, "postgresql+asyncpg://prefect:pw@pg.example.com:6432/prefect")

		if iops.discoveredPostgres.Address != "pg.example.com" {
			t.Errorf("discovered address = %q, want pg.example.com", iops.discoveredPostgres.Address)
		}
		if iops.discoveredPostgres.ClientPort != 6432 {
			t.Errorf("discovered client port = %d, want 6432", iops.discoveredPostgres.ClientPort)
		}
	})

	t.Run("a host stated as a query parameter is read", func(t *testing.T) {
		iops := newTestOps()
		iops.applyPrefectConnection(prefectConnectionEnvVars[0], dbCredentialsFromOperator, "postgres://prefect:pw@/prefect?host=/var/run/postgresql&port=5433")

		if iops.discoveredPostgres.Address != "/var/run/postgresql" {
			t.Errorf("discovered address = %q, want the socket directory the URL named", iops.discoveredPostgres.Address)
		}
		if iops.discoveredPostgres.ClientPort != 5433 {
			t.Errorf("discovered client port = %d, want 5433", iops.discoveredPostgres.ClientPort)
		}
	})

	t.Run("the keyword form is read too", func(t *testing.T) {
		iops := newTestOps()
		iops.applyPrefectConnection(prefectConnectionEnvVars[0], dbCredentialsFromOperator, "host=pg.example.com port=6432 user=prefect password=pw dbname=prefect")

		if iops.discoveredPostgres.Address != "pg.example.com" {
			t.Errorf("discovered address = %q, want pg.example.com", iops.discoveredPostgres.Address)
		}
		if iops.discoveredPostgres.ClientPort != 6432 {
			t.Errorf("discovered client port = %d, want 6432", iops.discoveredPostgres.ClientPort)
		}
	})

	t.Run("a port outside the usable range is not stated", func(t *testing.T) {
		iops := newTestOps()
		iops.discoveredPostgres.ClientPort = 5432
		iops.applyPrefectEndpointFrom(prefectConnectionEnvVars[0], "postgres://prefect:pw@pg.example.com/prefect?port=0")

		if iops.discoveredPostgres.ClientPort != 5432 {
			t.Errorf("discovered client port = %d, want the previous value left alone", iops.discoveredPostgres.ClientPort)
		}
	})
}

// TestLoadCredentialsFromEnvironmentRecordsOnlyAReadItMade is the other half of
// finding 18. discoveredPostgres.read suppresses the deployment-side discovery
// read, and it was set from the operator's environment whether or not the URL
// there could be parsed — so one typo in a variable permanently suppressed the
// read that would have supplied the endpoint, and the run went looking for a
// database it had no address for.
func TestLoadCredentialsFromEnvironmentRecordsOnlyAReadItMade(t *testing.T) {
	t.Run("an unparseable URL leaves the deployment read outstanding", func(t *testing.T) {
		t.Setenv("PREFECT_SERVER_DATABASE_CONNECTION_URL", "postgres://prefect:pw@[::1:5432/prefect")
		iops := newTestOps()

		iops.loadCredentialsFromEnvironment()

		if iops.discoveredPostgres.read {
			t.Error("discovery was recorded as done from a URL that could not be read; the deployment's own connection string is never consulted after this")
		}
	})

	t.Run("a URL that was read records the read", func(t *testing.T) {
		t.Setenv("PREFECT_SERVER_DATABASE_CONNECTION_URL", "postgres://prefect:pw@pg.example.com:6432/prefect")
		iops := newTestOps()

		iops.loadCredentialsFromEnvironment()

		if !iops.discoveredPostgres.read {
			t.Error("discovery was not recorded as done from a URL that supplied the endpoint")
		}
		if iops.discoveredPostgres.Address != "pg.example.com" {
			t.Errorf("discovered address = %q, want pg.example.com", iops.discoveredPostgres.Address)
		}
	})
}

// prefectEnvBackend answers `env` in the task-manager container with a scripted
// dump, which is what fetchPostgresCredentials reads.
type prefectEnvBackend struct {
	bareBackend
	env string
}

func (b *prefectEnvBackend) Exec(service string, command []string, opts *ExecOptions) (string, error) {
	if service == "task-manager" && len(command) > 0 && command[0] == "env" {
		return b.env, nil
	}

	return "", nil
}

// TestFetchPostgresCredentialsRecordsOnlyAReadItMade is T106: the same defect
// TestLoadCredentialsFromEnvironmentRecordsOnlyAReadItMade fixed at the other
// call site of applyPrefectConnection. The bool exists to say "nothing was
// applied"; discarding it and recording the read anyway suppresses
// ensurePostgresDiscovery, the one read that supplies the endpoint a restore
// writes into.
func TestFetchPostgresCredentialsRecordsOnlyAReadItMade(t *testing.T) {
	tests := []struct {
		name string
		env  string
		read bool
		addr string
	}{
		{
			name: "a URL that was read records the read",
			env:  "PREFECT_API_DATABASE_CONNECTION_URL=postgres://prefect:pw@pg.example.com:6432/prefect\n",
			read: true,
			addr: "pg.example.com",
		},
		{
			// One typo in the deployment's own variable. The URL applied
			// nothing, so the question has not been answered and the external
			// path must still ask it.
			name: "an unparseable URL leaves the deployment read outstanding",
			env:  "PREFECT_API_DATABASE_CONNECTION_URL=postgres://prefect:pw@[::1:6432/prefect\n",
		},
		{
			// A container that exports no connection URL at all is the same
			// case: there is nothing to have read.
			name: "a container exporting no connection URL records nothing",
			env:  "PATH=/usr/bin\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			iops := newTestOps()
			iops.backend = &prefectEnvBackend{env: tt.env}

			if err := iops.fetchPostgresCredentials(); err != nil {
				t.Fatalf("fetchPostgresCredentials() error = %v", err)
			}

			if iops.discoveredPostgres.read != tt.read {
				t.Errorf("discoveredPostgres.read = %t, want %t", iops.discoveredPostgres.read, tt.read)
			}
			if iops.discoveredPostgres.Address != tt.addr {
				t.Errorf("discovered address = %q, want %q", iops.discoveredPostgres.Address, tt.addr)
			}
		})
	}
}

// TestStatedPrefectSSLRootCert is the discovery half of T110: `verify-full` was
// set with no trust anchor beside it, while the anchor the deployment's own
// client uses is stated in the connection URL this tool already reads.
func TestStatedPrefectSSLRootCert(t *testing.T) {
	tests := []struct {
		name    string
		connStr string
		want    string
	}{
		{
			name:    "the URL form",
			connStr: "postgres://prefect:pw@pg.example.com:6432/prefect?sslmode=verify-full&sslrootcert=/etc/ssl/pg-ca.pem",
			want:    "/etc/ssl/pg-ca.pem",
		},
		{
			name:    "the driver-qualified scheme Prefect writes",
			connStr: "postgresql+asyncpg://prefect:pw@pg.example.com/prefect?sslrootcert=/certs/ca.crt",
			want:    "/certs/ca.crt",
		},
		{
			name:    "the keyword form",
			connStr: "host=pg.example.com port=6432 dbname=prefect sslrootcert='/certs/ca.crt'",
			want:    "/certs/ca.crt",
		},
		{
			name:    "the keyword form with a space in the quoted path",
			connStr: "host=pg.example.com sslrootcert='/certs/my ca.crt' dbname=prefect",
			want:    "/certs/my ca.crt",
		},
		{name: "a URL naming no authority", connStr: "postgres://prefect:pw@pg.example.com/prefect"},
		{name: "nothing at all", connStr: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if conn, _ := parsePrefectConnection(tt.connStr); conn.caFile != tt.want {
				t.Errorf("parsePrefectConnection(%q) CA = %q, want %q", tt.connStr, conn.caFile, tt.want)
			}
		})
	}

	// It reaches the configuration the client env is built from, which is the
	// step that was missing: the CA was read into a log string and nowhere else.
	t.Run("the discovered authority reaches the configuration", func(t *testing.T) {
		iops := newTestOps()
		iops.applyPrefectEndpointFrom(prefectConnectionEnvVars[0], "postgres://prefect:pw@pg.example.com:6432/prefect?sslrootcert=/etc/ssl/pg-ca.pem")

		if got := iops.config.ExternalDB.PostgresTLS.CAFile; got != "/etc/ssl/pg-ca.pem" {
			t.Errorf("ExternalDB.PostgresTLS.CAFile = %q, want the authority the deployment states", got)
		}
	})
}

// TestStatedKeywordFields pins the keyword/value form to libpq's reading of it.
// It split on whitespace, so a quoted value holding a space was cut at the
// space and a run discovered part of a certificate path or a host.
func TestStatedKeywordFields(t *testing.T) {
	tests := []struct {
		name    string
		connStr string
		want    map[string]string
		wantErr string
	}{
		{
			name:    "plain values",
			connStr: "host=pg.example.com port=6432 dbname=prefect",
			want:    map[string]string{"host": "pg.example.com", "port": "6432", "dbname": "prefect"},
		},
		{
			name:    "a quoted value with spaces",
			connStr: "host=pg.example.com sslrootcert='/etc/ssl/my certs/ca.crt' port=6432",
			want:    map[string]string{"host": "pg.example.com", "sslrootcert": "/etc/ssl/my certs/ca.crt", "port": "6432"},
		},
		{
			name:    "whitespace around the equals sign",
			connStr: "host = pg.example.com  port= 6432 dbname =prefect",
			want:    map[string]string{"host": "pg.example.com", "port": "6432", "dbname": "prefect"},
		},
		{
			name:    "escaped quote and backslash inside quotes",
			connStr: `password='it\'s a \\ secret' host=db`,
			want:    map[string]string{"password": `it's a \ secret`, "host": "db"},
		},
		{
			name:    "escaped space outside quotes",
			connStr: `sslrootcert=/certs/my\ ca.crt`,
			want:    map[string]string{"sslrootcert": "/certs/my ca.crt"},
		},
		{
			name:    "an empty quoted value",
			connStr: "host='' port=5432",
			want:    map[string]string{"host": "", "port": "5432"},
		},
		{
			name:    "keywords are lower-cased",
			connStr: "HOST=pg.example.com",
			want:    map[string]string{"host": "pg.example.com"},
		},
		{name: "nothing at all", connStr: "   ", want: map[string]string{}},
		{
			name:    "an unterminated quote",
			connStr: "host=pg.example.com sslrootcert='/etc/ssl/my certs/ca.crt",
			wantErr: "unterminated quoted value",
		},
		{
			name:    "a keyword with no equals sign",
			connStr: "host=pg.example.com prefect",
			wantErr: "missing",
		},
		{
			name:    "a value with no keyword",
			connStr: "=pg.example.com",
			wantErr: "no keyword",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := statedKeywordFields(tt.connStr)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("statedKeywordFields(%q) = %v, %v; want an error containing %q", tt.connStr, got, err, tt.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatalf("statedKeywordFields(%q) error = %v, want nil", tt.connStr, err)
			}
			if !maps.Equal(got, tt.want) {
				t.Errorf("statedKeywordFields(%q) = %v, want %v", tt.connStr, got, tt.want)
			}
		})
	}

	// A string libpq would refuse states nothing: a truncated path is worse
	// than none, because the run would then verify against the wrong file.
	if conn, err := parsePrefectConnection("host=pg.example.com port=6432 sslrootcert='/etc/ssl/ca.crt"); err == nil || conn != (prefectConnection{}) {
		t.Errorf("parsePrefectConnection() = %+v, %v; want nothing stated and an error for an unterminated quote", conn, err)
	}
}

func TestPrefectConnectionFromEnv(t *testing.T) {
	const (
		prefect3 = "postgresql+asyncpg://prefect:server-pw@db:5432/prefect"
		prefect2 = "postgresql+asyncpg://prefect:api-pw@db:5432/prefect"
	)
	tests := []struct {
		name      string
		envOutput string
		wantName  string
		want      string
	}{
		{
			name:      "Prefect 3 variable listed first wins",
			envOutput: "PATH=/usr/bin\nPREFECT_SERVER_DATABASE_CONNECTION_URL=" + prefect3 + "\nPREFECT_API_DATABASE_CONNECTION_URL=" + prefect2 + "\n",
			wantName:  "PREFECT_SERVER_DATABASE_CONNECTION_URL",
			want:      prefect3,
		},
		{
			name:      "Prefect 3 variable listed last wins",
			envOutput: "PREFECT_API_DATABASE_CONNECTION_URL=" + prefect2 + "\nHOME=/root\nPREFECT_SERVER_DATABASE_CONNECTION_URL=" + prefect3,
			wantName:  "PREFECT_SERVER_DATABASE_CONNECTION_URL",
			want:      prefect3,
		},
		{
			name:      "Prefect 2 variable alone",
			envOutput: "HOME=/root\nPREFECT_API_DATABASE_CONNECTION_URL=" + prefect2 + "\n",
			wantName:  "PREFECT_API_DATABASE_CONNECTION_URL",
			want:      prefect2,
		},
		{
			name:      "empty Prefect 3 variable falls back to Prefect 2",
			envOutput: "PREFECT_SERVER_DATABASE_CONNECTION_URL=\nPREFECT_API_DATABASE_CONNECTION_URL=" + prefect2 + "\n",
			wantName:  "PREFECT_API_DATABASE_CONNECTION_URL",
			want:      prefect2,
		},
		{
			name:      "no connection variable",
			envOutput: "PATH=/usr/bin\nHOME=/root\n",
		},
		{
			name:      "empty output",
			envOutput: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if name, got := prefectConnectionFromEnv(tt.envOutput); name != tt.wantName || got != tt.want {
				t.Errorf("prefectConnectionFromEnv() = %q, %q, want %q, %q", name, got, tt.wantName, tt.want)
			}
		})
	}
}

// unparsablePrefectPassword holds an unencoded "#", so a connection URL with
// it does not parse, and Go's parse error quotes the part before the "#"
// (`invalid port ":Kx9q" after host`). Both parts are words of no other text,
// so finding either in a warning means the password leaked.
const unparsablePrefectPassword = "Kx9q#Wz3v"

// unparsablePrefectURL returns a Prefect connection URL that does not parse
// because password is not percent-encoded.
func unparsablePrefectURL(password string) string {
	return "postgresql+asyncpg://owner:" + password + "@task-manager-db:5432/prefect"
}

// warningMessages returns the messages of the warnings that hook recorded.
func warningMessages(hook *logrustest.Hook) []string {
	messages := []string{}
	for _, entry := range hook.AllEntries() {
		if entry.Level == logrus.WarnLevel {
			messages = append(messages, entry.Message)
		}
	}
	return messages
}

// assertUnparsableURLWarning checks the warning about a Prefect connection URL
// that does not parse: it names the variable and where it was found, gives the
// hint, and holds neither the URL, the password nor any part of the password
// around its special character (FR-017).
func assertUnparsableURLWarning(t *testing.T, warnings []string, variable, source, url, password string) {
	t.Helper()
	if len(warnings) != 1 {
		t.Fatalf("warnings = %q, want one about %s", warnings, variable)
	}
	message := warnings[0]
	for _, want := range []string{variable, "from the " + source, "percent-encode special characters in the password"} {
		if !strings.Contains(message, want) {
			t.Errorf("warning %q does not hold %q", message, want)
		}
	}
	for _, other := range prefectConnectionEnvVars {
		if other != variable && strings.Contains(message, other) {
			t.Errorf("warning %q names %s, want only %s", message, other, variable)
		}
	}
	secrets := slices.Concat([]string{url, password}, strings.FieldsFunc(password, func(r rune) bool { return r == '#' || r == '/' }))
	for _, secret := range secrets {
		if strings.Contains(message, secret) {
			t.Errorf("warning %q holds %q from the connection URL", message, secret)
		}
	}
}

// TestLoadCredentialsFromEnvironment_WarnsOnUnparsableURL covers the backup
// tool's lookup in the operator's environment: a URL that does not parse
// leaves the configuration unchanged, and the warning names the variable that
// holds it, whichever of the two it is.
func TestLoadCredentialsFromEnvironment_WarnsOnUnparsableURL(t *testing.T) {
	url := unparsablePrefectURL(unparsablePrefectPassword)
	for _, variable := range prefectConnectionEnvVars {
		t.Run(variable, func(t *testing.T) {
			clearOperatorPrefectEnv(t)
			t.Setenv(variable, url)
			hook := captureLogHook(t)

			iops := newTestOps()
			iops.loadCredentialsFromEnvironment()

			if iops.config.PostgresUsername != "" || iops.config.PostgresPassword != "" || iops.config.PostgresDatabase != "" {
				t.Errorf("config = %+v, want the PostgreSQL credentials unchanged", iops.config)
			}
			assertUnparsableURLWarning(t, warningMessages(hook), variable, dbCredentialsFromOperator, url, unparsablePrefectPassword)
		})
	}
}

// TestFetchPostgresCredentials_WarnsOnUnparsableURL covers the backup tool's
// lookup in the task-manager container: the warning names the variable that
// holds the URL in that container and the task-manager environment.
func TestFetchPostgresCredentials_WarnsOnUnparsableURL(t *testing.T) {
	passwords := []struct{ name, password string }{
		{name: "unencoded hash", password: unparsablePrefectPassword},
		{name: "unencoded slash", password: "Kx9q/Wz3v"},
	}
	for _, tt := range passwords {
		for _, variable := range prefectConnectionEnvVars {
			t.Run(variable+" with an "+tt.name, func(t *testing.T) {
				url := unparsablePrefectURL(tt.password)
				backend := newFakeCollectBackend()
				backend.execFn = func(service string, command []string, opts *ExecOptions) (string, error) {
					if service != "task-manager" || strings.Join(command, " ") != "env" {
						return "", errors.New("unexpected exec of " + strings.Join(command, " ") + " in " + service)
					}
					return "PATH=/usr/bin\n" + variable + "=" + url + "\n", nil
				}
				hook := captureLogHook(t)

				iops := &InfrahubOps{config: &Configuration{}, backend: backend}
				if err := iops.fetchPostgresCredentials(); err != nil {
					t.Fatalf("fetchPostgresCredentials() = %v, want nil", err)
				}

				if iops.config.PostgresUsername != "" || iops.config.PostgresPassword != "" || iops.config.PostgresDatabase != "" {
					t.Errorf("config = %+v, want the PostgreSQL credentials unchanged", iops.config)
				}
				assertUnparsableURLWarning(t, warningMessages(hook), variable, dbCredentialsFromTaskManager, url, tt.password)
			})
		}
	}
}

func TestParsePrefectConnection(t *testing.T) {
	tests := []struct {
		name     string
		connStr  string
		user     string
		password string
		database string
		wantErr  string
	}{
		{
			name:     "async driver suffix",
			connStr:  "postgresql+asyncpg://prefect:secret@task-manager-db:5432/prefect",
			user:     "prefect",
			password: "secret",
			database: "prefect",
		},
		{
			name:     "plain postgres scheme",
			connStr:  "postgres://owner:s3cr3t@db:5432/server",
			user:     "owner",
			password: "s3cr3t",
			database: "server",
		},
		{
			name:     "percent-encoded password",
			connStr:  "postgresql+asyncpg://owner:p%40ss%2Fw%23rd%25@db:5432/prefect",
			user:     "owner",
			password: "p@ss/w#rd%",
			database: "prefect",
		},
		{
			name:     "query parameters are ignored",
			connStr:  "postgres://prefect:secret@task-manager-db:5432/prefect?sslmode=disable",
			user:     "prefect",
			password: "secret",
			database: "prefect",
		},
		{
			name:    "URL without a login or a database leaves them empty",
			connStr: "postgresql+asyncpg://task-manager-db:5432",
		},
		{
			name:    "invalid port",
			connStr: "postgresql+asyncpg://prefect:secret@task-manager-db:badport/prefect",
			wantErr: "the text after the host name is not a port number",
		},
		{
			name:    "not a PostgreSQL URL",
			connStr: "sqlite+aiosqlite:///var/lib/prefect/prefect.db",
			wantErr: "the URL does not start with postgresql:// or postgres://",
		},
		{
			name:    "empty string",
			connStr: "",
			wantErr: "the URL does not start with postgresql:// or postgres://",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conn, err := parsePrefectConnection(tt.connStr)
			user, password, database := conn.user, conn.password, conn.database
			if tt.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one starting with %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, want none", err)
			}
			if user != tt.user {
				t.Errorf("user = %q, want %q", user, tt.user)
			}
			if password != tt.password {
				t.Errorf("password = %q, want %q", password, tt.password)
			}
			if database != tt.database {
				t.Errorf("database = %q, want %q", database, tt.database)
			}
		})
	}
}

// TestParsePrefectConnection_IgnoresOperatorPostgresEnv checks that a part
// the URL leaves out stays empty: nothing comes from the PostgreSQL variables,
// password file or service file of the machine that runs the tool.
func TestParsePrefectConnection_IgnoresOperatorPostgresEnv(t *testing.T) {
	t.Setenv("PGUSER", "op-user")
	t.Setenv("PGPASSWORD", "op-password")
	t.Setenv("PGDATABASE", "op-database")
	t.Setenv("PGSERVICE", "op-service")
	t.Setenv("PGPASSFILE", "/nonexistent/pgpass")

	conn, err := parsePrefectConnection("postgresql+asyncpg://task-manager-db:5432")
	user, password, database := conn.user, conn.password, conn.database
	if err != nil || user != "" || password != "" || database != "" {
		t.Errorf("parsePrefectConnection() = %q, %q, %q, %v, want empty parts and no error", user, password, database, err)
	}
}

// TestParsePrefectConnection_ErrorQuotesNoPart checks that each problem is
// named, and that the error quotes no part of the URL, which holds the
// password.
func TestParsePrefectConnection_ErrorQuotesNoPart(t *testing.T) {
	tests := []struct {
		name     string
		password string
		wantErr  string
	}{
		{name: "unencoded hash", password: unparsablePrefectPassword, wantErr: "the text after the host name is not a port number"},
		{name: "unencoded slash", password: "Kx9q/Wz3v", wantErr: "the text after the host name is not a port number"},
		{name: "percent sign without two hexadecimal digits", password: "Kx9q%zzWz3v", wantErr: "a % sign is not followed by two hexadecimal digits"},
		{name: "unexpanded variable reference", password: "${PREFECT_API_DATABASE_PASSWORD}", wantErr: "the user name or password holds a character that is not allowed"},
		{name: "space", password: "Kx9q Wz3v", wantErr: "the user name or password holds a character that is not allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := unparsablePrefectURL(tt.password)
			_, err := parsePrefectConnection(url)
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one starting with %q", err, tt.wantErr)
			}
			parts := strings.FieldsFunc(tt.password, func(r rune) bool { return strings.ContainsRune("#/% ${}", r) })
			for _, secret := range slices.Concat([]string{url, tt.password}, parts) {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error %q holds %q from the connection URL", err.Error(), secret)
				}
			}
		})
	}
}
