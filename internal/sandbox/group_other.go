//go:build !unix

package sandbox

import "os/exec"

func ownGroup(*exec.Cmd) (kill func()) { return func() {} }
