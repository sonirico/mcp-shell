package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const gitlinkMode = "160000 "

// gitDriverOverrides lists the repo config entries of the form
// <section>.<name>.<key> that make git run a program, with the value that
// disarms each one. The name is chosen by the repository, so the entries have to
// be listed before they can be overridden. A merge driver falls back to git's own
// text merge: an empty one would silently drop the other side's changes.
var gitDriverOverrides = []struct {
	section string
	key     string
	value   string
}{
	{section: "filter", key: "clean", value: ""},
	{section: "filter", key: "smudge", value: ""},
	{section: "filter", key: "process", value: ""},
	{section: "filter", key: "required", value: "false"},
	{section: "merge", key: "driver", value: "git merge-file %A %O %B"},
	{section: "hook", key: "command", value: "true"},
}

// gitWorkspaceEnv pins git to the repository at the workspace root: discovery
// never climbs to a repository above it, and core.worktree cannot point git at
// files outside it.
func gitWorkspaceEnv(workingDir string) ([]string, error) {
	if workingDir == "" {
		return nil, nil
	}
	root, err := filepath.Abs(workingDir)
	if err != nil {
		return nil, err
	}
	return []string{
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(root),
		"GIT_WORK_TREE=" + root,
	}, nil
}

// gitOverrideEnv returns the GIT_CONFIG_* variables that disarm every program
// configured by the repository and its submodules. They travel in the environment
// because git hands it down to the processes it starts inside submodules.
func (e *CommandExecutor) gitOverrideEnv(ctx context.Context, argv, env []string) ([]string, error) {
	workspaceEnv, err := gitWorkspaceEnv(e.config.WorkingDirectory)
	if err != nil {
		return nil, err
	}
	rootEnv := append(slices.Clone(env), workspaceEnv...)

	// Only git's own refusal means there is no repository to disarm. Any other
	// failure stops the command, which would otherwise run without the overrides.
	var keys []string
	var exitErr *exec.ExitError
	_, err = e.gitOutput(ctx, rootEnv, argv[0], "rev-parse", "--git-dir")
	switch {
	case err == nil:
		keys, err = e.gitConfigKeys(ctx, env, rootEnv, argv[0], ".")
		if err != nil {
			return nil, err
		}
	case !errors.As(err, &exitErr) || ctx.Err() != nil:
		return nil, err
	}

	var overrides []string
	for _, key := range keys {
		if value, ok := gitDriverOverride(key); ok {
			overrides = append(overrides, key, value)
		}
	}
	if gitSubcommand(argv) == "commit" {
		overrides = append(overrides, e.gitIdentity(ctx, rootEnv, argv[0], keys)...)
	}

	overrideEnv := append(workspaceEnv, "GIT_CONFIG_COUNT="+strconv.Itoa(len(overrides)/2))
	for i := 0; i < len(overrides); i += 2 {
		n := strconv.Itoa(i / 2)
		overrideEnv = append(overrideEnv,
			"GIT_CONFIG_KEY_"+n+"="+overrides[i],
			"GIT_CONFIG_VALUE_"+n+"="+overrides[i+1],
		)
	}
	return overrideEnv, nil
}

// gitConfigKeys lists the config keys of the repository at dir and, recursively,
// of its checked-out submodules. env is used for the submodules, which must not
// inherit the root's work tree.
func (e *CommandExecutor) gitConfigKeys(ctx context.Context, env, repoEnv []string, git, dir string) ([]string, error) {
	config, err := e.gitOutput(ctx, repoEnv, git, "-C", dir, "config", "--list", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	keys := strings.Split(strings.TrimSuffix(config, "\x00"), "\x00")

	index, err := e.gitOutput(ctx, repoEnv, git, "-C", dir, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(index, "\x00") {
		if !strings.HasPrefix(entry, gitlinkMode) {
			continue
		}
		_, path, _ := strings.Cut(entry, "\t")
		submodule := filepath.Join(dir, path)
		if _, err := os.Lstat(filepath.Join(e.config.WorkingDirectory, submodule, ".git")); err != nil {
			continue
		}
		submoduleKeys, err := e.gitConfigKeys(ctx, env, env, git, submodule)
		if err != nil {
			return nil, err
		}
		keys = append(keys, submoduleKeys...)
	}
	return keys, nil
}

// gitIdentity returns the operator's global user.name and user.email when the
// repository does not set its own. Only these two values are read back from the
// global config, which stays disabled for the command itself.
func (e *CommandExecutor) gitIdentity(ctx context.Context, env []string, git string, repoKeys []string) []string {
	globalEnv := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_CONFIG_GLOBAL=")
	})

	var identity []string
	for _, key := range []string{"user.name", "user.email"} {
		if slices.Contains(repoKeys, key) {
			continue
		}
		value, err := e.gitOutput(ctx, globalEnv, git, "config", "--global", "--get", key)
		if err != nil {
			continue
		}
		identity = append(identity, key, strings.TrimSuffix(value, "\n"))
	}
	return identity
}

// gitOutput runs a git query that supports the hardening itself, so it is not
// logged as a client command nor subject to max_output_size.
func (e *CommandExecutor) gitOutput(ctx context.Context, env []string, git string, args ...string) (string, error) {
	argv := e.sandboxArgv(hardenGitArgv(append([]string{git}, args...)))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	if err := e.prepareCommand(cmd); err != nil {
		return "", err
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := runGroup(ctx, cmd); err != nil {
		return "", errors.Join(fmt.Errorf("inspect git config: %w", err), errors.New(strings.TrimSpace(stderr.String())))
	}
	return stdout.String(), nil
}

func gitDriverOverride(key string) (string, bool) {
	for _, o := range gitDriverOverrides {
		if strings.HasPrefix(key, o.section+".") && strings.HasSuffix(key, "."+o.key) {
			return o.value, true
		}
	}
	return "", false
}

func gitSubcommand(argv []string) string {
	for _, tok := range argv[1:] {
		if !strings.HasPrefix(tok, "-") {
			return tok
		}
	}
	return ""
}
