package handlers

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/oktalz/gopherence/environment"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
)

// sandboxSystemDirs are the host directories bound read-only into every
// sandbox. Bare minimum: no /opt, no whole-/etc mount, no user data.
// Anything beyond this must be opted into with --bwrap-ro / --bwrap-rw.
var sandboxSystemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64"}

// sandboxEtcPaths is the short list of /etc entries mounted read-only: the
// linker configuration, CA certificates and the minimal name-service files.
// Only entries that exist are mounted; everything else in /etc stays
// invisible.
var sandboxEtcPaths = []string{
	"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d",
	"/etc/ssl/certs", "/etc/ca-certificates", "/etc/pki",
	"/etc/passwd", "/etc/group", "/etc/nsswitch.conf",
	"/etc/resolv.conf", "/etc/hosts", "/etc/alternatives", "/etc/localtime",
}

// sandboxExecMiddleware returns an interp exec middleware that runs every
// external command inside a bubblewrap sandbox instead of directly on the
// host. It never delegates to next: when bwrap is missing or a command cannot
// be sandboxed, the run fails closed rather than executing unsandboxed.
//
// The sandbox sees the run's root directory read-write at the same absolute
// path (so the shell's cwd and relative paths keep working), a bare-minimum
// set of system dirs and /etc entries read-only (see sandboxSystemDirs and
// sandboxEtcPaths). The mounts never depend on the command: a program outside
// them does not run until its path is opted in. A fresh tmpfs on /tmp, a minimal /dev and its own /proc live inside new PID,
// IPC and UTS namespaces. The network namespace is fresh too — external
// networking is forbidden unless allowNet is set (--bwrap=net).
// Anything beyond the bare minimum must be opted into with extraRO/extraRW
// (--bwrap-ro / --bwrap-rw); mounting $HOME itself is always refused.
// The sandbox runs in a new session with --die-with-parent: it has no
// controlling terminal, and no process survives a disconnected viewer or a
// server crash. The bwrap process itself starts with an empty environment
// and gets the command's variables through a pipe (--args 3), so
// script-supplied variables like LD_PRELOAD never reach the host loader
// and stay out of ps and /proc/1/environ — see runSandboxed.
func sandboxExecMiddleware(root string, allowNet bool, extraRO, extraRW []string) func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	bwrap, bwrapErr := exec.LookPath("bwrap")
	return func(_ interp.ExecHandlerFunc) interp.ExecHandlerFunc {
		return func(ctx context.Context, args []string) error {
			hc := interp.HandlerCtx(ctx)
			if bwrapErr != nil {
				fmt.Fprintf(hc.Stderr, "sandbox: bwrap not available: %v\n", bwrapErr)
				return interp.ExitStatus(127)
			}
			if err := checkNestedMounts(root, extraRO, extraRW); err != nil {
				fmt.Fprintf(hc.Stderr, "sandbox: %v\n", err)
				return interp.ExitStatus(127)
			}
			path, err := sandboxLookPath(hc.Dir, hc.Env, args[0], slices.Concat(sandboxSystemDirs, []string{root}, extraRO, extraRW))
			if err != nil {
				fmt.Fprintln(hc.Stderr, err)
				return interp.ExitStatus(127)
			}
			return runSandboxed(ctx, hc, bwrap, root, path, args, allowNet, extraRO, extraRW)
		}
	}
}

