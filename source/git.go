package source

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitOptions describes what to clone.
type GitOptions struct {
	URL  string // anything `git clone` accepts (https, ssh, scp-style, local path)
	Ref  string // branch or tag; empty = remote default branch
	Path string // deck directory inside the repo; empty = auto-pick / prompt
}

// Git shallow-clones opts.URL into a fresh temp dir and resolves the deck
// directory. On error nothing is left behind on disk.
func Git(ctx context.Context, opts GitOptions) (*Source, error) {
	if opts.URL == "" {
		return nil, errors.New("git: empty url")
	}
	// Never let the URL or ref be parsed as a git option.
	if strings.HasPrefix(opts.URL, "-") {
		return nil, fmt.Errorf("git: invalid url %q", opts.URL)
	}
	if strings.HasPrefix(opts.Ref, "-") {
		return nil, fmt.Errorf("git: invalid ref %q", opts.Ref)
	}

	tmp, cleanup, err := tempTree("git")
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			cleanup()
		}
	}()

	repo := filepath.Join(tmp, "repo")
	log.Printf("gopherence: cloning %s%s into %s", opts.URL, refSuffix(opts.Ref), repo)
	if err := clone(ctx, opts.URL, opts.Ref, repo); err != nil {
		return nil, err
	}
	src, err := finish("git", repo, opts.Path, cleanup)
	if err != nil {
		return nil, err
	}
	ok = true
	return src, nil
}

func refSuffix(ref string) string {
	if ref == "" {
		return ""
	}
	return " (ref " + ref + ")"
}

// clone runs a shallow single-branch clone. git's own progress and any
// credential prompts go to the terminal; without a terminal, prompting is
// disabled so a private repo fails fast instead of hanging a container.
func clone(ctx context.Context, url, ref, dest string) error {
	args := []string{
		// ext:: runs an arbitrary command as the "transport" — never wanted here.
		"-c", "protocol.ext.allow=never",
		"clone", "--depth", "1", "--single-branch", "--no-tags",
	}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, "--", url, dest)

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if isTerminal(os.Stdin) {
		cmd.Stdin = os.Stdin
	} else {
		cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	}
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("git: `git` binary not found in PATH (required for --git)")
		}
		if ctx.Err() != nil {
			return fmt.Errorf("git: clone cancelled: %w", ctx.Err())
		}
		return fmt.Errorf("git: clone %s failed: %w", url, err)
	}
	return nil
}
