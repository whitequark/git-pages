package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitHasherFromSize(t *testing.T) {
	hasher, err := GitObjectFormatFromSize(20)
	require.NoError(t, err)
	assert.Equal(t, GitObjectFormat_SHA1, hasher)

	hasher, err = GitObjectFormatFromSize(32)
	require.NoError(t, err)
	assert.Equal(t, GitObjectFormat_SHA256, hasher)

	hasher, err = GitObjectFormatFromSize(0)
	require.ErrorIs(t, err, ErrInvalidGitObjectID)
	assert.Equal(t, GitObjectFormat_Invalid, hasher)

	hasher, err = GitObjectFormatFromSize(10)
	require.ErrorIs(t, err, ErrInvalidGitObjectID)
	assert.Equal(t, GitObjectFormat_Invalid, hasher)
}

func TestGitObjectIDFromHex(t *testing.T) {
	sha1Id := "cdc30046f92e0984b01a8740e5ac20082babe838"
	oid, err := GitObjectIDFromHex(sha1Id)
	require.NoError(t, err)
	assert.True(t, oid.IsValid())
	assert.Equal(t, sha1Id, oid.String())
	assert.Equal(t, GitObjectFormat_SHA1, oid.Format())

	sha256Id := "9c4e442687a9959655928e338355eb85ae23ac873148f3cba90cf074ad61ccab"
	oid, err = GitObjectIDFromHex(sha256Id)
	require.NoError(t, err)
	assert.True(t, oid.IsValid())
	assert.Equal(t, sha256Id, oid.String())
	assert.Equal(t, GitObjectFormat_SHA256, oid.Format())

	oid, err = GitObjectIDFromHex("")
	require.ErrorIs(t, err, ErrInvalidGitObjectID)
	assert.False(t, oid.IsValid())
	assert.Equal(t, GitObjectFormat_Invalid, oid.Format())

	oid, err = GitObjectIDFromHex("aaa")
	require.ErrorIs(t, err, ErrInvalidGitObjectID)
	assert.False(t, oid.IsValid())
	assert.Equal(t, GitObjectFormat_Invalid, oid.Format())
}

func TestGitObjectIDFromBlob(t *testing.T) {
	data := "meow meow\n"
	oid := GitObjectIDFromBlob(GitObjectFormat_SHA1, []byte(data))
	assert.Equal(t, "6f6b544d1a3605ed85b3645784e2773e3564fc25", oid.String())
	oid = GitObjectIDFromBlob(GitObjectFormat_SHA256, []byte(data))
	assert.Equal(t, "79a16fe2e1dff84229b101fb080132c6e036fc949681f1cfda74614ae5658271", oid.String())
}

func TestGitObjectID(t *testing.T) {
	assert.PanicsWithValue(t, "invalid git object id", func() { GitObjectID{}.MustValid() })
}