func runSandboxed(ctx context.Context, hc interp.HandlerContext, bwrap, root, path string, args []string, allowNet bool, extraRO, extraRW []string) error {
	argv := []string{
		// New session: the command has no controlling terminal, so it
		// cannot write to or inject input into the server's terminal.
		// Die with parent: the command is taken down when bwrap dies,
		// so nothing survives a disconnected viewer or a server crash.
		"--new-session", "--die-with-parent",
		"--unshare-pid", "--unshare-ipc", "--unshare-uts", "--unshare-cgroup-try",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
	}
	if !allowNet {
		argv = append(argv, "--unshare-net") // --bwrap forbids external networking
	}
	for _, p := range slices.Concat(extraRO, extraRW) {
		if containsHome(p) {
			fmt.Fprintf(hc.Stderr, "sandbox: refusing to mount %s: it is $HOME or contains it\n", p)
			return interp.ExitStatus(127)
		}
	}
	for _, dir := range sandboxBindDirs(root, extraRO) {
		argv = append(argv, "--ro-bind", dir, dir)
	}
	for _, p := range extraRW {
		argv = append(argv, "--bind", p, p)
	}
	argv = append(argv, "--bind", root, root, "--chdir", hc.Dir, "--", path)
	argv = append(argv, args[1:]...)

	// Environment: bwrap starts on the host with an EMPTY environment, so
	// the dynamic loader never honours script-supplied variables such as
	// LD_PRELOAD before any sandbox exists. The variables reach only the
	// sandboxed command, as --setenv triples read from a pipe (--args 3),
	// so they stay out of ps and of the bwrap process's own environment
	// (/proc/1/environ inside the sandbox).
	envArgs := sandboxEnvArgs(hc.Env)
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()
	cmd := exec.CommandContext(ctx, bwrap, append([]string{"--args", "3"}, argv...)...)
	cmd.Env = []string{}
	cmd.ExtraFiles = []*os.File{pr}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = hc.Stdin, hc.Stdout, hc.Stderr
	// On cancellation kill bwrap's process group. The command left the
	// group via --new-session, so --die-with-parent takes it down with
	// bwrap; WaitDelay is the backstop.
	configureSandboxCmd(cmd)
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprintf(hc.Stderr, "%v\n", err)
		return interp.ExitStatus(127)
	}
	go func() {
		// The trailing NUL matters: bwrap splits on NUL and discards the
		// piece after the last one, so without it a final empty value
		// would lose its argument ("--setenv takes two arguments").
		_, _ = pw.WriteString(strings.Join(envArgs, "\x00") + "\x00")
		_ = pw.Close()
	}()
	err = cmd.Wait()
	switch err := err.(type) {
	case nil:
		return nil
	case *exec.ExitError:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if status, ok := err.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return interp.ExitStatus(128 + int(status.Signal()))
		}
		return interp.ExitStatus(err.ExitCode())
	case *exec.Error:
		fmt.Fprintf(hc.Stderr, "%v\n", err)
		return interp.ExitStatus(127)
	default:
		return err
	}
}

// bwrapRunnerEnv returns the minimal environment for a sandboxed terminal
// runner: PATH, LANG and TERM, plus any further names listed in the
// BWRAP_PASS_ENV env var (comma-separated, e.g. HTTP_PROXY,SSL_CERT_FILE).
// The full server environment must not reach the shell: interp.Env(nil)
// copies all of it, and slide scripts could then read host tokens and cloud
// keys through shell builtins and into the terminal output.
func bwrapRunnerEnv() expand.Environ {
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/local/bin:/usr/bin:/bin"
	}
	vars := []string{"PATH=" + path}
	for _, name := range []string{"LANG", "TERM"} {
		if v := os.Getenv(name); v != "" {
			vars = append(vars, name+"="+v)
		}
	}
	for name := range strings.SplitSeq(environment.Getenv("BWRAP_PASS_ENV"), ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if v, ok := os.LookupEnv(name); ok {
			vars = append(vars, name+"="+v)
		}
	}
	return expand.ListEnviron(vars...)
}

