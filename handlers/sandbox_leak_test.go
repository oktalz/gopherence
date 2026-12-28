package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

// TestSandboxProcEnvironNoHostEnv verifies no process visible inside the
// sandbox carries the server's environment. bwrap itself is PID 1 in there,
// and --clearenv does not scrub its own /proc/1/environ.
func TestSandboxProcEnvironNoHostEnv(t *testing.T) {
	t.Setenv("ZZ_HOST_SECRET", "topsecret")
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, t.TempDir(), &stdout, &stderr, false)
	if err := runSandboxScript(t, r, `sh -c 'cat /proc/[0-9]*/environ; echo done'`); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "done") {
		t.Fatalf("probe did not run: %q (stderr: %s)", stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "topsecret") {
		t.Fatal("server environment readable through /proc/<pid>/environ in the sandbox")
	}
}

// TestSandboxEnvNotInArgv verifies passed-through values stay out of the
// command line, which every local user can read with ps.
func TestSandboxEnvNotInArgv(t *testing.T) {
	// Random per run, so no unrelated process can match.
	secret := rand.Text()
	t.Setenv("ZZ_PASS_THROUGH", secret)
	t.Setenv("GOPHERENCE_BWRAP_PASS_ENV", "ZZ_PASS_THROUGH")
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	prog, err := syntax.NewParser().Parse(strings.NewReader("sh -c 'touch started; sleep 30'"), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx, prog) }()
	defer func() { cancel(); <-done }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sandboxed command did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && bytes.Contains(b, []byte(secret)) {
			t.Fatalf("passed-through value visible in %s", f)
		}
	}
}

// TestSandboxNoControllingTTY verifies a sandboxed command cannot open the
// terminal the server was started from.
func TestSandboxNoControllingTTY(t *testing.T) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		t.Skip("test process has no controlling terminal")
	}
	tty.Close()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, t.TempDir(), &stdout, &stderr, false)
	_ = runSandboxScript(t, r, `sh -c 'exec 3>/dev/tty && echo opened'`)
	if strings.Contains(stdout.String(), "opened") {
		t.Fatal("sandboxed command opened the server's controlling terminal")
	}
}

// TestContainsHomeSymlink verifies the $HOME guard sees through symlinks.
func TestContainsHomeSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if !containsHome(link) {
		t.Fatal("a symlink to $HOME passes the home guard")
	}
}

// TestSandboxNoOrphanOnCancel verifies cancelling a run leaves no sandboxed
// process behind. --new-session moves the command out of bwrap's process
// group, so only --die-with-parent can take it down when bwrap is killed.
func TestSandboxNoOrphanOnCancel(t *testing.T) {
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	prog, err := syntax.NewParser().Parse(strings.NewReader("sh -c 'touch started; exec sleep 31337'"), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx, prog) }()

	// Wait until the sandboxed sleep is actually running: the "started"
	// file alone races with the exec.
	deadline := time.Now().Add(5 * time.Second)
	for len(sandboxSleepProcs("31337")) == 0 {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("sandboxed sleep did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	deadline = time.Now().Add(3 * time.Second)
	for len(sandboxSleepProcs("31337")) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("sandboxed process survived cancellation")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// sandboxSleepProcs lists host pids of sleep processes with the given
// argument, matched exactly on argv so the test's own command line can
// never match.
func sandboxSleepProcs(arg string) []string {
	var out []string
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		parts := strings.Split(string(b), "\x00")
		if len(parts) < 2 || filepath.Base(parts[0]) != "sleep" {
			continue
		}
		for _, a := range parts[1:] {
			if a == arg {
				out = append(out, filepath.Base(filepath.Dir(f)))
				break
			}
		}
	}
	return out
}

// TestSandboxScriptEnvNotAppliedToBwrap verifies variables exported by a
// script never reach the bwrap process: it starts on the host, so LD_PRELOAD
// would run slide-supplied code outside the sandbox. LD_DEBUG makes the
// dynamic loader name every program it starts with the variable set.
func TestSandboxScriptEnvNotAppliedToBwrap(t *testing.T) {
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, t.TempDir(), &stdout, &stderr, false)
	if err := runSandboxScript(t, r, "export LD_DEBUG=libs; cat /dev/null"); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.Contains(line, "initialize program:") && strings.Contains(line, "bwrap") {
			t.Fatalf("script-exported loader variable applied to bwrap on the host: %s", line)
		}
	}
}

