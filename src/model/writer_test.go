package model

import (
	"bytes"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/c2h5oh/datasize"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockCloser struct {
	io.Reader
	closed bool
}

func (mc *mockCloser) Close() error {
	mc.closed = true
	return nil
}

func TestBlobWriterObserveReader(t *testing.T) {
	bw := NewBlobWriter(NopBlobStorage{}, 1*datasize.MB)

	reader0 := mockCloser{bytes.NewReader([]byte("abcdefg")), false}
	reader1 := bw.ObserveReader(&reader0)

	buf := make([]byte, 3)
	n, err := reader1.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Equal(t, []byte("abc"), buf)
	assert.Equal(t, 3*datasize.B, bw.TransferBytes)

	buf = make([]byte, 4)
	n, err = reader1.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	assert.Equal(t, []byte("defg"), buf)
	assert.Equal(t, 7*datasize.B, bw.TransferBytes)

	reader1.Close()
	assert.True(t, reader0.closed)
}

func TestBlobWriterLimitReader(t *testing.T) {
	bw := NewBlobWriter(NewMockBlobStorage(), 10*datasize.B)

	reader0 := bytes.NewReader([]byte("abcdefghijkl"))
	reader1 := bw.LimitReader(reader0)
	assert.Equal(t, 10*datasize.B, bw.Budget())

	buf := make([]byte, 6)
	n, err := reader1.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, 6, n)

	err = bw.Store(t.Context(), NewFileEntry(buf[:n], "x.bin").Entry)
	require.NoError(t, err)
	assert.Equal(t, 4*datasize.B, bw.Budget())

	buf = make([]byte, 6)
	n, err = reader1.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, 4, n)

	err = bw.Store(t.Context(), NewFileEntry(buf[:n], "x.bin").Entry)
	require.NoError(t, err)
	assert.Equal(t, 0*datasize.B, bw.Budget())

	n, err = reader1.Read(buf)
	require.ErrorIs(t, err, ErrFileTooLarge)
	require.EqualError(t, err, "file too large: 10 B budget exceeded")
	assert.Equal(t, 0, n)
}

func TestBlobWriterStore(t *testing.T) {
	blobs := NewMockBlobStorage()

	rng := rand.NewChaCha8([32]byte{})
	data1 := make([]byte, 128)
	rng.Read(data1)
	data2 := make([]byte, 128)
	rng.Read(data2)
	data3 := []byte("A")

	bw := NewBlobWriter(blobs, 256*datasize.B)
	assert.Equal(t, 256*datasize.B, bw.MaxStoredBytes)
	assert.Equal(t, 0*datasize.B, bw.StoredBytes)

	entry := NewDirEntry()
	err := bw.Store(t.Context(), entry)
	require.NoError(t, err)

	entry = NewFileEntry(data1, "data1a.bin").Entry
	err = bw.Store(t.Context(), entry)
	require.NoError(t, err)
	assert.Equal(t, 128*datasize.B, bw.StoredBytes)

	entry = NewFileEntry(data1, "data1b.bin").Entry // same data
	err = bw.Store(t.Context(), entry)
	require.NoError(t, err)
	assert.Equal(t, 128*datasize.B, bw.StoredBytes)

	entry = NewFileEntry(data2, "data2.bin").Entry // new data
	err = bw.Store(t.Context(), entry)
	require.NoError(t, err)
	assert.Equal(t, 256*datasize.B, bw.StoredBytes)

	entry = NewFileEntry(data3, "data3.bin").Entry // too much data
	err = bw.Store(t.Context(), entry)
	require.ErrorIs(t, err, ErrSiteTooLarge)
}

func TestBlobWriterFind(t *testing.T) {
	m := NewManifest()

	indexEntry := NewFileEntryExplicit(
		[]byte("<!DOCTYPE html>"), ContentType("text/html"), GitObjectFormat_SHA1).Entry
	m.InsertEntry("index.html", indexEntry)

	barEntry := NewFileEntryExplicit(
		[]byte("huge"), ContentType("text/plain"), GitObjectFormat_SHA1).Entry
	m.InsertEntry("foo", NewDirEntry())
	m.InsertEntry("foo/bar.txt", barEntry)

	bw := NewBlobWriter(NopBlobStorage{}, 1*datasize.MB)
	bw.IndexManifest(m)
	assert.Equal(t, datasize.ByteSize(0), bw.RecycledBytes)
	assert.Len(t, bw.Index, 2)
	assert.Empty(t, bw.Missing)

	isBlobRef, entry := bw.Find("/git/blobs/763b0739be64c36e62e7aa7d60efa355a4566af7")
	assert.True(t, isBlobRef)
	assert.Equal(t, entry, indexEntry)
	assert.Equal(t, indexEntry.AsFile().Size(), bw.RecycledBytes)
	assert.Empty(t, bw.Missing)
	require.NoError(t, bw.Finish(t.Context()))

	isBlobRef, entry = bw.Find("/git/blobs/763b0739be64c36e62e7aa7d60efa355a4566af7qqq")
	assert.False(t, isBlobRef)
	assert.False(t, entry.IsValid())
	assert.Equal(t, indexEntry.AsFile().Size(), bw.RecycledBytes)
	assert.Empty(t, bw.Missing)

	isBlobRef, entry = bw.Find("/git/blobs/29db673021382bcbe7824da181d52d2836b926ca")
	assert.True(t, isBlobRef)
	assert.False(t, entry.IsValid())
	assert.Equal(t, indexEntry.AsFile().Size(), bw.RecycledBytes)
	assert.Equal(t, map[GitObjectID]unit{
		must(GitObjectIDFromHex("29db673021382bcbe7824da181d52d2836b926ca")): unit{},
	}, bw.Missing)

	isBlobRef, entry = bw.Find("/git/blobs/df968c33850d9e206e7510324f67a7b391216d8e")
	assert.True(t, isBlobRef)
	assert.Equal(t, entry, barEntry)
	assert.Equal(t, indexEntry.AsFile().Size()+barEntry.AsFile().Size(), bw.RecycledBytes)
	assert.Equal(t, map[GitObjectID]unit{
		must(GitObjectIDFromHex("29db673021382bcbe7824da181d52d2836b926ca")): unit{},
	}, bw.Missing)

	err := bw.Finish(t.Context())
	require.EqualError(t, err, "1 unresolved blob references")
	var refErr UnresolvedRefError
	require.ErrorAs(t, err, &refErr)
	assert.Equal(t, UnresolvedRefError{
		[]GitObjectID{must(GitObjectIDFromHex("29db673021382bcbe7824da181d52d2836b926ca"))},
	}, refErr)
}
