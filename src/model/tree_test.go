package model

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nodeMap = map[string]*FSNode

func dummyFileEntry() Entry {
	return NewFileEntry([]byte{}, "").Entry
}

func makeNode(path string, nodes nodeMap) *FSNode {
	entry := NewDirEntry()
	if strings.HasSuffix(path, ".txt") {
		entry = dummyFileEntry()
	}
	return &FSNode{path, nodes, entry}
}

func TestTreeFind(t *testing.T) {
	a := makeNode("a.txt", nodeMap{})
	e := makeNode("b/e.txt", nodeMap{})
	d := makeNode("b/c/d", nodeMap{})
	c := makeNode("b/c", nodeMap{"d": d})
	b := makeNode("b", nodeMap{"c": c, "e.txt": e})
	tree := makeNode("", nodeMap{"a.txt": a, "b": b})

	assert.Empty(t, tree.pathFor())
	assert.Equal(t, "a", tree.pathFor("a"))
	assert.Equal(t, "b/c/d/e", c.pathFor("d", "e"))

	node, remain := tree.traverse()
	assert.Equal(t, tree, node)
	assert.Equal(t, []string{}, remain)

	node, remain = tree.traverse("a.txt")
	assert.Equal(t, a, node)
	assert.Equal(t, []string{}, remain)

	node, remain = tree.traverse("b", "c")
	assert.Equal(t, c, node)
	assert.Equal(t, []string{}, remain)

	node, remain = tree.traverse("q", "r")
	assert.Equal(t, tree, node)
	assert.Equal(t, []string{"q", "r"}, remain)

	node, remain = tree.traverse("b", "c", "q", "r")
	assert.Equal(t, c, node)
	assert.Equal(t, []string{"q", "r"}, remain)

	node, err := tree.Find("a.txt")
	require.NoError(t, err)
	assert.Equal(t, a, node)

	node, err = tree.Find("b", "c")
	require.NoError(t, err)
	assert.Equal(t, c, node)

	node, err = tree.Find("b", "c", "q")
	require.ErrorIs(t, err, ErrFileNotFound)
	require.EqualError(t, err, "b/c/q: file not found")
	assert.Nil(t, node)
}

func TestTreeMkdir(t *testing.T) {
	c := makeNode("a/c.txt", nodeMap{})
	b := makeNode("a/b", nodeMap{})
	a := makeNode("a", nodeMap{"b": b, "c.txt": c})
	tree := makeNode("", nodeMap{"a": a})

	node, err := tree.MakeDirs()
	require.NoError(t, err)
	assert.Equal(t, tree, node)

	node, err = tree.MakeDirs("a")
	require.NoError(t, err)
	assert.Equal(t, a, node)

	node, err = tree.MakeDirs("a", "c")
	require.NoError(t, err)
	assert.Equal(t, a.nodes["c"], node)

	node, err = tree.MakeDirs("p", "q")
	require.NoError(t, err)
	assert.Equal(t, tree.nodes["p"].nodes["q"], node)
}

func TestTreeInsert(t *testing.T) {
	tree := RootFSNode()

	a, err := tree.Insert(NewDirEntry(), "a")
	require.NoError(t, err)
	assert.Equal(t, tree.nodes["a"], a)

	d, err := tree.Insert(dummyFileEntry(), "a", "b", "c", "d.txt")
	require.NoError(t, err)

	node, err := tree.Find("a", "b", "c", "d.txt")
	require.NoError(t, err)
	assert.Equal(t, Mode_File, node.entry.Mode())
	assert.Equal(t, d, node)

	node, err = tree.Find("a", "b", "c")
	require.NoError(t, err)
	assert.Equal(t, Mode_Dir, node.entry.Mode())

	_, err = tree.Insert(dummyFileEntry(), "e.txt")
	require.NoError(t, err)

	_, err = tree.Insert(dummyFileEntry(), "e.txt", "f.txt")
	require.ErrorIs(t, err, ErrNotDirectory)
	require.EqualError(t, err, "e.txt: not a directory")

	assert.Panics(t, func() { tree.Insert(dummyFileEntry()) })
}

func TestTreeRemove(t *testing.T) {
	c := makeNode("a/c.txt", nodeMap{})
	b := makeNode("a/b", nodeMap{})
	a := makeNode("a", nodeMap{"b": b, "c.txt": c})
	tree := makeNode("", nodeMap{"a": a})

	tree.Remove("a", "c.txt")
	assert.NotContains(t, a.nodes, "c")

	tree.Remove("a", "b", "p.txt")
	tree.Remove("a", "q", "p.txt")

	assert.Panics(t, func() { tree.Remove() })
}

func TestTreeImportExport(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		m1 := NewManifest()
		m1.InsertEntry("a.txt", dummyFileEntry())
		m1.InsertEntry("b", NewDirEntry())
		m1.InsertEntry("b/c", NewDirEntry())
		m1.InsertEntry("b/c/d.txt", dummyFileEntry())

		tree, err := ImportFSNode(m1, IterEntries_External)
		require.NoError(t, err)

		m2 := NewManifest()
		tree.Export(m2)

		assert.True(t, EqualManifest(m1, m2))
	})

	t.Run("errNotDir", func(t *testing.T) {
		m1 := NewManifest()
		m1.InsertEntry("a.txt", dummyFileEntry())
		m1.InsertEntry("a.txt/b.txt", dummyFileEntry())

		_, err := ImportFSNode(m1, IterEntries_External)
		require.ErrorIs(t, err, ErrNotDirectory)
		require.EqualError(t, err, "a.txt: not a directory")
	})
}
