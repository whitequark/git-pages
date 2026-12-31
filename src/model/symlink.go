package model

import (
	"errors"
	"fmt"
	"path"
)

var ErrBrokenSymlink = errors.New("broken symbolic link")

// Maximum symlink depth. The default value of 2 minimizes resource use.
var MaxSymlinkDepth uint = 2

func (m Manifest) ExpandSymlink(linkPath string) (string, error) {
	var levels uint
again:
	for levels = 0; levels <= MaxSymlinkDepth; levels += 1 {
		parts := PathSegments(linkPath)
		for i := 1; i <= len(parts); i++ {
			linkPath = path.Join(parts[:i]...)
			if symlink := m.GetEntry(linkPath).AsSymlink(); symlink != nil {
				linkPath = path.Join(
					path.Dir(linkPath),
					symlink.Target(),
					path.Join(parts[i:]...),
				)
				continue again
			}
		}
		break
	}
	if levels <= MaxSymlinkDepth {
		return linkPath, nil
	} else {
		return "", fmt.Errorf("%w: gave up after %d traversals",
			ErrBrokenSymlink, MaxSymlinkDepth+1)
	}
}

// lintSymlinks checks for broken symlinks. Absolute symlinks are removed (this namespace is
// fully reserved for git-pages itself, see e.g. [BlobReferencePrefix]), relative symlinks are
// kept in place even if broken. Note that the linting and the serving git-pages instance may have
// a different [MaxSymlinkDepth] value.
func (m Manifest) lintSymlinks() {
	for entryPath, entry := range m.IterEntries(IterEntries_External) {
		if symlink := entry.AsSymlink(); symlink != nil {
			if path.IsAbs(symlink.Target()) {
				m.AddFileProblem(entryPath, "%s: %s: target is absolute",
					ErrBrokenSymlink, symlink.Target())
				m.RemoveEntry(entryPath)
			} else if targetPath, err := m.ExpandSymlink(symlink.Target()); err != nil {
				m.AddFileProblem(entryPath, "%s", err)
			} else if targetEntry := m.GetEntry(targetPath); !targetEntry.IsValid() {
				m.AddFileProblem(entryPath, "%s: %s: target not found",
					ErrBrokenSymlink, targetPath)
			}
		}
	}
}
