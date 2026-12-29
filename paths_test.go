package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWorkspace(t *testing.T) *workspace {
	ws, err := newWorkspace(t.TempDir())
	require.NoError(t, err)
	return ws
}

func TestWorkspace_resolve(t *testing.T) {
	t.Parallel()

	t.Run("empty rel returns root", func(t *testing.T) {
		t.Parallel()
		ws := newTestWorkspace(t)

		got, err := ws.resolve("")

		require.NoError(t, err)
		assert.Equal(t, ws.root, got)
	})

	t.Run("nonexistent relative path joins onto root", func(t *testing.T) {
		t.Parallel()
		ws := newTestWorkspace(t)

		got, err := ws.resolve("a/b.txt")

		require.NoError(t, err)
		assert.Equal(t, filepath.Join(ws.root, "a", "b.txt"), got)
	})

	t.Run("parent traversal escapes workspace", func(t *testing.T) {
		t.Parallel()
		ws := newTestWorkspace(t)

		_, err := ws.resolve("../x")

		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")
	})

	t.Run("absolute path outside root escapes workspace", func(t *testing.T) {
		t.Parallel()
		ws := newTestWorkspace(t)
		outside := t.TempDir()

		_, err := ws.resolve(outside)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")
	})

	t.Run("symlink inside root pointing outside escapes workspace", func(t *testing.T) {
		t.Parallel()
		ws := newTestWorkspace(t)
		link := filepath.Join(ws.root, "etc-link")
		require.NoError(t, os.Symlink("/etc", link))

		_, err := ws.resolve("etc-link")

		require.Error(t, err)
		assert.Contains(t, err.Error(), "escapes")
	})

	t.Run("symlink inside root pointing inside root resolves to target", func(t *testing.T) {
		t.Parallel()
		ws := newTestWorkspace(t)
		target := filepath.Join(ws.root, "target")
		require.NoError(t, os.Mkdir(target, 0o755))
		link := filepath.Join(ws.root, "link")
		require.NoError(t, os.Symlink(target, link))

		got, err := ws.resolve("link")

		require.NoError(t, err)
		resolvedTarget, err := filepath.EvalSymlinks(target)
		require.NoError(t, err)
		assert.Equal(t, resolvedTarget, got)
	})

	t.Run("absolute path inside root resolves to itself", func(t *testing.T) {
		t.Parallel()
		ws := newTestWorkspace(t)
		inside := filepath.Join(ws.root, "inside.txt")

		got, err := ws.resolve(inside)

		require.NoError(t, err)
		assert.Equal(t, inside, got)
	})
}

func TestWorkspace_resolveForWrite(t *testing.T) {
	t.Parallel()

	type testCase struct {
		name    string
		rel     string
		refused bool
	}

	cases := []testCase{
		{name: "plain file allowed", rel: "a.txt", refused: false},
		{name: "nested plain file allowed", rel: "sub/a.txt", refused: false},
		{name: "gitignore allowed", rel: ".gitignore", refused: false},
		{name: "top-level git config refused", rel: ".git/config", refused: true},
		{name: "git hook refused", rel: ".git/hooks/pre-commit", refused: true},
		{name: "git info attributes refused", rel: ".git/info/attributes", refused: true},
		{name: "top-level gitattributes refused", rel: ".gitattributes", refused: true},
		{name: "nested gitattributes refused", rel: "sub/.gitattributes", refused: true},
		{name: "nested git dir refused", rel: "sub/.git/config", refused: true},
		{name: "upper-case git dir refused", rel: ".GIT/config", refused: true},
		{name: "mixed-case nested git dir refused", rel: "sub/.Git/hooks/pre-commit", refused: true},
		{name: "upper-case gitattributes refused", rel: ".GITATTRIBUTES", refused: true},
		{name: "long-s folded gitattributes refused", rel: ".gitattributeſ", refused: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := newTestWorkspace(t)

			got, err := ws.resolveForWrite(tc.rel)

			if tc.refused {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "git's control surface")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(ws.root, filepath.Clean(tc.rel)), got)
		})
	}
}

func TestNewWorkspace(t *testing.T) {
	t.Parallel()

	t.Run("nonexistent dir is created", func(t *testing.T) {
		t.Parallel()
		root := filepath.Join(t.TempDir(), "nested", "dir")

		ws, err := newWorkspace(root)

		require.NoError(t, err)
		info, err := os.Stat(ws.root)
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})

	t.Run("root is stored symlink-resolved", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		real := filepath.Join(base, "real")
		require.NoError(t, os.Mkdir(real, 0o755))
		link := filepath.Join(base, "link")
		require.NoError(t, os.Symlink(real, link))

		ws, err := newWorkspace(link)

		require.NoError(t, err)
		resolved, err := filepath.EvalSymlinks(link)
		require.NoError(t, err)
		assert.Equal(t, resolved, ws.root)
	})
}

func TestWorkspace_resolveSymlinkLoop(t *testing.T) {
	t.Parallel()
	ws := newTestWorkspace(t)

	a := filepath.Join(ws.root, "a")
	b := filepath.Join(ws.root, "b")
	require.NoError(t, os.Symlink(b, a))
	require.NoError(t, os.Symlink(a, b))

	_, err := ws.resolve("a")

	require.Error(t, err)
}

func TestResolveSymlinks_nonexistentAncestorsToRoot(t *testing.T) {
	t.Parallel()

	got, err := resolveSymlinks("/definitely-nonexistent-xyz-mcpshell/foo/bar")

	require.NoError(t, err)
	assert.Equal(t, "/definitely-nonexistent-xyz-mcpshell/foo/bar", got)
}

func TestWorkspace_resolveEntryForWrite(t *testing.T) {
	t.Parallel()

	type testCase struct {
		name    string
		rel     string
		want    string
		wantErr string
	}

	cases := []testCase{
		{name: "plain file", rel: "a.txt", want: "a.txt"},
		{name: "symlink is not followed", rel: "link", want: "link"},
		{name: "workspace root", rel: ".", want: "."},
		{name: "dot-dot back to the root", rel: "sub/..", want: "."},
		{name: "parent traversal escapes", rel: "../x", wantErr: "escapes"},
		{name: "entry behind an escaping directory symlink", rel: "out/x", wantErr: "escapes"},
		{name: "git dir refused", rel: ".git", wantErr: "git's control surface"},
		{name: "git dir behind a symlink refused", rel: "gitlink/config", wantErr: "git's control surface"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ws := newTestWorkspace(t)
			require.NoError(t, os.Mkdir(filepath.Join(ws.root, "sub"), 0o755))
			require.NoError(t, os.Mkdir(filepath.Join(ws.root, ".git"), 0o755))
			require.NoError(t, os.Symlink("sub", filepath.Join(ws.root, "link")))
			require.NoError(t, os.Symlink(".git", filepath.Join(ws.root, "gitlink")))
			require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(ws.root, "out")))

			got, err := ws.resolveEntryForWrite(tc.rel)

			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(ws.root, tc.want), got)
		})
	}
}
