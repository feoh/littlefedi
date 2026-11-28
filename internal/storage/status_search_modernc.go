//go:build !postgres && (darwin || (freebsd && (386 || amd64 || arm || arm64)) || (linux && (386 || amd64 || arm || arm64 || loong64 || ppc64le || riscv64 || s390x)) || (netbsd && amd64) || windows || (openbsd && (amd64 || arm64)))

package storage

import (
	"database/sql/driver"
	"fmt"

	"modernc.org/sqlite"
)

// The modernc driver registers functions process-wide, for every connection
// opened afterwards.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction(statusSearchFunction, 3,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			var text [3]string
			for i, arg := range args {
				switch v := arg.(type) {
				case nil:
				case string:
					text[i] = v
				case []byte:
					text[i] = string(v)
				default:
					return nil, fmt.Errorf("%s: argument %d is %T, not text", statusSearchFunction, i+1, arg)
				}
			}
			return StatusSearchText(text[0], text[1], text[2]), nil
		})
}
