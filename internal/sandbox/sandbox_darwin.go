package sandbox

import (
	"fmt"
	"os"
	"strings"
)

// seatbeltBase starts from nothing. In a profile the last matching rule wins.
//
// The mach services are the least that common tools need. Anything able to act
// outside the sandbox on a caller's behalf (launchd, LaunchServices, Apple
// events, the keychain) must stay off the list.
const seatbeltBase = `(version 1)
(deny default)
(allow process-exec process-fork)
(allow signal process-info* (target same-sandbox))
(allow sysctl-read)
(allow ipc-posix-sem)
(allow mach-lookup
  (global-name "com.apple.system.opendirectoryd.libinfo")
  (global-name "com.apple.system.opendirectoryd.membership"))
(allow file-read*)
(allow file-write-data (literal "/dev/null") (literal "/dev/zero"))
(allow file-ioctl (literal "/dev/dtracehelper"))
`

// privateRoots hold the user's own files, other programs' temporary files, and
// local databases. Metadata stays readable, for resolving paths through them.
var privateRoots = []string{
	"/Users", "/Volumes", "/private/tmp", "/private/var/tmp", "/private/var/folders",
	"/opt/homebrew/var", "/usr/local/var",
}

func (s *Sandbox) command(script string) ([]string, error) {
	private := privateRoots
	if home, err := os.UserHomeDir(); err == nil {
		private = append([]string{resolve(home)}, private...)
	}
	// Paths are parameters, so none can be read as part of the profile.
	argv := []string{"/usr/bin/sandbox-exec"}
	var p strings.Builder
	p.WriteString(seatbeltBase)
	rule := func(verb string, paths []string) {
		for _, path := range paths {
			name := fmt.Sprintf("P%d", len(argv))
			argv = append(argv, "-D", name+"="+path)
			fmt.Fprintf(&p, "(%s (subpath (param %q)))\n", verb, name)
		}
	}
	// The same operation in both rules: one naming a narrower operation would win
	// over the later allow.
	rule("deny file-read*", private)
	p.WriteString("(allow file-read-metadata)\n")
	rule("allow file-read*", append([]string{s.workingDir, s.scratch}, s.readable...))
	rule("allow file-write*", []string{s.scratch})
	return append(argv, "-p", p.String(), "/bin/bash", "-c", script), nil
}
