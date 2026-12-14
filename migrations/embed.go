package migrations

import "embed"

// FS содержит встроенные SQL-миграции схемы базы данных.
//
//go:embed *.sql
var FS embed.FS
