package model

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExpandSymlink(t *testing.T) {
	t.Run("simple", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("a.txt", NewFileEntry([]byte{}, "text/plain").Entry)
		m.InsertEntry("link", NewSymlinkEntry("a.txt").Entry)
		path, err := m.ExpandSymlink("link")
		require.NoError(t, err)
		assert.Equal(t, "a.txt", path)
	})

	t.Run("double", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("a.txt", NewFileEntry([]byte{}, "text/plain").Entry)
		m.InsertEntry("link1", NewSymlinkEntry("a.txt").Entry)
		m.InsertEntry("link2", NewSymlinkEntry("link1").Entry)
		path, err := m.ExpandSymlink("link2")
		require.NoError(t, err)
		assert.Equal(t, "a.txt", path)
	})

	t.Run("tripleErr", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("a.txt", NewFileEntry([]byte{}, "text/plain").Entry)
		m.InsertEntry("link1", NewSymlinkEntry("a.txt").Entry)
		m.InsertEntry("link2", NewSymlinkEntry("link1").Entry)
		m.InsertEntry("link3", NewSymlinkEntry("link2").Entry)
		path, err := m.ExpandSymlink("link3")
		require.ErrorIs(t, err, ErrBrokenSymlink)
		assert.Empty(t, path)
	})

	t.Run("nested", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("foo/bar.txt", NewFileEntry([]byte{}, "text/plain").Entry)
		m.InsertEntry("xxx/link", NewSymlinkEntry("../foo/bar.txt").Entry)
		path, err := m.ExpandSymlink("xxx/link")
		require.NoError(t, err)
		assert.Equal(t, "foo/bar.txt", path)
	})

	t.Run("nested2", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("foo/bar.txt", NewFileEntry([]byte{}, "text/plain").Entry)
		m.InsertEntry("xxx", NewSymlinkEntry("foo").Entry)
		m.InsertEntry("yyy/link", NewSymlinkEntry("../xxx/bar.txt").Entry)
		path, err := m.ExpandSymlink("yyy/link")
		require.NoError(t, err)
		assert.Equal(t, "foo/bar.txt", path)
	})
}

func TestLintSymlinks(t *testing.T) {
	t.Run("abs", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("link1", NewSymlinkEntry("/foo/bar").Entry)
		m.lintSymlinks()
		assert.Equal(t, []Problem{
			{"/link1", `broken symbolic link: /foo/bar: target is absolute`},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("loop", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("a.txt", NewFileEntry([]byte{}, "text/plain").Entry)
		m.InsertEntry("link1", NewSymlinkEntry("a.txt").Entry)
		m.InsertEntry("link2", NewSymlinkEntry("link1").Entry)
		m.InsertEntry("link3", NewSymlinkEntry("link2").Entry)
		m.InsertEntry("link4", NewSymlinkEntry("link3").Entry)
		m.lintSymlinks()
		assert.Equal(t, []Problem{
			{"/link4", `broken symbolic link: gave up after 3 traversals`},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("missing", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("link1", NewSymlinkEntry("a.txt").Entry)
		m.InsertEntry("link2", NewSymlinkEntry("link1").Entry)
		m.lintSymlinks()
		assert.Equal(t, []Problem{
			{"/link1", `broken symbolic link: a.txt: target not found`},
			{"/link2", `broken symbolic link: a.txt: target not found`},
		}, slices.Collect(m.IterProblems()))
	})
}
