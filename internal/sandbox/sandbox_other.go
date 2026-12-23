//go:build !darwin && !linux

package sandbox

func (*Sandbox) command(string) ([]string, error) { return nil, ErrUnsupported }