// sandboxEnvArgs converts the shell session's environment into bwrap
// --setenv NAME VALUE triples, sent to bwrap through a pipe (--args 3) so
// the values stay out of ps and of the bwrap process's own environment.
// When --bwrap is on the runner starts from bwrapRunnerEnv's minimal
// environment, so only those variables — plus anything the script itself
// exported — reach the sandboxed command. HOME points at the sandbox's own
// tmpfs so tools never try to write back into the host's home directory.
//
// A NUL byte would be parsed by bwrap as a list separator and could
// smuggle in extra options (a slide could mount any host path): names
// holding one are skipped, values are cut at the first NUL. Names are
// sorted so the list is deterministic.
func sandboxEnvArgs(env expand.Environ) []string {
	values := map[string]string{}
	env.Each(func(name string, vr expand.Variable) bool {
		if !vr.IsSet() {
			delete(values, name)
			return true
		}
		if vr.Exported && vr.Kind == expand.String {
			values[name] = vr.String()
		}
		return true
	})
	values["HOME"] = "/tmp"
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	var out []string
	for _, name := range names {
		if strings.Contains(name, "\x00") {
			continue
		}
		value := values[name]
		if i := strings.IndexByte(value, 0); i >= 0 {
			value = value[:i]
		}
		out = append(out, "--setenv", name, value)
	}
	return out
}

// sandboxLookPath finds the program for name the way a shell would, but only
// among the mounts: PATH entries that are not visible in the sandbox are
// skipped, so /usr/bin/node is found behind a ~/.bun/bin/node. This gives
// useful errors and picks the right program; it is not what confines the
// command. A slide can change a symlink right after this check, but the
// command is then resolved inside the sandbox, where only the mounts exist.
func sandboxLookPath(cwd string, env expand.Environ, name string, mounts []string) (string, error) {
	hidden := func(path string) error {
		return fmt.Errorf("sandbox: %s is outside the sandbox; allow it with --bwrap-ro", path)
	}
	if strings.Contains(name, "/") {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		// Before touching the host: do not reveal what exists there.
		if !withinAny(path, mounts) {
			return "", hidden(name)
		}
		return interp.LookPathDir(cwd, env, name)
	}
	resolved := slices.Clone(mounts)
	for _, m := range mounts {
		if r, err := filepath.EvalSymlinks(m); err == nil {
			resolved = append(resolved, r)
		}
	}
	firstHidden := ""
	for _, dir := range filepath.SplitList(env.Get("PATH").String()) {
		path, err := interp.LookPathDir(cwd, expand.ListEnviron("PATH="+dir), name)
		if err != nil {
			continue
		}
		target, err := filepath.EvalSymlinks(path)
		if err == nil && withinAny(path, mounts) && withinAny(target, resolved) {
			return path, nil
		}
		if firstHidden == "" {
			firstHidden = path
		}
	}
	if firstHidden != "" {
		return "", hidden(firstHidden)
	}
	return "", fmt.Errorf("%q: executable file not found in $PATH", name)
}

// isWithin reports whether path is dir or lies below it, by name only.
func isWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func withinAny(path string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(dir string) bool { return isWithin(path, dir) })
}

// checkNestedMounts refuses a mount that lies inside a directory slides can
// write to (root or a --bwrap-rw path). bwrap follows symlinks in mount
// sources, so a slide could replace the nested path with a link and have any
// host path mounted by the next command. root is empty at startup, when the
// run root is not known yet.
func checkNestedMounts(root string, extraRO, extraRW []string) error {
	writable := slices.Clone(extraRW)
	mounts := slices.Concat(extraRO, extraRW)
	if root != "" {
		writable = append(writable, root)
		mounts = append(mounts, root)
	}
	for _, w := range writable {
		for _, m := range mounts {
			if filepath.Clean(m) == filepath.Clean(w) {
				continue
			}
			nested := isWithin(m, w)
			realM, errM := filepath.EvalSymlinks(m)
			realW, errW := filepath.EvalSymlinks(w)
			if errM == nil && errW == nil && realM != realW {
				nested = nested || isWithin(realM, realW)
			}
			if nested {
				return fmt.Errorf("refusing to mount %s: it is inside %s, which slides can write to", m, w)
			}
		}
	}
	return nil
}

