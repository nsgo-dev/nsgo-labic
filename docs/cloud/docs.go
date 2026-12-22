// Package cloud holds the user docs of NSGo Cloud. The control plane serves them.
package cloud

import "embed"

//go:embed *.md
var Files embed.FS
