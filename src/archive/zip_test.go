package archive

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"testing"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/git-pages/src/storage"
	"github.com/c2h5oh/datasize"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

type ZipMember struct {
	Name string
	Mode fs.FileMode
	Data []byte
}

func MakeZip(members []ZipMember) []byte {
	buffer := new(bytes.Buffer)
	archive := zip.NewWriter(buffer)
	for _, member := range members {
		header := &zip.FileHeader{Name: member.Name}
		header.SetMode(member.Mode)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			panic(err)
		}
		_, err = writer.Write(member.Data)
		if err != nil {
			panic(err)
		}
	}
	if err := archive.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

func assertZipRoundtrip(t *testing.T, m1 model.Manifest) {
	blobs := model.NewMockBlobStorageWith(256)
	writer := new(bytes.Buffer)
	err := CollectZip(t.Context(), writer, blobs, m1, storage.ManifestMetadata{})
	require.NoError(t, err, "CollectZip")

	err = m1.Finish(t.Context(), names.IndexProject, testHeadersPolicy)
	require.NoError(t, err, "Finish")

	index := model.NewBlobWriter(blobs, 1*datasize.MB)
	m2, err := ExtractZip(t.Context(), bytes.NewReader(writer.Bytes()), &index)
	require.NoError(t, err, "ExtractZip")

	err = m2.Finish(t.Context(), names.IndexProject, testHeadersPolicy)
	require.NoError(t, err, "Finish")

	if assert.Equal(t, string(m1.EncodeJSON()), string(m2.EncodeJSON())) {
		m1b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m1.Proto())
		require.NoError(t, err, "Marshal(m1b)")
		m2b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m2.Proto())
		require.NoError(t, err, "Marshal(m2b)")
		assert.Equal(t, m1b, m2b)
	}
}

func TestZipRoundtrip(t *testing.T) {
	doTestArchiveRoundtrip(t, assertZipRoundtrip)
}

func TestZipExtract(t *testing.T) {
	t.Run("blobRef", func(t *testing.T) {
		blobs := model.NewMockBlobStorageWith(256)
		index := model.NewBlobWriter(blobs, 1*datasize.MB)

		entry1 := model.NewFileEntry([]byte("<!DOCTYPE html>1"), "index1.html")
		index.Index[entry1.GitHash()] = entry1.Entry

		entry2 := model.NewFileEntry([]byte("<!DOCTYPE html>2"), "index2.html")
		// don't insert it

		tarball := MakeZip([]ZipMember{
			{
				Name: "index1.html",
				Mode: fs.ModeSymlink,
				Data: []byte(model.BlobReferencePrefix + entry1.GitHash().String()),
			},
			{
				Name: "index2.html",
				Mode: fs.ModeSymlink,
				Data: []byte(model.BlobReferencePrefix + entry2.GitHash().String()),
			},
		})
		m, err := ExtractZip(t.Context(), bytes.NewReader(tarball), &index)
		var unresolvedErr model.UnresolvedRefError
		require.ErrorAs(t, err, &unresolvedErr)
		assert.Equal(t, []model.GitObjectID{entry2.GitHash()}, unresolvedErr.Objects())

		index1 := m.GetEntry("index1.html")
		assert.True(t, index1.IsValid())
		index2 := m.GetEntry("index2.html")
		assert.False(t, index2.IsValid())
	})
}
