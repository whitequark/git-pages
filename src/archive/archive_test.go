package archive

import (
	"bytes"
	"testing"
	"time"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/storage"
	"github.com/c2h5oh/datasize"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDispatch(t *testing.T) {
	for _, mediaType := range []model.MediaType{
		MediaTypeTar, MediaTypeTarGzip, MediaTypeTarZstd, MediaTypeZip,
	} {
		t.Run(mediaType.String(), func(t *testing.T) {
			blobs := model.NewMockBlobStorageWith(256)

			m1 := model.NewManifest()
			m1.InsertEntry("index.html",
				model.NewFileEntry([]byte("<!DOCTYPE html>"), "index.html").Entry)
			m1.InsertEntry("foo",
				model.NewDirEntry())
			m1.InsertEntry("foo/bar.txt",
				model.NewFileEntry([]byte("meow"), "bar.txt").Entry)

			writer := new(bytes.Buffer)
			err := Collect(t.Context(), mediaType,
				writer, blobs, m1, storage.ManifestMetadata{LastModified: time.Now()})
			require.NoError(t, err)

			reader := bytes.NewReader(writer.Bytes())
			blobWriter := model.NewBlobWriter(blobs, 1*datasize.MB)
			m2, err := Extract(t.Context(), mediaType,
				reader, &blobWriter)
			require.NoError(t, err)

			assert.True(t, model.EqualManifest(m1, m2))
		})
	}
}

func TestDispatchError(t *testing.T) {
	blobs := model.NewMockBlobStorageWith(256)

	writer := new(bytes.Buffer)
	err := Collect(t.Context(), model.MediaType("text/plain"),
		writer, blobs, model.NewManifest(), storage.ManifestMetadata{})
	require.ErrorIs(t, err, ErrArchiveFormat)

	reader := bytes.NewReader(writer.Bytes())
	blobWriter := model.NewBlobWriter(blobs, 1*datasize.MB)
	_, err = Extract(t.Context(), model.MediaType("text/plain"),
		reader, &blobWriter)
	require.ErrorIs(t, err, ErrArchiveFormat)
}

func TestDispatchExtension(t *testing.T) {
	for _, mt := range []model.MediaType{
		MediaTypeTar, MediaTypeTarGzip, MediaTypeTarZstd, MediaTypeZip,
	} {
		ext, err := ExtensionForMediaType(mt)
		require.NoError(t, err)
		mt2, err := MediaTypeForExtension("file." + ext)
		require.NoError(t, err)
		assert.Equal(t, mt, mt2)
	}

	_, err := ExtensionForMediaType(model.MediaType("text/plain"))
	require.ErrorIs(t, err, ErrArchiveFormat)
	_, err = MediaTypeForExtension("file.txt")
	require.ErrorIs(t, err, ErrArchiveFormat)
}