// sandboxBindDirs lists the host paths to bind read-only: the bare-minimum
// system dirs and /etc entries that exist, and any extra paths opted into
// with --bwrap-ro. The list must not depend on the command. A slide controls
// what a command name points to and can swap a symlink between a check and
// the mount, which would expose any host file. No path that is $HOME itself
// or contains it is ever mounted.
func sandboxBindDirs(root string, extraRO []string) []string {
	var dirs []string
	seen := map[string]bool{root: true}
	add := func(dir string) {
		if dir == "/" || dir == "." || seen[dir] || containsHome(dir) {
			return
		}
		info, err := os.Stat(dir)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	for _, dir := range sandboxSystemDirs {
		add(dir)
	}
	for _, p := range sandboxEtcPaths {
		add(p)
	}
	for _, p := range extraRO {
		add(p)
	}
	return dirs
}

// splitPaths splits a comma-separated path list, dropping empty entries.
func splitPaths(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// containsHome reports whether dir is the user's home directory or one of
// its ancestors — mounting any of those read-only would expose everything
// under $HOME (ssh keys, credentials, …). Symlinks are resolved on both
// sides so a link to $HOME is caught. When the home directory is unknown
// the guard refuses everything: mounting blindly could expose it.
func containsHome(dir string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	rel, err := filepath.Rel(dir, home)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// CheckBwrap validates a --bwrap configuration at startup: the mode must be
// off, isolate or net, sandboxing must be possible on this platform (bwrap
// is Linux-only and not installed everywhere), HOME must be known for the
// $HOME mount guard, every extra mount path must be absolute, exist and
// stay clear of $HOME, and bwrap must actually be able to start a sandbox
// (it can be installed but blocked by container or AppArmor rules on user
// namespaces). Per-command runs still fail closed as a second line of
// defence.
func CheckBwrap(mode, ro, rw string) error {
	switch mode {
	case "", "off":
		return nil
	case "isolate", "net":
	default:
		return fmt.Errorf("invalid --bwrap value %q: want off, isolate or net", mode)
	}
	if runtime.GOOS == "windows" {
		return fmt.Errorf("--bwrap=%s: the bubblewrap sandbox is not supported on Windows", mode)
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		return fmt.Errorf("--bwrap=%s: bwrap not found in PATH (%v); install bubblewrap or use --bwrap=off", mode, err)
	}
	if _, err := os.UserHomeDir(); err != nil {
		return fmt.Errorf("--bwrap=%s: HOME is not set; the sandbox's $HOME mount guard would refuse every mount", mode)
	}
	for _, p := range append(splitPaths(ro), splitPaths(rw)...) {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("--bwrap: extra mount path %q is not absolute", p)
		}
		if containsHome(p) {
			return fmt.Errorf("--bwrap: extra mount path %q is $HOME or contains it", p)
		}
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("--bwrap: extra mount path %q: %v", p, err)
		}
	}
	if err := checkNestedMounts("", splitPaths(ro), splitPaths(rw)); err != nil {
		return fmt.Errorf("--bwrap: %w", err)
	}
	if err := trialSandbox(mode == "net", splitPaths(ro), splitPaths(rw)); err != nil {
		return fmt.Errorf("--bwrap=%s: bwrap cannot start a sandbox: %w", mode, err)
	}
	return nil
}

// trialSandbox runs `true` the way a terminal command runs, with the same
// options and mounts. bwrap can be installed but blocked, for example by
// container seccomp or AppArmor rules, and such rules may block only some of
// the options.
func trialSandbox(allowNet bool, extraRO, extraRW []string) error {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp("", "slides-bwrap-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	var out bytes.Buffer
	hc := interp.HandlerContext{Env: bwrapRunnerEnv(), Dir: root, Stdout: &out, Stderr: &out}
	path, err := sandboxLookPath(root, hc.Env, "true", slices.Concat(sandboxSystemDirs, extraRO, extraRW))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := runSandboxed(ctx, hc, bwrap, root, path, []string{"true"}, allowNet, extraRO, extraRW); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}
