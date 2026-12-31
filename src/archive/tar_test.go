package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/url"
	"slices"
	"testing"

	"codeberg.org/git-pages/git-pages/src/ioutil"
	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/git-pages/src/storage"
	"github.com/c2h5oh/datasize"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

type TarMember struct {
	Header tar.Header
	Data   []byte
}

func MakeTar(members []TarMember) []byte {
	buffer := new(bytes.Buffer)
	archive := tar.NewWriter(buffer)
	for _, member := range members {
		header := &member.Header
		header.Size = int64(len(member.Data))
		err := archive.WriteHeader(header)
		if err != nil {
			panic(err)
		}
		_, err = archive.Write(member.Data)
		if err != nil {
			panic(err)
		}
	}
	if err := archive.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

func MakeTarStream(mediaType model.MediaType, members []TarMember) (stream io.Reader) {
	buffer := new(bytes.Buffer)
	var writer io.WriteCloser = ioutil.NopWriteCloser(buffer)
	switch mediaType {
	case MediaTypeTar:
		// nothing
	case MediaTypeTarGzip:
		writer = gzip.NewWriter(writer)
	case MediaTypeTarZstd:
		writer, _ = zstd.NewWriter(writer)
	default:
		panic("unexpected media type")
	}
	_, err := writer.Write(MakeTar(members))
	if err != nil {
		panic(err)
	}
	err = writer.Close()
	if err != nil {
		panic(err)
	}
	return bytes.NewReader(buffer.Bytes())
}

func assertTarRoundtrip(t *testing.T, m1 model.Manifest) {
	blobs := model.NewMockBlobStorageWith(256)
	writer := new(bytes.Buffer)
	err := CollectTar(t.Context(), writer, blobs, m1, storage.ManifestMetadata{})
	require.NoError(t, err, "CollectTar")

	err = m1.Finish(t.Context(), names.IndexProject, testHeadersPolicy)
	require.NoError(t, err, "Finish")

	index := model.NewBlobWriter(blobs, 1*datasize.MB)
	m2, err := ExtractTar(t.Context(), bytes.NewReader(writer.Bytes()), &index)
	require.NoError(t, err, "ExtractTar")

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

func TestTarRoundtrip(t *testing.T) {
	doTestArchiveRoundtrip(t, assertTarRoundtrip)
}

func TestTarExtract(t *testing.T) {
	t.Run("blobRef", func(t *testing.T) {
		blobs := model.NewMockBlobStorageWith(256)
		index := model.NewBlobWriter(blobs, 1*datasize.MB)

		entry1 := model.NewFileEntry([]byte("<!DOCTYPE html>1"), "index1.html")
		index.Index[entry1.GitHash()] = entry1.Entry

		entry2 := model.NewFileEntry([]byte("<!DOCTYPE html>2"), "index2.html")
		// don't insert it

		tarball := MakeTar([]TarMember{
			{
				Header: tar.Header{
					Name:     "index1.html",
					Typeflag: tar.TypeSymlink,
					Linkname: model.BlobReferencePrefix + entry1.GitHash().String(),
				},
			},
			{
				Header: tar.Header{
					Name:     "index2.html",
					Typeflag: tar.TypeSymlink,
					Linkname: model.BlobReferencePrefix + entry2.GitHash().String(),
				},
			},
		})
		m, err := ExtractTar(t.Context(), bytes.NewReader(tarball), &index)
		var unresolvedErr model.UnresolvedRefError
		require.ErrorAs(t, err, &unresolvedErr)
		assert.Equal(t, []model.GitObjectID{entry2.GitHash()}, unresolvedErr.Objects())

		index1 := m.GetEntry("index1.html")
		assert.True(t, index1.IsValid())
		index2 := m.GetEntry("index2.html")
		assert.False(t, index2.IsValid())
	})

	t.Run("hardlink", func(t *testing.T) {
		blobs := model.NewMockBlobStorageWith(256)
		index := model.NewBlobWriter(blobs, 1*datasize.MB)

		tarball := MakeTar([]TarMember{
			{
				Header: tar.Header{
					Name:     "meow1.txt",
					Typeflag: tar.TypeReg,
				},
				Data: []byte("meow"),
			},
			{
				Header: tar.Header{
					Name:     "meow2.txt",
					Typeflag: tar.TypeLink,
					Linkname: "meow1.txt",
				},
			},
		})
		m, err := ExtractTar(t.Context(), bytes.NewReader(tarball), &index)
		require.NoError(t, err, "ExtractTar")

		meow1 := m.GetEntry("meow1.txt")
		assert.True(t, meow1.IsValid())
		assert.Equal(t, model.Mode_File, meow1.Mode())
		assert.Equal(t, meow1, m.GetEntry("meow2.txt"))
	})

	t.Run("hardlinkErr", func(t *testing.T) {
		blobs := model.NewMockBlobStorageWith(256)
		index := model.NewBlobWriter(blobs, 1*datasize.MB)

		tarball := MakeTar([]TarMember{
			{
				Header: tar.Header{
					Name:     "meow1.txt",
					Typeflag: tar.TypeLink,
					Linkname: "missing",
				},
			},
		})
		m, err := ExtractTar(t.Context(), bytes.NewReader(tarball), &index)
		require.NoError(t, err, "ExtractTar")
		assert.Equal(t, []model.Problem{
			{Context: "/meow1.txt", Cause: `tar: invalid hardlink to "missing"`},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("typeErr", func(t *testing.T) {
		blobs := model.NewMockBlobStorageWith(256)
		index := model.NewBlobWriter(blobs, 1*datasize.MB)

		tarball := MakeTar([]TarMember{
			{
				Header: tar.Header{
					Name:     "meow1.txt",
					Typeflag: tar.TypeBlock,
				},
			},
		})
		m, err := ExtractTar(t.Context(), bytes.NewReader(tarball), &index)
		require.NoError(t, err, "ExtractTar")
		assert.Equal(t, []model.Problem{
			{Context: "/meow1.txt", Cause: `tar: unsupported type '4'`},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("longErr", func(t *testing.T) {
		blobs := model.NewMockBlobStorageWith(256)
		index := model.NewBlobWriter(blobs, 1*datasize.KB)

		tarball := MakeTar([]TarMember{
			{
				Header: tar.Header{
					Name:     "meow.txt",
					Typeflag: tar.TypeReg,
				},
				Data: bytes.Repeat([]byte("meow"), 1000),
			},
		})
		_, err := ExtractTar(t.Context(), bytes.NewReader(tarball), &index)
		require.ErrorIs(t, err, model.ErrFileTooLarge)
		require.EqualError(t, err, "tar: meow.txt: file too large: 1024 B budget exceeded")
	})
}

func TestTarPatch(t *testing.T) {
	for _, mediaType := range []model.MediaType{
		MediaTypeTar, // MediaTypeTarGzip, MediaTypeTarZstd,
	} {
		t.Run(mediaType.String(), func(t *testing.T) {
			blobs := model.NewMockBlobStorageWith(256)
			index := model.NewBlobWriter(blobs, 1*datasize.MB)

			m1 := model.NewManifest()
			m1.InsertEntry("a.txt", model.NewFileEntry([]byte("a"), "").Entry)
			m1.InsertEntry("b", model.NewDirEntry())
			m1.InsertEntry("b/c.txt", model.NewFileEntry([]byte("c"), "").Entry)
			m1.InsertEntry("d.txt", model.NewFileEntry([]byte("d"), "").Entry)

			tarball := MakeTarStream(mediaType, []TarMember{
				{ // Rewrite a.txt
					Header: tar.Header{
						Name:     "a.txt",
						Typeflag: tar.TypeReg,
					},
					Data: []byte("AAA"),
				},
				{ // Add to b/
					Header: tar.Header{
						Name:     "b/p.txt",
						Typeflag: tar.TypeReg,
					},
					Data: []byte("PPP"),
				},
				{ // Remove d.txt
					Header: tar.Header{
						Name:     "d.txt",
						Typeflag: tar.TypeChar,
						Devmajor: 0,
						Devminor: 0,
					},
				},
			})
			m2, err := Patch(t.Context(), mediaType, tarball, &index, m1)
			require.NoError(t, err, "PatchTar")

			ea := m2.GetEntry("a.txt")
			assert.True(t, ea.IsValid())
			assert.Equal(t, model.Mode_File, ea.Mode())
			reader, err := ea.AsFile().Read(t.Context(), blobs, model.Encoding_Identity)
			require.NoError(t, err)
			data, err := io.ReadAll(reader)
			reader.Close()
			require.NoError(t, err)
			assert.Equal(t, []byte("AAA"), data)

			ec := m2.GetEntry("b/c.txt")
			assert.True(t, ec.IsValid())

			ep := m2.GetEntry("b/p.txt")
			assert.True(t, ep.IsValid())
			assert.Equal(t, model.Mode_File, ep.Mode())
			reader, err = ep.AsFile().Read(t.Context(), blobs, model.Encoding_Identity)
			require.NoError(t, err)
			data, err = io.ReadAll(reader)
			reader.Close()
			require.NoError(t, err)
			assert.Equal(t, []byte("PPP"), data)

			ed := m2.GetEntry("d.txt")
			assert.False(t, ed.IsValid())
		})
	}
}

func TestTarPatchErasesSource(t *testing.T) {
	blobs := model.NewMockBlobStorageWith(256)
	index := model.NewBlobWriter(blobs, 1*datasize.MB)

	m1 := model.NewManifest()
	repoURL, err := url.Parse("https://example.org")
	require.NoError(t, err)
	commit, err := model.GitObjectIDFromHex("f1b442e07d58acb5f06d6721c473908de84d6af8")
	require.NoError(t, err)
	m1.SetSource(model.Source{
		RepoURL: repoURL,
		Branch:  "main",
		Commit:  commit,
	})

	tarball := MakeTar([]TarMember{})
	m2, err := PatchTar(t.Context(), bytes.NewReader(tarball), &index, m1)
	require.NoError(t, err, "PatchTar")

	assert.Equal(t, model.Source{}, m2.Source())
}
