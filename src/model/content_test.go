package model

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentType(t *testing.T) {
	ct := DetectContentType([]byte{}, "foo.html")
	assert.Equal(t, "text/html; charset=utf-8", ct.String())
	assert.Equal(t, "text/html", ct.MediaType().String())
	assert.False(t, ct.MediaType().IsRandomAccess())
	assert.False(t, ct.MediaType().IsGitPagesSpecial())

	ct = DetectContentType([]byte("<!DOCTYPE html>"), "foo.html")
	assert.Equal(t, "text/html; charset=utf-8", ct.String())
	assert.Equal(t, "text/html", ct.MediaType().String())
	assert.False(t, ct.MediaType().IsRandomAccess())

	ct = DetectContentType([]byte{}, "meow.png")
	assert.Equal(t, "image/png", ct.String())
	assert.Equal(t, "image/png", ct.MediaType().String())
	assert.False(t, ct.MediaType().IsRandomAccess())

	ct = DetectContentType([]byte{}, "meow.mp3")
	assert.Equal(t, "audio/mpeg", ct.String())
	assert.Equal(t, "audio/mpeg", ct.MediaType().String())
	assert.True(t, ct.MediaType().IsRandomAccess())

	mkvData, err := hex.DecodeString(
		`1a45dfa3a34286810142f7810142f2810442f381084282886d6174726f736b61` +
			`42878104428581021853806701000000`,
	)
	require.NoError(t, err)
	ct = DetectContentType(mkvData, "")
	assert.Equal(t, "video/webm", ct.String())
	assert.Equal(t, "video/webm", ct.MediaType().String())
	assert.True(t, ct.MediaType().IsRandomAccess())

	ct = DetectContentType([]byte{}, "meow.pdf")
	assert.Equal(t, "application/pdf", ct.String())
	assert.Equal(t, "application/pdf", ct.MediaType().String())
	assert.True(t, ct.MediaType().IsRandomAccess())
}

func TestContentTypeSpecial(t *testing.T) {
	ct := DetectContentType([]byte{}, "_redirects")
	assert.Equal(t, gitPagesMediaType, ct.String())
	assert.Equal(t, gitPagesMediaType, ct.MediaType().String())
	assert.True(t, ct.MediaType().IsRandomAccess())
	assert.True(t, ct.MediaType().IsGitPagesSpecial())

	ct = DetectContentType([]byte{}, "_headers")
	assert.Equal(t, gitPagesMediaType, ct.String())
	assert.Equal(t, gitPagesMediaType, ct.MediaType().String())
	assert.True(t, ct.MediaType().IsRandomAccess())
	assert.True(t, ct.MediaType().IsGitPagesSpecial())
}
