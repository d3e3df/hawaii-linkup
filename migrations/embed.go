package migrations

import (
	"embed"
	"io/fs"
)

// FS contains versioned schema migrations.
//
//go:embed *.sql
var FS embed.FS

func Required() []string {
	names, _ := fs.Glob(FS, "*.sql")
	return names
}
