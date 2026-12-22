//go:build !unix

package buildrunner

import "os/exec"

// killTree keeps the default: cancellation stops the command itself. The
// machine is destroyed right after, which ends the rest.
func killTree(*exec.Cmd) {}
