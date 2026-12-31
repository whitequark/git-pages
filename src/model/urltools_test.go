package model

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPathSegments(t *testing.T) {
	assert.Equal(t, []string{""}, PathSegments(""))
	assert.Equal(t, []string{""}, PathSegments("/"))
	assert.Equal(t, []string{"foo", "bar"}, PathSegments("foo/bar"))
	assert.Equal(t, []string{"foo", "bar"}, PathSegments("/foo/bar"))
	assert.Equal(t, []string{"foo", "bar", ""}, PathSegments("foo/bar/"))
	assert.Equal(t, []string{"foo", "bar", ""}, PathSegments("/foo/bar/"))

	// Kind of weird behavior around trailing / but it's designed to be joined back.
	for _, path := range []string{"/", "/foo", "/foo/", "/foo/bar", "/foo/bar/"} {
		assert.Equal(t, path, "/"+strings.Join(PathSegments(path), "/"))
	}
}
