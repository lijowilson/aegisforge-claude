// Package migrations embeds the control plane's SQL migrations so the binary
// is self-contained.
package migrations

import "embed"

// FS contains every *.sql migration, applied in lexical filename order.
//
//go:embed *.sql
var FS embed.FS
