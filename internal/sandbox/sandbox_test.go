//go:build darwin || linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTest builds a sandbox beside a file it must not reach, skipping where the
// system has none (a container without user namespaces, say).
func newTest(t *testing.T) (s *Sandbox, work, scratch, outside string) {
	t.Helper()
	root := t.TempDir()
	work, scratch, outside = filepath.Join(root, "work"), filepath.Join(root, "scratch"), filepath.Join(root, "outside")
	for _, d := range []string{work, scratch, outside} {
		if err := os.Mkdir(d, dirPerm); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "f"), []byte("text-of-"+filepath.Base(d)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(context.Background(), work, scratch)
	if err != nil {
		if os.Getenv("KLEIN_REQUIRE_SANDBOX") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	return s, work, scratch, outside
}

func TestSandbox_ReadsWorkAndWritesOnlyScratch(t *testing.T) {
	t.Parallel()
	s, work, scratch, outside := newTest(t)
	ctx := context.Background()
	out, err := s.Run(ctx, "pwd; cat f; echo made > $TMPDIR/new && cat $TMPDIR/new; echo x > /dev/null")
	if err != nil || !strings.Contains(string(out), "text-of-work") || !strings.Contains(string(out), "made") {
		t.Fatalf("ordinary use failed: %v\n%s", err, out)
	}
	for _, script := range []string{
		"echo x > f", "echo x > new", "rm f", "mv f g", "chmod 777 f", "ln f " + scratch + "/hard && echo x > " + scratch + "/hard",
		"echo x > " + outside + "/f", "ln -s " + work + "/f $TMPDIR/l && echo x > $TMPDIR/l",
		"mkdir d", "touch -t 200001010000 f && test \"$(date -r f +%Y)\" != 2000",
	} {
		if out, err := s.Run(ctx, script); err == nil {
			t.Errorf("%q succeeded: %s", script, out)
		}
	}
	for dir, want := range map[string]string{work: "text-of-work", outside: "text-of-outside"} {
		if got, _ := os.ReadFile(filepath.Join(dir, "f")); string(got) != want { //nolint:gosec // a test file
			t.Errorf("%s/f = %q", dir, got)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s has %d entries, want 1", dir, len(entries))
		}
	}
}

func TestSandbox_HidesOtherFiles(t *testing.T) {
	home := t.TempDir()
	for path, text := range map[string]string{".ssh/id": "private-key", ".cargo/credentials.toml": "token", "go/pkg/mod/m": "module"} {
		p := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(p), dirPerm); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	s, _, _, outside := newTest(t)
	if out, err := s.Run(context.Background(), "cat "+home+"/go/pkg/mod/m"); err != nil || string(out) != "module" {
		t.Errorf("a toolchain directory is not readable: %v %s", err, out)
	}
	if out, err := s.Run(context.Background(), "cat ~/go/pkg/mod/m && ! touch ~/go/pkg/mod/new"); err != nil ||
		!strings.HasPrefix(string(out), "module") {
		t.Errorf("a package's source is not readable, or writable, through ~: %v %s", err, out)
	}
	for _, path := range []string{outside + "/f", "~/.ssh/id", "~/.cargo/credentials.toml", home + "/.ssh/id", home + "/.cargo/credentials.toml"} {
		if out, err := s.Run(context.Background(), "cat "+path); err == nil {
			t.Errorf("read %s: %s", path, out)
		}
	}
}

// Linux gives a command temporary directories of its own. They must be its own.
func TestSandbox_TemporaryDirectoriesArePrivate(t *testing.T) {
	t.Parallel()
	s, _, _, _ := newTest(t)
	name := fmt.Sprintf("klein-sandbox-test-%d", os.Getpid())
	for _, dir := range []string{"/tmp", "/var/tmp", "/dev/shm", "/dev", "/run"} {
		path := filepath.Join(dir, name)
		_, _ = s.Run(context.Background(), "echo x > "+path)
		if _, err := os.Stat(path); err == nil {
			_ = os.Remove(path)
			t.Errorf("a command created %s", path)
		}
	}
}

func TestSandbox_HasNoNetworkOrServices(t *testing.T) {
	t.Parallel()
	s, work, _, _ := newTest(t)
	tcp, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // a test listener
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	accepted := make(chan struct{})
	go func() {
		if c, err := tcp.Accept(); err == nil {
			_ = c.Close()
			close(accepted)
		}
	}()
	port := tcp.Addr().(*net.TCPAddr).Port //nolint:forcetypeassert // just listened on tcp
	if out, err := s.Run(context.Background(), fmt.Sprintf("exec 3<>/dev/tcp/127.0.0.1/%d", port)); err == nil {
		t.Errorf("connected to a local server: %s", out)
	}
	select {
	case <-accepted:
		t.Error("the server saw a connection")
	default:
	}
	// Programs that would do the work outside the sandbox (macOS).
	_, _ = s.Run(context.Background(), "launchctl submit -l klein-sandbox-test -- /usr/bin/touch "+work+"/escaped")
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(work, "escaped")); err == nil {
		t.Error("launchd ran a job for a sandboxed command")
	}
}

func TestSandbox_WithholdsTheEnvironment(t *testing.T) {
	t.Parallel()
	env := environment("/h", "/s", []string{"OPENAI_API_KEY=k", "PATH=/bin", "GOPATH=/g", "HOME=/h"})
	joined := strings.Join(env, "\n")
	for _, want := range []string{"HOME=/s/home", "PATH=/bin", "GOPATH=/g"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s in\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "OPENAI_API_KEY") {
		t.Error("an API key was passed on")
	}
}

func TestToolchains_PathCannotOpenHome(t *testing.T) {
	t.Parallel()
	for _, p := range toolchains("/home/me", "/home/me:/home:/:/home/me/bin:relative:/usr/bin") {
		if within("/home/me", p) || p == "relative" {
			t.Errorf("%s is readable", p)
		}
	}
}

func TestSandbox_EndsWithEverythingItStarted(t *testing.T) {
	t.Parallel()
	s, _, scratch, _ := newTest(t)
	started := time.Now()
	out, err := s.Run(context.Background(), "(sleep 3; echo late > "+scratch+"/late) & echo ok")
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("Run: %v %s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := s.Run(ctx, "sleep 30 | cat"); err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Errorf("a timed-out command returned %v", err)
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
	time.Sleep(3500*time.Millisecond - time.Since(started))
	if _, err := os.Stat(filepath.Join(scratch, "late")); err == nil {
		t.Error("a background process outlived the command")
	}
}

func TestCappedBuffer(t *testing.T) {
	t.Parallel()
	b := &cappedBuffer{}
	for range 5 {
		if n, err := b.Write(make([]byte, maxOutput/2)); n != maxOutput/2 || err != nil {
			t.Fatal(n, err)
		}
	}
	if n := len(b.Bytes()); n > maxOutput+100 {
		t.Errorf("kept %d bytes", n)
	}
}
