//go:build !postgres && !(darwin || (freebsd && (386 || amd64 || arm || arm64)) || (linux && (386 || amd64 || arm || arm64 || loong64 || ppc64le || riscv64 || s390x)) || (netbsd && amd64) || windows || (openbsd && (amd64 || arm64)))

package storage

import (
	"database/sql/driver"
	"fmt"

	"github.com/ncruces/go-sqlite3"
)

// registerStatusSearchFunction adds the search index's SQL function to a new
// connection. The ncruces driver registers functions per connection.
func registerStatusSearchFunction(conn driver.Conn) error {
	raw, ok := conn.(interface{ Raw() *sqlite3.Conn })
	if !ok {
		return fmt.Errorf("storage: SQLite connection %T cannot register functions", conn)
	}
	return raw.Raw().CreateFunction(statusSearchFunction, 3, sqlite3.DETERMINISTIC|sqlite3.INNOCUOUS,
		func(ctx sqlite3.Context, args ...sqlite3.Value) {
			ctx.ResultText(StatusSearchText(args[0].Text(), args[1].Text(), args[2].Text()))
		})
}