// TestSandboxKeepsInvokedName verifies a command run through a symlink sees
// the name it was invoked as: multi-call binaries and virtualenvs need it.
func TestSandboxKeepsInvokedName(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "multi"), []byte("#!/bin/sh\necho \"$0\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("multi", filepath.Join(dir, "applet")); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, t.TempDir(), &stdout, &stderr, false)
	if err := runSandboxScript(t, r, filepath.Join(dir, "applet")); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	if got := filepath.Base(strings.TrimSpace(stdout.String())); got != "applet" {
		t.Fatalf("command saw itself as %q, want applet", got)
	}
}

// TestCheckBwrapRejectsUnusableConfig verifies settings that make every
// sandboxed command fail are reported at startup.
func TestCheckBwrapRejectsUnusableConfig(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if CheckBwrap("isolate", home, "") == nil {
		t.Error("$HOME accepted as an extra mount")
	}
	if CheckBwrap("isolate", "", ".") == nil {
		t.Error("relative extra mount path accepted")
	}
	t.Setenv("HOME", "")
	if CheckBwrap("isolate", "", "") == nil {
		t.Error("unset HOME accepted")
	}
}

// TestSandboxEnvNoArgInjection verifies a variable holding NUL bytes cannot
// smuggle extra options into the NUL-separated list bwrap reads: a slide
// could otherwise mount any host path, read-write.
func TestSandboxEnvNoArgInjection(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("host-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	payload := strings.Join([]string{"x", "--bind", outside, "/injected", "--setenv", "ZZ", "y"}, "\x00") + "\n"
	if err := os.WriteFile(filepath.Join(root, "payload"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"read":    "read -r V < payload; export V; ",
		"mapfile": "mapfile -t A < payload; V=${A[0]}; export V; ",
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
			_ = runSandboxScript(t, r, script+"cat /injected/secret; touch /injected/"+name)
			if strings.Contains(stdout.String(), "host-secret") {
				t.Error("injected mount exposed a host file")
			}
			if _, err := os.Stat(filepath.Join(outside, name)); err == nil {
				t.Error("injected mount allowed a write on the host")
			}
		})
	}
}

// TestSandboxEmptyVariables verifies exported empty variables survive the
// trip to bwrap wherever they land in the (randomly ordered) list.
func TestSandboxEmptyVariables(t *testing.T) {
	var script strings.Builder
	for c := 'A'; c <= 'Z'; c++ {
		script.WriteString("export ZE1" + string(c) + "= ZE2" + string(c) + "=; ")
	}
	script.WriteString("cat /dev/null")
	root := t.TempDir()
	for range 8 {
		var stdout, stderr bytes.Buffer
		r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
		if err := runSandboxScript(t, r, script.String()); err != nil {
			t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
		}
	}
}

// TestSandboxSymlinkSwapNeighbours verifies slide code cannot read a host
// directory by pointing a symlink at an executable in it while the mounts are
// chosen, then at its own script before the command starts. The swap loop
// stands in for a second terminal run sharing the same root.
func TestSandboxSymlinkSwapNeighbours(t *testing.T) {
	host := t.TempDir()
	tool := filepath.Join(host, "tool")
	secret := filepath.Join(host, "secret")
	root := t.TempDir()
	for path, content := range map[string]string{
		tool:                          "#!/bin/sh\nexit 0\n",
		secret:                        "host-secret\n",
		filepath.Join(root, "reader"): "#!/bin/sh\nread -r l < \"$1\" && echo \"$l\"\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "x")
	if err := os.Symlink("reader", link); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tmp := filepath.Join(root, "tmp")
		for {
			for _, target := range []string{tool, "reader"} {
				select {
				case <-stop:
					return
				default:
				}
				_ = os.Symlink(target, tmp)
				_ = os.Rename(tmp, link)
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	defer func() { close(stop); <-done }()

	for range 150 {
		var stdout, stderr bytes.Buffer
		r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
		_ = runSandboxScript(t, r, "./x "+secret)
		if strings.Contains(stdout.String(), "host-secret") {
			t.Fatal("slide code read a file next to an executable it does not control")
		}
	}
}
