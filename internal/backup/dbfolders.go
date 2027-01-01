package backup

import (
	"slices"
	"strings"
)

// databaseFolders are where the images of databases keep their files.
var databaseFolders = []string{"/var/lib/postgresql", "/home/postgres/pgdata", "/var/lib/mysql", "/var/lib/mariadb", "/data/db", "/bitnami/postgresql",
	"/bitnami/mysql", "/bitnami/mariadb", "/bitnami/mongodb", "/var/lib/clickhouse", "/var/lib/influxdb", "/var/lib/influxdb2", "/var/opt/mssql",
	"/usr/share/elasticsearch/data", "/usr/share/opensearch/data", "/var/lib/cassandra", "/var/lib/scylla", "/cockroach/cockroach-data",
	"/opt/couchdb/data", "/var/lib/rabbitmq", "/qdrant/storage", "/meili_data", "/var/lib/questdb"}

// DatabaseFolder reports whether a folder in a container is one that a database
// keeps its files in. Those are written several at once, and a copy made
// meanwhile is damaged.
func DatabaseFolder(path string) bool {
	path = strings.TrimSuffix(path, "/")
	return slices.ContainsFunc(databaseFolders, func(d string) bool { return path == d || strings.HasPrefix(path, d+"/") })
}
