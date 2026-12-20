package policy

import (
	"bufio"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// PrimaryCheckout recognizes an ordinary Git checkout or a linked worktree
// whose Git metadata points back to it. It never runs Git or loads Git config.
func (p *Policy) PrimaryCheckout(checkout string) string {
	marker := filepath.Join(checkout, ".git")
	if gitDirectory(marker) {
		return checkout
	}
	line := gitMetadata(marker)
	gitdir, ok := strings.CutPrefix(line, "gitdir: ")
	if !ok || gitdir == "" {
		return ""
	}
	gitdir = relativeTo(checkout, gitdir)
	common := filepath.Dir(filepath.Dir(gitdir))
	primary := filepath.Dir(common)
	if filepath.Base(filepath.Dir(gitdir)) != "worktrees" || filepath.Base(common) != ".git" {
		if p.standaloneGitDirectory(gitdir) {
			return checkout
		}
		return ""
	}
	if p.AllowedCheckout(primary) != nil || !gitDirectory(common) || !gitDirectory(gitdir) {
		return ""
	}
	commonRef := gitMetadata(filepath.Join(gitdir, "commondir"))
	backRef := gitMetadata(filepath.Join(gitdir, "gitdir"))
	if commonRef == "" || relativeTo(gitdir, commonRef) != common ||
		backRef == "" || relativeTo(gitdir, backRef) != marker {
		return ""
	}
	return primary
}

func (p *Policy) standaloneGitDirectory(gitdir string) bool {
	if p.Excluded(gitdir) {
		return false
	}
	allowed := p.AllowedCheckout(gitdir) == nil
	for dir := filepath.Dir(gitdir); !allowed && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "modules" && filepath.Base(filepath.Dir(dir)) == ".git" {
			allowed = p.AllowedCheckout(filepath.Dir(filepath.Dir(dir))) == nil
			break
		}
	}
	if !allowed || !gitDirectory(gitdir) {
		return false
	}
	_, err := os.Lstat(filepath.Join(gitdir, "commondir"))
	return errors.Is(err, os.ErrNotExist)
}

func relativeTo(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

func gitDirectory(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}
	head, err := os.Lstat(filepath.Join(path, "HEAD"))
	return err == nil && head.Mode().IsRegular()
}

func gitMetadata(path string) string {
	line, _ := readGitLine(path)
	return line
}

var errGitMetadata = errors.New("invalid Git metadata")

func openGitFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errGitMetadata
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		// Once present, a ref that disappears mid-read is not evidence
		// that a lower-priority packed value is current.
		return nil, errGitMetadata
	}
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errGitMetadata
	}
	return f, nil
}

func readGitLine(path string) (string, error) {
	f, err := openGitFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	const maxBytes = 4096
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(data) > maxBytes {
		return "", errGitMetadata
	}
	line := strings.TrimRight(string(data), "\r\n")
	if line == "" || strings.ContainsAny(line, "\x00\r\n") {
		return "", errGitMetadata
	}
	return line, nil
}

func objectID(s string) (string, error) {
	if len(s) != 40 && len(s) != 64 || strings.Trim(s, "0") == "" {
		return "", errGitMetadata
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", errGitMetadata
	}
	return strings.ToLower(s), nil
}

// GitHead resolves a detached HEAD or a symbolic ref without running Git.
// A loose ref overrides packed-refs. Only absence permits fallback.
func (p *Policy) GitHead(root string) (string, error) {
	primary := p.PrimaryCheckout(root)
	if primary == "" {
		return "", errGitMetadata
	}
	dir := filepath.Join(root, ".git")
	if !gitDirectory(dir) {
		target, ok := strings.CutPrefix(gitMetadata(dir), "gitdir: ")
		if !ok || target == "" {
			return "", errGitMetadata
		}
		dir = relativeTo(root, target)
	}
	h, err := readGitLine(filepath.Join(dir, "HEAD"))
	if err != nil {
		return "", err
	}
	ref, symbolic := strings.CutPrefix(h, "ref: ")
	if !symbolic {
		return objectID(h)
	}
	if !strings.HasPrefix(ref, "refs/") || filepath.Clean(ref) != ref || strings.Contains(ref, "..") || strings.ContainsAny(ref, " ~^:?*[\\\t") {
		return "", errGitMetadata
	}
	common := dir
	if target, err := readGitLine(filepath.Join(dir, "commondir")); err == nil {
		common = relativeTo(dir, target)
		if common != filepath.Join(primary, ".git") {
			return "", errGitMetadata
		}
	} else if !errors.Is(err, os.ErrNotExist) || primary != root {
		return "", errGitMetadata
	}
	if strings.HasPrefix(ref, "refs/bisect/") || strings.HasPrefix(ref, "refs/worktree/") || strings.HasPrefix(ref, "refs/rewritten/") {
		common = dir
	}
	if value, err := readGitLine(filepath.Join(common, ref)); err == nil {
		return objectID(value)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	f, err := openGitFile(filepath.Join(common, "packed-refs"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if sha, name, ok := strings.Cut(scanner.Text(), " "); ok && name == ref {
			return objectID(sha)
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", errGitMetadata
}
