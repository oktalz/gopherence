package handlers

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

func newSandboxTestRunner(t *testing.T, root string, stdout, stderr *bytes.Buffer, allowNet bool, extraRO ...string) *interp.Runner {
	t.Helper()
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	r, err := interp.New(
		interp.Dir(root),
		interp.Env(bwrapRunnerEnv()),
		interp.StdIO(nil, stdout, stderr),
		interp.ExecHandlers(sandboxExecMiddleware(root, allowNet, extraRO, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func runSandboxScript(t *testing.T, r *interp.Runner, script string) error {
	t.Helper()
	prog, err := syntax.NewParser().Parse(strings.NewReader(script), "")
	if err != nil {
		t.Fatal(err)
	}
	return r.Run(context.Background(), prog)
}

func requireExitStatus(t *testing.T, err error, code int) {
	t.Helper()
	var status interp.ExitStatus
	if !errors.As(err, &status) {
		t.Fatalf("expected ExitStatus(%d), got %v", code, err)
	}
	if int(status) != code {
		t.Fatalf("expected exit status %d, got %d", code, status)
	}
}

func TestSandboxExecRunsExternalCommand(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "visible.txt"), []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	if err := runSandboxScript(t, r, "cat visible.txt"); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	if got := stdout.String(); got != "secret\n" {
		t.Fatalf("stdout = %q, want %q", got, "secret\n")
	}
}

func TestSandboxExecConfinesReads(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("host-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	err := runSandboxScript(t, r, "cat "+filepath.Join(outside, "secret.txt"))
	requireExitStatus(t, err, 1)
	if strings.Contains(stdout.String(), "host-secret") {
		t.Fatal("sandboxed command read a file outside the run root")
	}
}

func TestSandboxExecConfinesWrites(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "nope.txt")
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	err := runSandboxScript(t, r, "touch "+outside)
	requireExitStatus(t, err, 1)
	if _, statErr := os.Stat(outside); !os.IsNotExist(statErr) {
		t.Fatal("sandboxed command wrote a file outside the run root")
	}
	if err := runSandboxScript(t, r, "touch inside.txt"); err != nil {
		t.Fatalf("write inside root: %v (stderr: %s)", err, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, "inside.txt")); err != nil {
		t.Fatal("file written inside the run root is missing")
	}
}

func TestSandboxExecExitStatus(t *testing.T) {
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	err := runSandboxScript(t, r, "sh -c 'exit 3'")
	requireExitStatus(t, err, 3)
}

func TestSandboxExecCommandNotFound(t *testing.T) {
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	err := runSandboxScript(t, r, "no-such-cmd-sbx-xyz")
	requireExitStatus(t, err, 127)
	if !strings.Contains(stderr.String(), "not found") {
		t.Fatalf("stderr = %q, want a not-found message", stderr.String())
	}
}

// TestSandboxExecNoNetwork verifies external networking is forbidden: the
// sandbox's network namespace holds only the loopback interface, so
// /proc/net/dev must not list any host interface.
func TestSandboxExecNoNetwork(t *testing.T) {
	hostDevs, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		t.Skip("no /proc/net/dev")
	}
	var hostIfaces []string
	for _, line := range strings.Split(string(hostDevs), "\n") {
		if i := strings.Index(line, ":"); i > 0 {
			if name := strings.TrimSpace(line[:i]); name != "" && name != "lo" {
				hostIfaces = append(hostIfaces, name)
			}
		}
	}
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	if err := runSandboxScript(t, r, "cat /proc/net/dev"); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "lo:") {
		t.Fatalf("expected loopback in /proc/net/dev, got %q", out)
	}
	for _, iface := range hostIfaces {
		if strings.Contains(out, iface+":") {
			t.Fatalf("sandbox shares host interface %q: %q", iface, out)
		}
	}
}

// TestSandboxExecAllowNetwork verifies allowNet (--bwrap-net) keeps the host
// network namespace: the sandbox sees the host's interfaces in /proc/net/dev.
func TestSandboxExecAllowNetwork(t *testing.T) {
	hostDevs, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		t.Skip("no /proc/net/dev")
	}
	var hostIface string
	for _, line := range strings.Split(string(hostDevs), "\n") {
		if i := strings.Index(line, ":"); i > 0 {
			if name := strings.TrimSpace(line[:i]); name != "" && name != "lo" {
				hostIface = name
				break
			}
		}
	}
	if hostIface == "" {
		t.Skip("host has no non-loopback interface")
	}
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, true)
	if err := runSandboxScript(t, r, "cat /proc/net/dev"); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), hostIface+":") {
		t.Fatalf("sandbox with allowNet does not share host interface %q: %q", hostIface, stdout.String())
	}
}

