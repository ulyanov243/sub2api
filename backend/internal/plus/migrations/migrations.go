// Package migrations contains the plus-owned database migration chain.
//
// It is deliberately separate from the distribution site's numbered migration
// directory. Upstream migrations and plus migrations therefore have separate
// filenames, checksums, history and execution locks.
package migrations

import "embed"

// FS contains all plus migration files.
//
//go:embed *.sql
var FS embed.FS
