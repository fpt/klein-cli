// Package sandbox runs a shell command that cannot do harm: it has no network,
// can write only to a scratch directory, and cannot read the user's other files
// or klein's environment. It uses Seatbelt on macOS and bubblewrap on Linux.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// maxOutput bounds what one command may return, in bytes.
	maxOutput = 1 << 20
	// drainTime is how long output is still read after the command exits, for a
	// background process that keeps the pipe open.
	drainTime = time.Second
	// probeTime bounds the check that the sandbox works at all.
	probeTime = 10 * time.Second
	dirPerm   = 0o700
)

// ErrUnsupported means this system has no sandbox klein can use.
var ErrUnsupported = errors.New("no command sandbox on this system")

// Sandbox runs commands in one working directory.
type Sandbox struct {
	workingDir string
	scratch    string
	readable   []string
	env        []string
}

// New prepares a sandbox for workingDir and checks that it works. scratch is an
// existing directory commands may write to; readable are further paths they may
// read. The user's language toolchains are readable without being listed.
func New(ctx context.Context, workingDir, scratch string, readable ...string) (*Sandbox, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("finding the home directory: %w", err)
	}
	s := &Sandbox{workingDir: resolve(workingDir), scratch: resolve(scratch)}
	for _, p := range append(toolchains(home, os.Getenv("PATH")), readable...) {
		if _, err := os.Stat(p); err == nil && !slices.Contains(s.readable, resolve(p)) {
			s.readable = append(s.readable, resolve(p))
		}
	}
	s.env = environment(home, s.scratch, os.Environ())
	for _, d := range []string{"home", "tmp", "cache"} {
		if err := os.MkdirAll(filepath.Join(s.scratch, d), dirPerm); err != nil {
			return nil, fmt.Errorf("preparing the sandbox: %w", err)
		}
	}
	if err := linkPackageSources(home, filepath.Join(s.scratch, "home")); err != nil {
		return nil, fmt.Errorf("preparing the sandbox: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTime)
	defer cancel()
	if out, err := s.Run(ctx, "true"); err != nil {
		return nil, fmt.Errorf("the command sandbox does not work here: %w: %s", err, bytes.TrimSpace(out))
	}
	return s, nil
}

// Run executes a bash script and returns its combined output. Whatever it
// started is killed when it ends or ctx does.
func (s *Sandbox) Run(ctx context.Context, script string) ([]byte, error) {
	argv, err := s.command(script)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // running commands is the purpose
	cmd.Dir, cmd.Env, cmd.WaitDelay = s.workingDir, s.env, drainTime
	out := &cappedBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	killGroup := ownGroup(cmd)
	err = cmd.Run()
	killGroup()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // the command itself succeeded; something it started did not end
	}
	return out.Bytes(), err //nolint:wrapcheck // callers inspect *exec.ExitError
}

// cappedBuffer keeps the first maxOutput bytes and discards the rest, so an
// endless command costs time and not memory.
type cappedBuffer struct {
	buf bytes.Buffer
	cut bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - b.buf.Len(); len(p) > room {
		b.buf.Write(p[:room])
		b.cut = true
	} else {
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte {
	if b.cut {
		return append(b.buf.Bytes(), "\n[output cut at 1 MB]"...)
	}
	return b.buf.Bytes()
}

// packageSources are the directories below home where package managers unpack
// the source of dependencies.
var packageSources = []string{".cargo/registry", ".cargo/git", ".rustup/toolchains", "go/pkg/mod"}

// PackageSources returns the directories holding the source of the user's
// dependencies. A command in the sandbox may read them, so tools that read files
// for the same model can too.
func PackageSources(home string) []string {
	dirs := make([]string, len(packageSources))
	for i, p := range packageSources {
		dirs[i] = filepath.Join(home, p)
	}
	return dirs
}

// linkPackageSources makes ~ lead to the package sources inside the sandbox too,
// where HOME is a scratch directory. It must run before any command does, since
// a command could leave links there for it to follow.
func linkPackageSources(home, sandboxHome string) error {
	for i, target := range PackageSources(home) {
		if _, err := os.Stat(target); err != nil {
			continue
		}
		link := filepath.Join(sandboxHome, packageSources[i])
		if err := os.MkdirAll(filepath.Dir(link), dirPerm); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
		if err := os.Symlink(resolve(target), link); err != nil && !errors.Is(err, os.ErrExist) {
			return err //nolint:wrapcheck // wrapped by the caller
		}
	}
	return nil
}

// toolchains lists what below home a build needs to read. They are named one by
// one because their neighbors hold credentials (~/.cargo/credentials.toml).
func toolchains(home, path string) []string {
	var out []string
	for _, p := range []string{
		"go", "sdk", ".cargo/bin", ".cargo/registry", ".cargo/git", ".rustup", ".nvm", ".volta", ".bun/bin",
		".pyenv", ".rbenv", ".asdf", ".local/bin", ".local/share/uv", ".local/share/mise",
	} {
		out = append(out, filepath.Join(home, p))
	}
	for _, dir := range filepath.SplitList(path) {
		// A PATH entry that is home itself, or above it, would open all of it.
		if filepath.IsAbs(dir) && !within(home, dir) {
			out = append(out, dir)
		}
	}
	return out
}

// passedEnv are the variables a command inherits. The rest are withheld, since
// klein's environment holds API keys and the output goes to a model.
var passedEnv = []string{
	"PATH", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TZ", "USER", "LOGNAME", "SHELL",
	"GOROOT", "GOFLAGS", "GOTOOLCHAIN", "GOEXPERIMENT", "CGO_ENABLED", "JAVA_HOME", "VIRTUAL_ENV",
	"RUSTUP_TOOLCHAIN", "DEVELOPER_DIR", "SDKROOT", "CC", "CXX",
}

// environment points every cache a build writes at scratch, and the caches it
// only reads at where they really are, since HOME no longer leads there.
func environment(home, scratch string, inherited []string) []string {
	vars := map[string]string{}
	for _, kv := range inherited {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	or := func(name, fallback string) string {
		if v := vars[name]; v != "" {
			return v
		}
		return fallback
	}
	env := []string{
		"HOME=" + filepath.Join(scratch, "home"),
		"TMPDIR=" + filepath.Join(scratch, "tmp"),
		"XDG_CACHE_HOME=" + filepath.Join(scratch, "cache"),
		"GOPATH=" + or("GOPATH", filepath.Join(home, "go")),
		"GOCACHE=" + filepath.Join(scratch, "cache", "go-build"),
		"GOPROXY=off",
		"CARGO_HOME=" + or("CARGO_HOME", filepath.Join(home, ".cargo")),
		"CARGO_TARGET_DIR=" + filepath.Join(scratch, "cache", "cargo-target"),
		"CARGO_NET_OFFLINE=true",
		"RUSTUP_HOME=" + or("RUSTUP_HOME", filepath.Join(home, ".rustup")),
		"PYTHONPYCACHEPREFIX=" + filepath.Join(scratch, "cache", "pycache"),
		"npm_config_cache=" + filepath.Join(scratch, "cache", "npm"),
	}
	for _, name := range passedEnv {
		if v, ok := vars[name]; ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

func resolve(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}
	return path
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
