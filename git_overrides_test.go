package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/server"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWorkspaceServer(t *testing.T, ws *workspace) *server.MCPServer {
	t.Helper()

	executor := newCommandExecutor(SecurityConfig{
		Enabled:          true,
		WorkingDirectory: ws.root,
		MaxExecutionTime: 30 * time.Second,
	}, zerolog.Nop())

	s := server.NewMCPServer("t", "0")
	newFSTools(ws, 0, true, zerolog.Nop()).register(s)
	newGitTools(ws, executor, true, zerolog.Nop()).register(s)

	return s
}

func newTestFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o755))
}

// newTestSubmodule adds a checked-out submodule to ws, with a modified file that
// goes through a filter whose driver touches canary.
func newTestSubmodule(t *testing.T, ws *workspace, canary string) {
	t.Helper()

	sub := &workspace{root: filepath.Join(ws.root, "sub")}
	newTestFile(t, filepath.Join(sub.root, "f.txt"), "one\n")
	newTestFile(t, filepath.Join(sub.root, ".gitattributes"), "*.txt filter=x\n")
	gitOutput(t, sub, "init", "-q")
	gitOutput(t, sub, "add", ".")
	gitOutput(t, sub, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "sub")
	gitOutput(t, ws, "add", "sub")
	gitOutput(t, ws, "commit", "-qm", "sub")
	gitOutput(t, sub, "config", "filter.x.clean", "touch "+canary+"; cat")
	newTestFile(t, filepath.Join(sub.root, "f.txt"), "two\n")
	newTestFile(t, filepath.Join(ws.root, "a.txt"), "changed\n")
}

// TestGitTools_repoProgramsDoNotRun starts from a repository that already carries
// a hostile config, as an unpacked archive would, and calls the tool that would
// run the configured program.
func TestGitTools_repoProgramsDoNotRun(t *testing.T) {
	t.Parallel()

	type testCase struct {
		name  string
		setup func(t *testing.T, ws *workspace, canary string)
		tool  string
		args  map[string]any
	}

	tests := []testCase{
		{
			name: "filter driver",
			setup: func(t *testing.T, ws *workspace, canary string) {
				newTestFile(t, filepath.Join(ws.root, ".gitattributes"), "*.txt filter=a=b\n")
				gitOutput(t, ws, "config", "filter.a=b.clean", "touch "+canary+"; cat")
				gitOutput(t, ws, "config", "filter.a=b.required", "true")
				newTestFile(t, filepath.Join(ws.root, "a.txt"), "changed\n")
			},
			tool: "git_diff",
		},
		{
			name: "config hook",
			setup: func(t *testing.T, ws *workspace, canary string) {
				gitOutput(t, ws, "config", "hook.x.event", "post-index-change")
				gitOutput(t, ws, "config", "hook.x.command", "touch "+canary)
				newTestFile(t, filepath.Join(ws.root, "c.txt"), "c\n")
			},
			tool: "git_add",
			args: map[string]any{"all": true},
		},
		{
			name: "gpg program",
			setup: func(t *testing.T, ws *workspace, canary string) {
				program := filepath.Join(t.TempDir(), "gpg")
				newTestFile(t, program, "#!/bin/sh\ntouch "+canary+"\n")
				gitOutput(t, ws, "config", "gpg.program", program)
				gitOutput(t, ws, "config", "commit.gpgsign", "true")
				newTestFile(t, filepath.Join(ws.root, "a.txt"), "changed\n")
			},
			tool: "git_commit",
			args: map[string]any{"message": "m", "all": true},
		},
		{
			name: "transport of a missing object",
			setup: func(t *testing.T, ws *workspace, canary string) {
				blob := gitOutput(t, ws, "rev-parse", "HEAD:a.txt")
				require.NoError(t, os.Remove(filepath.Join(ws.root, ".git", "objects", blob[:2], blob[2:])))
				gitOutput(t, ws, "config", "core.repositoryformatversion", "1")
				gitOutput(t, ws, "config", "extensions.partialClone", "o")
				gitOutput(t, ws, "config", "remote.o.promisor", "true")
				gitOutput(t, ws, "config", "remote.o.url", "ext::touch "+canary)
				gitOutput(t, ws, "config", "protocol.ext.allow", "always")
			},
			tool: "git_show",
			args: map[string]any{"path": "a.txt"},
		},
		{name: "submodule filter on git_status", setup: newTestSubmodule, tool: "git_status"},
		{name: "submodule filter on git_diff", setup: newTestSubmodule, tool: "git_diff"},
		{name: "submodule filter on git_add", setup: newTestSubmodule, tool: "git_add", args: map[string]any{"all": true}},
		{name: "submodule filter on git_stash", setup: newTestSubmodule, tool: "git_stash", args: map[string]any{"action": "push"}},
		{
			name: "submodule external diff",
			setup: func(t *testing.T, ws *workspace, canary string) {
				newTestSubmodule(t, ws, filepath.Join(t.TempDir(), "unused"))
				sub := &workspace{root: filepath.Join(ws.root, "sub")}
				gitOutput(t, sub, "config", "diff.external", "touch "+canary+" #")
				gitOutput(t, ws, "config", "diff.submodule", "diff")
			},
			tool: "git_diff",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := newTestRepo(t)
			canary := filepath.Join(t.TempDir(), "canary")
			tc.setup(t, ws, canary)
			s := newTestWorkspaceServer(t, ws)
			require.NoFileExists(t, canary, "setup must not trigger the program")

			callTool(t, s, tc.tool, tc.args)

			assert.NoFileExists(t, canary)
		})
	}
}

