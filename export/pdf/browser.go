package pdf

// browser owns one headless Chrome process launched with a remote-debugging
// port, the WebSocket/CDP connection to it, and the throwaway profile dir. One
// browser per export run drives every slide as a separate page target over the
// single connection (see CaptureBatch / Generate).

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"time"

	"github.com/oktalz/gopherence/environment"
)

// devtoolsLine matches Chrome's stderr announcement of its debugging endpoint,
// e.g. "DevTools listening on ws://127.0.0.1:PORT/devtools/browser/<uuid>".
var devtoolsLine = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

type browser struct {
	stderr io.ReadCloser
	cmd    *exec.Cmd
	cdp    *cdpClient

	work      string
	closeOnce sync.Once
}

// chromeFlags are the headless safety/determinism flags shared with the old CLI
// path. No URL, no --screenshot/--print-to-pdf: we drive everything over CDP.
func chromeFlags(work string) []string {
	flags := []string{
		"--headless=new",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--hide-scrollbars",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--user-data-dir=" + work,
		"--remote-debugging-port=0", // ephemeral; we read the chosen port from stderr
	}
	if chromeNeedsNoSandbox() {
		flags = append(flags, "--no-sandbox")
	}
	return flags
}

// chromeNeedsNoSandbox decides whether to launch Chrome with --no-sandbox.
// The rendered content is our own /print page, but author-embedded iframes
// can pull arbitrary https resources into it, so keep Chrome's sandbox
// whenever the host can support it. It can't when running as root (Chrome
// refuses) or inside a typical container without user namespaces — the two
// cases the flag existed for. GOPHERENCE_CHROME_NO_SANDBOX=1/0 (or legacy SLIDES_*) overrides the
// autodetection either way for unusual hosts.
func chromeNeedsNoSandbox() bool {
	switch environment.Getenv("CHROME_NO_SANDBOX") {
	case "1", "true", "yes":
		return true
	case "0", "false", "no":
		return false
	}
	if os.Geteuid() == 0 {
		return true
	}
	// Container markers: Docker and Podman/cri-o respectively.
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// launchBrowser starts Chrome, discovers its DevTools endpoint, and connects.
// bin == "" → Find(). The supplied context bounds startup+connect; the returned
// browser stays alive until Close (or the process dies). Returns
// ErrChromeNotFound (wrapped) when no browser binary is available.
func launchBrowser(ctx context.Context, bin string) (*browser, error) {
	if bin == "" {
		var err error
		if bin, err = Find(); err != nil {
			return nil, err
		}
	}
	work, err := os.MkdirTemp("", "gopherence-cdp-")
	if err != nil {
		return nil, fmt.Errorf("pdf: temp dir: %w", err)
	}

	// Not CommandContext: we own the kill in Close so we can sequence
	// cdp-close → kill → wait → rmdir deterministically.
	cmd := exec.Command(bin, chromeFlags(work)...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(work)
		return nil, fmt.Errorf("pdf: stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(work)
		return nil, fmt.Errorf("pdf: start chrome: %w", err)
	}

	b := &browser{cmd: cmd, work: work, stderr: stderr}

	wsURL, err := b.discoverEndpoint(ctx, stderr)
	if err != nil {
		b.Close()
		return nil, err
	}

	ws, err := dialWS(ctx, wsURL)
	if err != nil {
		b.Close()
		return nil, fmt.Errorf("pdf: connect devtools: %w", err)
	}
	b.cdp = newCDPClient(ws)
	return b, nil
}

// discoverEndpoint scans Chrome's stderr for the DevTools URL, then keeps
// draining stderr in the background so Chrome never blocks on a full pipe over
// a long run. Returns the ws:// URL or an error if startup is cancelled or the
// line never appears.
func (*browser) discoverEndpoint(ctx context.Context, stderr io.Reader) (string, error) {
	type result struct {
		err error
		url string
	}
	found := make(chan result, 1)
	br := bufio.NewReader(stderr)
	go func() {
		for {
			line, err := br.ReadString('\n')
			if m := devtoolsLine.FindStringSubmatch(line); m != nil {
				found <- result{url: m[1]}
				// Keep draining so the pipe never fills; discard the rest.
				go io.Copy(io.Discard, br)
				return
			}
			if err != nil {
				found <- result{err: fmt.Errorf("pdf: chrome exited before DevTools endpoint: %w", err)}
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-found:
		return r.url, r.err
	}
}

// Close tears everything down in order: CDP/WS first, then kill Chrome, reap
// it, and remove the profile dir. Idempotent.
func (b *browser) Close() {
	b.closeOnce.Do(func() {
		if b.cdp != nil {
			b.cdp.Close()
		}
		if b.cmd != nil && b.cmd.Process != nil {
			_ = b.cmd.Process.Kill()
			// Reap to avoid a zombie; bound the wait so a stuck process can't
			// hang the handler.
			done := make(chan struct{})
			go func() { _ = b.cmd.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		}
		if b.work != "" {
			_ = os.RemoveAll(b.work)
		}
	})
}
