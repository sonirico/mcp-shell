package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	errEscapesWorkspace  = errors.New("escapes the workspace")
	errRepositoryOutside = errors.New("may point git outside the workspace")
)

type workspace struct {
	root string
}

func newWorkspace(root string) (*workspace, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}

	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}

	abs, err := filepath.Abs(resolved)
	if err != nil {
		return nil, err
	}

	return &workspace{root: abs}, nil
}

func (w *workspace) resolve(rel string) (string, error) {
	if rel == "" || rel == "." {
		return w.root, nil
	}

	var candidate string
	if filepath.IsAbs(rel) {
		candidate = filepath.Clean(rel)
	} else {
		candidate = filepath.Clean(filepath.Join(w.root, rel))
	}

	resolved, err := resolveSymlinks(candidate)
	if err != nil {
		return "", err
	}

	if resolved != w.root && !strings.HasPrefix(resolved, w.root+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q %w", rel, errEscapesWorkspace)
	}

	return resolved, nil
}

// resolveForWrite is resolve plus a refusal to hand back any path inside git's
// control surface. The .git directory and .gitattributes files change which
// programs git runs during ordinary read operations (content filters, hooks,
// aliases, pager, external diff). Those files are the server's to own, not the
// client's: a client that could write them could turn a read-only git tool such
// as git_diff into arbitrary command execution. Every mutating filesystem tool
// resolves through here, so the guarantee holds no matter which tool is called.
// Names are compared case-folded: on a case-insensitive filesystem (macOS APFS
// default) ".GIT" and ".gitattributeſ" open the same files (GHSA-vv99-jjh6-3c8x).
func (w *workspace) resolveForWrite(rel string) (string, error) {
	abs, err := w.resolve(rel)
	if err != nil {
		return "", err
	}

	if err := w.checkControlSurface(rel, abs); err != nil {
		return "", err
	}

	return abs, nil
}

// resolveEntryForWrite is resolveForWrite for the directory entry itself: a
// symlink in the last component is not followed, so delete and move act on the
// link instead of its target.
func (w *workspace) resolveEntryForWrite(rel string) (string, error) {
	entry := filepath.Clean(rel)
	if !filepath.IsAbs(rel) {
		entry = filepath.Join(w.root, rel)
	}
	if entry == w.root {
		return w.root, nil
	}

	parent, err := w.resolve(filepath.Dir(entry))
	if err != nil {
		return "", err
	}
	abs := filepath.Join(parent, filepath.Base(entry))

	if err := w.checkControlSurface(rel, abs); err != nil {
		return "", err
	}

	return abs, nil
}

func (w *workspace) checkControlSurface(rel, abs string) error {
	within, err := filepath.Rel(w.root, abs)
	if err != nil {
		return err
	}

	for _, seg := range strings.Split(within, string(filepath.Separator)) {
		if strings.EqualFold(seg, ".git") || strings.EqualFold(seg, ".gitattributes") {
			return fmt.Errorf("path %q is inside git's control surface and is not writable", rel)
		}
	}

	return nil
}

// checkRepository refuses a repository whose .git redirects git to another
// location: a gitdir or commondir file, alternates, or symlinked storage. Git
// would then serve history from outside the workspace. A missing .git is left for
// git to report.
func (w *workspace) checkRepository() error {
	gitDir := filepath.Join(w.root, ".git")
	info, err := os.Lstat(gitDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf(".git %w", errRepositoryOutside)
	}

	objects := filepath.Join(gitDir, "objects")
	for _, redirect := range []string{
		filepath.Join(gitDir, "commondir"),
		filepath.Join(objects, "info", "alternates"),
	} {
		if _, err := os.Lstat(redirect); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s %w", redirect, errRepositoryOutside)
		}
	}

	for _, dir := range []string{gitDir, objects, filepath.Join(objects, "pack")} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("%s %w", filepath.Join(dir, entry.Name()), errRepositoryOutside)
			}
		}
	}

	return nil
}

func resolveSymlinks(candidate string) (string, error) {
	ancestor := candidate
	var suffix []string

	for {
		if _, err := os.Lstat(ancestor); err == nil {
			break
		}

		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			break
		}

		suffix = append([]string{filepath.Base(ancestor)}, suffix...)
		ancestor = parent
	}

	resolvedAncestor, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", err
	}

	return filepath.Join(append([]string{resolvedAncestor}, suffix...)...), nil
}