func TestGitTools_mergeDriverFallsBackToTextMerge(t *testing.T) {
	t.Parallel()
	ws := newTestRepo(t)
	canary := filepath.Join(t.TempDir(), "canary")
	file := filepath.Join(ws.root, "m.txt")
	newTestFile(t, filepath.Join(ws.root, ".gitattributes"), "m.txt merge=x\n")
	newTestFile(t, file, "1\n2\n3\n4\n5\n6\n")
	gitOutput(t, ws, "add", ".")
	gitOutput(t, ws, "commit", "-qm", "base")
	gitOutput(t, ws, "config", "merge.x.driver", "touch "+canary)
	newTestFile(t, file, "one\n2\n3\n4\n5\n6\n")
	gitOutput(t, ws, "stash")
	newTestFile(t, file, "1\n2\n3\n4\n5\nsix\n")
	gitOutput(t, ws, "commit", "-qam", "other")
	s := newTestWorkspaceServer(t, ws)

	res := callTool(t, s, "git_stash", map[string]any{"action": "pop"})

	require.False(t, res.IsError)
	assert.NoFileExists(t, canary)
	merged, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "one\n2\n3\n4\n5\nsix\n", string(merged))
}

// TestGitTools_plantedBareRepository builds a bare-layout repository out of files
// a client may write, none of which is under .git.
func TestGitTools_plantedBareRepository(t *testing.T) {
	t.Parallel()
	ws := newTestWorkspace(t)
	canary := filepath.Join(t.TempDir(), "canary")
	s := newTestWorkspaceServer(t, ws)
	for path, content := range map[string]string{
		"HEAD":            "ref: refs/heads/m\n",
		"objects/k":       "",
		"refs/k":          "",
		"info/attributes": "*.txt filter=x\n",
		"config":          "[core]\n\tbare = false\n\tworktree = " + ws.root + "\n[filter \"x\"]\n\tclean = \"touch " + canary + "; cat\"\n",
		"a.txt":           "a\n",
	} {
		require.False(t, callTool(t, s, "write_file", map[string]any{"path": path, "content": content}).IsError)
	}

	res := callTool(t, s, "git_add", map[string]any{"paths": []any{"a.txt"}})

	assert.True(t, res.IsError)
	assert.NoFileExists(t, canary)
}

