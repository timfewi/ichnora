package policy

import (
	"errors"
	"path/filepath"
	"strings"
)

const (
	identityVersion = "v1"
	unknownGit      = "-"
	// AbsentIdentity marks a root that was already missing before the service
	// could observe it. No directory has inode 0, so nothing ever matches it.
	AbsentIdentity = "v1:0.0:-"
)

// RootIdentity names the directory at a checkout root and its Git directory
// by inode and creation time. Both survive a rename on one filesystem. A
// copy, a new clone or a cross-filesystem move produces a different value.
// It never reads tracked files. The device number is omitted because some
// filesystems assign a new one on every mount.
func (p *Policy) RootIdentity(root string) (string, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if resolved != root {
		return "", errors.New("checkout path is an alias")
	}
	dir, err := directoryStamp(root)
	if err != nil {
		return "", err
	}
	git := unknownGit
	if path := checkoutGitDirectory(root); path != "" {
		if stamp, err := directoryStamp(path); err == nil {
			git = stamp
		}
	}
	return strings.Join([]string{identityVersion, dir, git}, ":"), nil
}

func checkoutGitDirectory(root string) string {
	marker := filepath.Join(root, ".git")
	if gitDirectory(marker) {
		return marker
	}
	target, ok := strings.CutPrefix(gitMetadata(marker), "gitdir: ")
	if !ok || target == "" {
		return ""
	}
	if target = relativeTo(root, target); gitDirectory(target) {
		return target
	}
	return ""
}

// ValidIdentity checks the stored format. An empty value means unobserved.
func ValidIdentity(s string) bool {
	if s == "" {
		return true
	}
	parts := strings.Split(s, ":")
	return len(parts) == 3 && parts[0] == identityVersion && validStamp(parts[1]) &&
		(parts[2] == unknownGit || validStamp(parts[2]))
}

func validStamp(s string) bool {
	inode, born, ok := strings.Cut(s, ".")
	return ok && inode != "" && born != "" && strings.Trim(inode+born, "0123456789") == ""
}

// SameIdentity requires the same directory. A Git directory that cannot be
// resolved, such as a link awaiting repair, does not contradict it.
func SameIdentity(a, b string) bool {
	x, y := strings.Split(a, ":"), strings.Split(b, ":")
	if len(x) != 3 || len(y) != 3 || x[0] != y[0] || x[1] != y[1] {
		return false
	}
	return x[2] == y[2] || x[2] == unknownGit || y[2] == unknownGit
}

// StrongIdentity reports whether the filesystem supplied a creation time.
// An inode number alone can be reused immediately after a deletion.
func StrongIdentity(s string) bool {
	parts := strings.Split(s, ":")
	return len(parts) == 3 && validStamp(parts[1]) && !strings.HasSuffix(parts[1], ".0")
}
