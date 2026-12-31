package model

import (
	"bytes"
	"testing"

	"codeberg.org/git-pages/git-pages/src/names"
	"github.com/stretchr/testify/require"
)

func TestMockBlobStorage(t *testing.T) {
	blobs := NewMockBlobStorageWith(256)

	data := []byte("meow")
	err := blobs.PutBlob(t.Context(), names.HashBlobData(data), data)
	require.ErrorIs(t, err, ErrBlobMustInline)

	data = bytes.Repeat([]byte("meow"), 100)
	err = blobs.PutBlob(t.Context(), names.HashBlobData(data), data)
	require.NoError(t, err)
}
