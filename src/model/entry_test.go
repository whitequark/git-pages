package model

import (
	"bytes"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/c2h5oh/datasize"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"codeberg.org/git-pages/git-pages/src/schema"
)

func readAll(t *testing.T, reader io.ReadCloser) []byte {
	t.Helper()

	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	err = reader.Close()
	require.NoError(t, err)
	return data
}

func TestMode(t *testing.T) {
	assert.Equal(t, "dir", Mode_Dir.String())
	assert.Equal(t, "file", Mode_File.String())
	assert.Equal(t, "symlink", Mode_Symlink.String())

	assert.Equal(t, "directory", Mode_Dir.Description())
	assert.Equal(t, "file", Mode_File.Description())
	assert.Equal(t, "symbolic link", Mode_Symlink.Description())
}

func TestEncoding(t *testing.T) {
	assert.Equal(t, "identity", Encoding_Identity.String())
	assert.Equal(t, "zstd", Encoding_Zstd.String())
}

func TestEntryBasic(t *testing.T) {
	e := Entry{}
	assert.Panics(t, func() { e.MustValid() })
}

func TestDirEntry(t *testing.T) {
	entry := NewDirEntry()
	assert.Equal(t, Mode_Dir, entry.Mode())
	assert.Nil(t, entry.AsFile())
	assert.Nil(t, entry.AsSymlink())
}

func TestFileEntry(t *testing.T) {
	entry := NewFileEntryExplicit([]byte("meow meow\n"), ContentType("text/plain"), GitObjectFormat_Best)
	assert.Equal(t, Mode_File, entry.Mode())
	assert.Equal(t, &entry, entry.AsFile())
	assert.Nil(t, entry.AsSymlink())

	assert.Equal(t, 10*datasize.B, entry.Size())
	assert.Equal(t, Encoding_Identity, entry.Encoding())
	assert.Equal(t, 10*datasize.B, entry.EncodedSize())
	assert.Equal(t, "text/plain", entry.ContentType().String())
	assert.Equal(t, "79a16fe2e1dff84229b101fb080132c6e036fc949681f1cfda74614ae5658271", entry.GitHash().String())

	entry = NewFileEntryExplicit([]byte("meow meow\n"), ContentType("text/plain"), GitObjectFormat_SHA1)
	assert.Equal(t, "6f6b544d1a3605ed85b3645784e2773e3564fc25", entry.GitHash().String())

	reader, err := entry.Read(t.Context(), &NopBlobStorage{}, Encoding_Identity)
	require.NoError(t, err)
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, []byte("meow meow\n"), data)
	err = reader.Close()
	require.NoError(t, err)

	reader, err = entry.Read(t.Context(), &NopBlobStorage{}, Encoding_Zstd)
	assert.Nil(t, reader)
	require.ErrorIs(t, err, ErrEncodingNotAcceptable)
}

func TestFileEntryEncoding(t *testing.T) {
	redundantData := bytes.Repeat([]byte("meow"), 50)

	entry := NewFileEntry(redundantData, "meow.txt")
	assert.Equal(t, datasize.ByteSize(len(redundantData)), entry.Size())
	assert.Equal(t, Encoding_Zstd, entry.Encoding())
	assert.Less(t, entry.EncodedSize(), datasize.ByteSize(len(redundantData)))

	reader, err := entry.Read(t.Context(), &NopBlobStorage{}, Encoding_Identity)
	require.NoError(t, err)
	assert.Equal(t, redundantData, readAll(t, reader))

	reader, err = entry.Read(t.Context(), &NopBlobStorage{}, Encoding_Zstd)
	require.NoError(t, err)
	reader, err = zstdDecompress(reader) // decompress
	require.NoError(t, err)
	assert.Equal(t, redundantData, readAll(t, reader))
}

func TestFileEntryExternal(t *testing.T) {
	externalData := make([]byte, 1024)
	_, err := rand.NewChaCha8([32]byte{}).Read(externalData)
	require.NoError(t, err)

	blobs := NewMockBlobStorage()
	entry := NewFileEntry(externalData, "meow.bin")

	err = entry.Store(t.Context(), blobs)
	require.NoError(t, err)
	assert.Equal(t, schema.Type_ExternalFile, entry.Proto().GetType())

	reader, err := entry.Read(t.Context(), blobs, Encoding_Identity)
	require.NoError(t, err)
	assert.Equal(t, externalData, readAll(t, reader))

	err = entry.Store(t.Context(), blobs)
	require.NoError(t, err)
	assert.Equal(t, schema.Type_ExternalFile, entry.Proto().GetType())

	reader, err = entry.Read(t.Context(), blobs, Encoding_Identity)
	require.NoError(t, err) // still readable
	assert.Equal(t, externalData, readAll(t, reader))

	blobs = NewMockBlobStorageWith(2048)
	entry = NewFileEntry(externalData, "meow.bin")

	err = entry.Store(t.Context(), blobs)
	require.NoError(t, err)
	assert.Equal(t, schema.Type_InlineFile, entry.Proto().GetType())
	assert.Empty(t, blobs.data)
}

func TestSymlinkEntry(t *testing.T) {
	entry := NewSymlinkEntry("dir/file")
	assert.Equal(t, Mode_Symlink, entry.Mode())
	assert.Nil(t, entry.AsFile())
	assert.Equal(t, &entry, entry.AsSymlink())

	assert.Equal(t, "dir/file", entry.Target())
}

func TestEqualEntry(t *testing.T) {
	entry1 := NewFileEntryExplicit(
		[]byte("<!DOCTYPE html>"), ContentType("text/html"), GitObjectFormat_SHA1).Entry
	entry2a := NewFileEntryExplicit(
		[]byte("<!DOCTYPE html><body>"), ContentType("text/html"), GitObjectFormat_SHA1).Entry
	entry2b := NewFileEntryExplicit(
		[]byte("<!DOCTYPE htm1>"), ContentType("text/html"), GitObjectFormat_SHA1).Entry
	entry3 := NewFileEntryExplicit(
		[]byte("<!DOCTYPE html>"), ContentType("text/plain"), GitObjectFormat_SHA1).Entry
	entry4 := NewFileEntryExplicit(
		[]byte("<!DOCTYPE html>"), ContentType("text/html"), GitObjectFormat_SHA256).Entry
	entry5 := NewDirEntry()
	assert.True(t, EqualEntry(entry1, entry1))
	assert.False(t, EqualEntry(entry1, entry2a))
	assert.False(t, EqualEntry(entry1, entry2b))
	assert.False(t, EqualEntry(entry1, entry3))
	assert.False(t, EqualEntry(entry1, entry4))
	assert.False(t, EqualEntry(entry1, entry5))

	redundantData1 := bytes.Repeat([]byte("meow"), 50)
	redundantData2 := bytes.Repeat([]byte("meowMEOW"), 25)
	entry6 := NewFileEntryExplicit(
		redundantData1, ContentType("text/plain"), GitObjectFormat_SHA1).Entry
	entry7 := NewFileEntryExplicit(
		redundantData1, ContentType("audio/whatev"), GitObjectFormat_SHA1).Entry
	entry8 := NewFileEntryExplicit(
		redundantData2, ContentType("text/plain"), GitObjectFormat_SHA1).Entry
	assert.True(t, EqualEntry(entry6, entry6))
	assert.False(t, EqualEntry(entry6, entry7))
	assert.False(t, EqualEntry(entry6, entry8))
}
