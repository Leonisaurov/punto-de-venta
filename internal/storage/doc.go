// Package storage provides an isolated encrypted SQLite boundary. It is not
// connected to application server or restaurant operations.
package storage

import (
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"
)
