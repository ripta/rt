// Package rt holds files at the module root that binaries embed. It exists because an embed
// pattern cannot reach outside its package directory.
package rt

import _ "embed"

// README is the repository README. `cg help rules` prints a marked section of it, so the
// documentation has one source.
//
//go:embed README.md
var README string
