// Package powershell discovers and queries the user's Windows PowerShell hosts.
package powershell

import "strings"

// PowerShell accepts typographic single quotes as string delimiters too.
var escape = strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’", "‚", "‚‚", "‛", "‛‛")

// Quote returns a single-quoted PowerShell literal.
func Quote(value string) string { return "'" + escape.Replace(value) + "'" }
