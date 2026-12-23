package sandbox

import (
	"os"
	"os/exec"
)

// privateRoots hold users' files, temporary files, and sockets of running
// services, which a read-only mount would still let a command connect to.
var privateRoots = []string{"/home", "/root", "/tmp", "/var/tmp", "/run", "/mnt", "/media", "/srv"}

func (s *Sandbox) command(script string) ([]string, error) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, ErrUnsupported
	}
	argv := []string{
		bwrap, "--unshare-all", "--die-with-parent", "--new-session", "--cap-drop", "ALL",
		"--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev",
	}
	private := privateRoots
	if home, err := os.UserHomeDir(); err == nil {
		private = append(private[:len(private):len(private)], resolve(home))
	}
	for _, p := range private {
		if info, err := os.Lstat(p); err == nil && info.IsDir() {
			argv = append(argv, "--tmpfs", p)
		}
	}
	for _, p := range append([]string{s.workingDir}, s.readable...) {
		argv = append(argv, "--ro-bind", p, p)
	}
	return append(argv, "--bind", s.scratch, s.scratch, "--chdir", s.workingDir, "--", "bash", "-c", script), nil
}