// TestBwrapRunnerEnvMinimal verifies the sandboxed runner gets only a
// minimal environment: host secrets must not be visible to slide scripts,
// while PATH and the BWRAP_PASS_ENV allowlist survive.
func TestBwrapRunnerEnvMinimal(t *testing.T) {
	t.Setenv("ZZ_HOST_SECRET", "topsecret")
	t.Setenv("ZZ_PASS_THROUGH", "allowed")
	t.Setenv("GOPHERENCE_BWRAP_PASS_ENV", "ZZ_PASS_THROUGH")
	values := map[string]string{}
	bwrapRunnerEnv().Each(func(name string, vr expand.Variable) bool {
		values[name] = vr.String()
		return true
	})
	if _, ok := values["ZZ_HOST_SECRET"]; ok {
		t.Fatal("host secret leaked into the sandboxed runner environment")
	}
	if values["PATH"] == "" {
		t.Fatal("PATH missing from the sandboxed runner environment")
	}
	if values["ZZ_PASS_THROUGH"] != "allowed" {
		t.Fatal("BWRAP_PASS_ENV allowlist entry missing")
	}
}

// TestSandboxExecNoHostEnvLeak runs env inside the sandbox with a host secret
// set: the secret must not appear in the command's environment.
func TestSandboxExecNoHostEnvLeak(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	t.Setenv("ZZ_HOST_SECRET", "topsecret")
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r, err := interp.New(
		interp.Dir(root),
		interp.Env(bwrapRunnerEnv()),
		interp.StdIO(nil, &stdout, &stderr),
		interp.ExecHandlers(sandboxExecMiddleware(root, false, nil, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := runSandboxScript(t, r, "env"); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	if strings.Contains(stdout.String(), "topsecret") {
		t.Fatal("host secret visible in sandboxed env output")
	}
	if !strings.Contains(stdout.String(), "PATH=") {
		t.Fatal("PATH missing from sandboxed env output")
	}
}

// TestSandboxBindDirsNeverMountsHome verifies a binary inside bin/ does not
// cause its parent — potentially all of $HOME — to be mounted read-only.
func TestSandboxBindDirsNeverMountsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(home, "bin", "mytool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, dirs := range [][]string{
		sandboxBindDirs(root, tool, tool, nil),
		sandboxBindDirs(root, filepath.Join(home, "mytool"), filepath.Join(home, "mytool"), nil),
		sandboxBindDirs(root, tool, tool, []string{home}), // explicit opt-in still refused
	} {
		for _, dir := range dirs {
			if dir == home {
				t.Fatalf("sandbox would mount $HOME itself: %v", dirs)
			}
		}
	}
	dirs := sandboxBindDirs(root, tool, tool, nil)
	if slices.Contains(dirs, filepath.Join(home, "bin")) {
		t.Fatal("binary's directory mounted; only the binary itself should be")
	}
	if !slices.Contains(dirs, tool) {
		t.Fatal("binary itself not mounted")
	}
}

// TestSandboxBindDirsNoGuessing verifies no parent directories are mounted
// automatically: a toolchain root must be opted in explicitly.
func TestSandboxBindDirsNoGuessing(t *testing.T) {
	root := t.TempDir()
	goroot := filepath.Join(t.TempDir(), "go")
	for _, d := range []string{filepath.Join(goroot, "pkg", "tool"), filepath.Join(goroot, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	goBin := filepath.Join(goroot, "bin", "go")
	if err := os.WriteFile(goBin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range sandboxBindDirs(root, goBin, goBin, nil) {
		if dir == goroot {
			t.Fatal("toolchain parent mounted without opt-in")
		}
	}
	if !slices.Contains(sandboxBindDirs(root, goBin, goBin, []string{goroot}), goroot) {
		t.Fatal("opted-in toolchain root not mounted")
	}
}

// TestSandboxExecToolchain runs go inside the sandbox when it is installed,
// with its GOROOT opted in as an extra read-only mount (a go installed via a
// version manager lives outside the system dirs).
func TestSandboxExecToolchain(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not installed")
	}
	gorootBytes, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip("cannot resolve GOROOT")
	}
	goroot := strings.TrimSpace(string(gorootBytes))
	// Trimmed go binaries locate GOROOT through the environment, so the
	// variable must be allowlisted to reach the sandbox.
	t.Setenv("GOPHERENCE_BWRAP_PASS_ENV", "GOROOT")
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false, goroot)
	if err := runSandboxScript(t, r, "go version"); err != nil {
		t.Fatalf("go version in sandbox: %v (stderr: %s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "go version") {
		t.Fatalf("stdout = %q, want the go version banner", stdout.String())
	}
}

// TestSandboxEtcMinimal verifies /etc is not mounted wholesale: only the
// short list of existing entries is bound.
func TestSandboxEtcMinimal(t *testing.T) {
	root := t.TempDir()
	dirs := sandboxBindDirs(root, "/usr/bin/cat", "/usr/bin/cat", nil)
	for _, dir := range dirs {
		if dir == "/etc" {
			t.Fatal("/etc mounted wholesale")
		}
	}
	if !slices.Contains(dirs, "/etc/passwd") {
		t.Fatal("/etc/passwd missing from the minimal list")
	}
}

// TestSandboxExecEtcFiles verifies the minimal /etc entries are actually
// readable inside the sandbox (individual file binds work).
func TestSandboxExecEtcFiles(t *testing.T) {
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r := newSandboxTestRunner(t, root, &stdout, &stderr, false)
	if err := runSandboxScript(t, r, "cat /etc/passwd"); err != nil {
		t.Fatalf("cat /etc/passwd in sandbox: %v (stderr: %s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "root:") {
		t.Fatalf("stdout = %q, want passwd content", stdout.String())
	}
}

// TestSandboxExecRwExtra verifies an opted-in read-write path persists
// writes on the host between commands.
func TestSandboxExecRwExtra(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	root := t.TempDir()
	extra := t.TempDir()
	var stdout, stderr bytes.Buffer
	r, err := interp.New(
		interp.Dir(root),
		interp.Env(bwrapRunnerEnv()),
		interp.StdIO(nil, &stdout, &stderr),
		interp.ExecHandlers(sandboxExecMiddleware(root, false, nil, []string{extra})),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := runSandboxScript(t, r, "touch "+filepath.Join(extra, "marker")); err != nil {
		t.Fatalf("run: %v (stderr: %s)", err, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(extra, "marker")); err != nil {
		t.Fatal("write to opted-in rw path did not persist on the host")
	}
}

// TestSandboxExecRefusesHomeMount verifies an explicitly requested mount of
// $HOME itself is refused with exit status 127.
func TestSandboxExecRefusesHomeMount(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	root := t.TempDir()
	var stdout, stderr bytes.Buffer
	r, err := interp.New(
		interp.Dir(root),
		interp.Env(bwrapRunnerEnv()),
		interp.StdIO(nil, &stdout, &stderr),
		interp.ExecHandlers(sandboxExecMiddleware(root, false, []string{home}, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	err = runSandboxScript(t, r, "cat /etc/passwd")
	requireExitStatus(t, err, 127)
	if !strings.Contains(stderr.String(), "refusing") {
		t.Fatalf("stderr = %q, want a refusal message", stderr.String())
	}
}