func TestGitTools_confinement(t *testing.T) {
	t.Parallel()

	t.Run("a repository above the workspace is not used", func(t *testing.T) {
		t.Parallel()
		repo := newTestRepo(t)
		ws, err := newWorkspace(filepath.Join(repo.root, "sub"))
		require.NoError(t, err)
		s := newTestWorkspaceServer(t, ws)

		res := callTool(t, s, "git_show", map[string]any{"ref": "HEAD:a.txt"})

		requireErrorText(t, res, "not a git repository")
	})

	t.Run("core.worktree outside the workspace is ignored", func(t *testing.T) {
		t.Parallel()
		ws := newTestRepo(t)
		outside := t.TempDir()
		newTestFile(t, filepath.Join(outside, "secret.txt"), "s\n")
		gitOutput(t, ws, "config", "core.worktree", outside)
		s := newTestWorkspaceServer(t, ws)

		res := callTool(t, s, "git_ls_files", map[string]any{"untracked": true})

		assert.NotContains(t, resultText(t, res), "secret.txt")
	})

	for name, redirect := range map[string]func(t *testing.T, ws, other *workspace){
		"gitdir file": func(t *testing.T, ws, other *workspace) {
			require.NoError(t, os.RemoveAll(filepath.Join(ws.root, ".git")))
			newTestFile(t, filepath.Join(ws.root, ".git"), "gitdir: "+filepath.Join(other.root, ".git")+"\n")
		},
		"symlinked git dir": func(t *testing.T, ws, other *workspace) {
			require.NoError(t, os.RemoveAll(filepath.Join(ws.root, ".git")))
			require.NoError(t, os.Symlink(filepath.Join(other.root, ".git"), filepath.Join(ws.root, ".git")))
		},
		"commondir file": func(t *testing.T, ws, other *workspace) {
			newTestFile(t, filepath.Join(ws.root, ".git", "commondir"), filepath.Join(other.root, ".git")+"\n")
		},
		"alternates file": func(t *testing.T, ws, other *workspace) {
			newTestFile(t, filepath.Join(ws.root, ".git", "objects", "info", "alternates"), filepath.Join(other.root, ".git", "objects")+"\n")
		},
		"symlinked objects": func(t *testing.T, ws, other *workspace) {
			require.NoError(t, os.RemoveAll(filepath.Join(ws.root, ".git", "objects")))
			require.NoError(t, os.Symlink(filepath.Join(other.root, ".git", "objects"), filepath.Join(ws.root, ".git", "objects")))
		},
		"symlinked pack directory": func(t *testing.T, ws, other *workspace) {
			gitOutput(t, other, "repack", "-adq")
			pack := filepath.Join("objects", "pack")
			require.NoError(t, os.RemoveAll(filepath.Join(ws.root, ".git", pack)))
			require.NoError(t, os.Symlink(filepath.Join(other.root, ".git", pack), filepath.Join(ws.root, ".git", pack)))
		},
	} {
		t.Run("another repository is not read through a "+name, func(t *testing.T) {
			t.Parallel()
			ws, other := newTestRepo(t), newTestRepo(t)
			newTestFile(t, filepath.Join(other.root, "secret.txt"), "secret\n")
			gitOutput(t, other, "add", ".")
			gitOutput(t, other, "commit", "-qm", "secret")
			blob := gitOutput(t, other, "rev-parse", "HEAD:secret.txt")
			redirect(t, ws, other)
			s := newTestWorkspaceServer(t, ws)

			res := callTool(t, s, "git_show", map[string]any{"ref": blob})

			requireErrorText(t, res, "outside the workspace")
		})
	}

	for name, newTestRoot := range map[string]func(*testing.T) *workspace{
		"git_diff does not compare files by path in a repository":      newTestRepo,
		"git_diff does not compare files by path outside a repository": newTestWorkspace,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestWorkspaceServer(t, newTestRoot(t))
			outside := t.TempDir()
			newTestFile(t, filepath.Join(outside, "a"), "same\n")
			newTestFile(t, filepath.Join(outside, "b"), "same\n")

			res := callTool(t, s, "git_diff", map[string]any{
				"ref":    filepath.Join(outside, "a"),
				"ref_to": filepath.Join(outside, "b"),
			})

			assert.True(t, res.IsError)
		})
	}
}

func TestGitTools_commitIdentity(t *testing.T) {
	// Not parallel: subtests use t.Setenv.
	newTestIdentityRepo := func(t *testing.T) *workspace {
		t.Helper()
		ws := newTestRepo(t)
		newTestFile(t, filepath.Join(ws.root, "a.txt"), "changed\n")
		home := t.TempDir()
		newTestFile(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = Global\n\temail = global@example.com\n")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", "")
		return ws
	}

	t.Run("falls back to the operator's global identity", func(t *testing.T) {
		ws := newTestIdentityRepo(t)
		gitOutput(t, ws, "config", "--unset", "user.name")
		gitOutput(t, ws, "config", "--unset", "user.email")
		s := newTestWorkspaceServer(t, ws)

		res := callTool(t, s, "git_commit", map[string]any{"message": "m", "all": true})

		require.False(t, res.IsError)
		assert.Equal(t, "Global <global@example.com>", gitOutput(t, ws, "log", "-1", "--format=%an <%ae>"))
	})

	t.Run("keeps the repository's own identity", func(t *testing.T) {
		ws := newTestIdentityRepo(t)
		s := newTestWorkspaceServer(t, ws)

		res := callTool(t, s, "git_commit", map[string]any{"message": "m", "all": true})

		require.False(t, res.IsError)
		assert.Equal(t, "t <t@t>", gitOutput(t, ws, "log", "-1", "--format=%an <%ae>"))
	})
}
