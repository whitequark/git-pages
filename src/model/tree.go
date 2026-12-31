package model

import (
	"errors"
	"fmt"
	"path"
)

// FSError indicates an error related to the virtual filesystem of a site.
type FSError struct {
	text string
}

// Error describes the issue.
func (err FSError) Error() string {
	return err.text
}

var ErrFileNotFound = FSError{"file not found"}
var ErrNotDirectory = FSError{"not a directory"}

// FSNode represents a node in the virtual filesystem of a site.
type FSNode struct {
	path  string
	nodes map[string]*FSNode
	entry Entry
}

func RootFSNode() *FSNode {
	return &FSNode{"", map[string]*FSNode{}, NewDirEntry()}
}

func (node *FSNode) pathFor(segments ...string) string {
	return path.Join(append([]string{node.path}, segments...)...)
}

func (node *FSNode) traverse(segments ...string) (newNode *FSNode, remainder []string) {
	for index, segment := range segments {
		if nextNode, ok := node.nodes[segment]; ok {
			node = nextNode
		} else {
			newNode = node
			remainder = segments[index:]
			return
		}
	}
	return node, []string{}
}

func (node *FSNode) mustDir() error {
	if node.entry.Mode() != Mode_Dir {
		return fmt.Errorf("%s: %w", node.pathFor(), ErrNotDirectory)
	}
	return nil
}

// Find locates a child node.
func (node *FSNode) Find(segments ...string) (*FSNode, error) {
	if node, segments := node.traverse(segments...); len(segments) == 0 {
		return node, nil
	} else {
		return nil, fmt.Errorf("%s: %w", node.pathFor(segments...), ErrFileNotFound)
	}
}

// MakeDirs creates a directory. If it already exists, does nothing. The semantics of [MakeDirs]
// is similar to that of tar unpacking a directory.
func (node *FSNode) MakeDirs(segments ...string) (*FSNode, error) {
	node, segments = node.traverse(segments...)
	if err := node.mustDir(); err != nil {
		return nil, err
	}
	for _, segment := range segments {
		newNode := &FSNode{
			path:  node.pathFor(segments...),
			nodes: map[string]*FSNode{},
			entry: NewDirEntry(),
		}
		node.nodes[segment] = newNode
		node = newNode
	}
	return node, nil
}

func splitLast(segments []string) ([]string, string) {
	if len(segments) == 0 {
		panic(errors.New("FSNode.splitLast"))
	}
	return segments[:len(segments)-1], segments[len(segments)-1]
}

// Insert creates a file and any parent directories that do not exist yet. If the file already
// exists, [Insert] replaces it.
func (node *FSNode) Insert(entry Entry, segments ...string) (newNode *FSNode, err error) {
	segments, lastSegment := splitLast(segments)
	if len(segments) > 0 {
		if node, err = node.MakeDirs(segments...); err != nil {
			return nil, err
		}
	}
	newNode = &FSNode{
		path:  node.pathFor(lastSegment),
		nodes: map[string]*FSNode{},
		entry: entry,
	}
	node.nodes[lastSegment] = newNode
	return newNode, nil
}

// Remove removes a subtree, regardless of its type.
func (node *FSNode) Remove(segments ...string) {
	segments, lastSegment := splitLast(segments)
	if node, remain := node.traverse(segments...); len(remain) == 0 {
		delete(node.nodes, lastSegment)
	}
}

// ImportFSNode constructs a hierarchical filesystem from the flat representation in the manifest.
func ImportFSNode(manifest Manifest, mode IterEntriesMode) (*FSNode, error) {
	rootNode := RootFSNode()
	for path, entry := range manifest.IterEntries(mode) {
		if _, err := rootNode.Insert(entry, PathSegments(path)...); err != nil {
			return nil, err
		}
	}
	return rootNode, nil
}

// Export replaces a manifest's flat representation of a filesystem with the hierarchy described
// by this node.
func (node *FSNode) Export(manifest Manifest) {
	manifest.InsertEntry(node.path, node.entry)
	for _, node := range node.nodes {
		node.Export(manifest)
	}
}
