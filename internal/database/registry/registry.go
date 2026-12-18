// Package registry selects the implementation for a saved connection's driver.
package registry

import (
	"fmt"
	"strings"

	"github.com/benenen/dbh/internal/database"
	"github.com/benenen/dbh/internal/database/bbolt"
	"github.com/benenen/dbh/internal/database/cassandra"
	"github.com/benenen/dbh/internal/database/clickhouse"
	"github.com/benenen/dbh/internal/database/dm"
	"github.com/benenen/dbh/internal/database/elasticsearch"
	"github.com/benenen/dbh/internal/database/etcd"
	"github.com/benenen/dbh/internal/database/influxdb"
	"github.com/benenen/dbh/internal/database/milvus"
	"github.com/benenen/dbh/internal/database/mongo"
	"github.com/benenen/dbh/internal/database/mssql"
	"github.com/benenen/dbh/internal/database/mysql"
	"github.com/benenen/dbh/internal/database/neo4j"
	"github.com/benenen/dbh/internal/database/openobserve"
	"github.com/benenen/dbh/internal/database/oracle"
	"github.com/benenen/dbh/internal/database/postgres"
	"github.com/benenen/dbh/internal/database/qdrant"
	"github.com/benenen/dbh/internal/database/redis"
	"github.com/benenen/dbh/internal/database/sqlite"
	"github.com/benenen/dbh/internal/database/tdengine"
	"github.com/benenen/dbh/internal/database/trino"
)

var drivers = []string{
	"sqlite",
	"postgres",
	"mysql",
	"mssql",
	"oracle",
	"trino",
	"dm",
	"mongo",
	"clickhouse",
	"redis",
	"elasticsearch",
	"milvus",
	"qdrant",
	"neo4j",
	"influxdb",
	"tdengine",
	"cassandra",
	"etcd",
	"bbolt",
	"openobserve",
}

var aliases = map[string]string{
	"mariadb":     "mysql",
	"tidb":        "mysql",
	"doris":       "mysql",
	"starrocks":   "mysql",
	"oceanbase":   "mysql",
	"singlestore": "mysql",

	"postgresql":  "postgres",
	"pg":          "postgres",
	"cockroach":   "postgres",
	"cockroachdb": "postgres",
	"timescaledb": "postgres",
	"yugabyte":    "postgres",
	"yugabytedb":  "postgres",
	"greenplum":   "postgres",
	"citus":       "postgres",
	"neon":        "postgres",
	"questdb":     "postgres",

	"valkey":    "redis",
	"dragonfly": "redis",
	"keydb":     "redis",
	"garnet":    "redis",

	"es":         "elasticsearch",
	"opensearch": "elasticsearch",

	"sqlite3": "sqlite",
	"libsql":  "sqlite",
	"turso":   "sqlite",

	"scylla":   "cassandra",
	"scylladb": "cassandra",

	"presto": "trino",

	"sqlserver": "mssql",

	"mongodb": "mongo",
}

// Drivers returns the supported driver names.
func Drivers() []string {
	out := make([]string, len(drivers))
	copy(out, drivers)
	return out
}

// Canonical returns the canonical driver name for a driver or compatible alias.
func Canonical(name string) string {
	norm := strings.ToLower(strings.TrimSpace(name))
	if canonical, ok := aliases[norm]; ok {
		return canonical
	}
	return norm
}

func Lookup(name string) (database.Driver, error) {
	switch Canonical(name) {
	case "bbolt":
		return bbolt.Driver{}, nil
	case "cassandra":
		return cassandra.Driver{}, nil
	case "clickhouse":
		return clickhouse.Driver{}, nil
	case "dm":
		return dm.Driver{}, nil
	case "elasticsearch":
		return elasticsearch.Driver{}, nil
	case "etcd":
		return etcd.Driver{}, nil
	case "influxdb":
		return influxdb.Driver{}, nil
	case "milvus":
		return milvus.Driver{}, nil
	case "mongo":
		return mongo.Driver{}, nil
	case "mssql":
		return mssql.Driver{}, nil
	case "mysql":
		return mysql.Driver{}, nil
	case "neo4j":
		return neo4j.Driver{}, nil
	case "openobserve":
		return openobserve.Driver{}, nil
	case "oracle":
		return oracle.Driver{}, nil
	case "postgres":
		return postgres.Driver{}, nil
	case "qdrant":
		return qdrant.Driver{}, nil
	case "redis":
		return redis.Driver{}, nil
	case "sqlite":
		return sqlite.Driver{}, nil
	case "tdengine":
		return tdengine.Driver{}, nil
	case "trino":
		return trino.Driver{}, nil
	default:
		return nil, fmt.Errorf("unsupported driver %q (use %s)", name, strings.Join(drivers, ", "))
	}
}
