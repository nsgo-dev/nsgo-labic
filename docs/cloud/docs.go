// Package cloud holds the user docs of NSGo Cloud, in English and in a directory for each other language. The control plane serves them.
package cloud

import "embed"

//go:embed *.md */*.md
var Files embed.FS
