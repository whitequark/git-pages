package archive

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/storage"
	"github.com/klauspost/compress/zstd"
)

var ErrArchiveFormat = errors.New("unsupported archive format")

// These are git-pages private media types, they do not follow IANA recommendations as
// those do not represent the inner container.
const MediaTypeTar = model.MediaType("application/x-tar")
const MediaTypeTarGzip = model.MediaType("application/x-tar+gzip")
const MediaTypeTarZstd = model.MediaType("application/x-tar+zstd")
const MediaTypeZip = model.MediaType("application/zip")

// MediaTypeForExtension converts a git-pages private media type to archive file extension.
func MediaTypeForExtension(fileName string) (model.MediaType, error) {
	switch {
	case strings.HasSuffix(fileName, "tar"):
		return MediaTypeTar, nil
	case strings.HasSuffix(fileName, "tar.gz"):
		return MediaTypeTarGzip, nil
	case strings.HasSuffix(fileName, "tar.zst"):
		return MediaTypeTarZstd, nil
	case strings.HasSuffix(fileName, "zip"):
		return MediaTypeZip, nil
	default:
		return model.MediaType(""), ErrArchiveFormat
	}
}

// ExtensionForMediaType converts an archive file extension to its git-pages private media type.
func ExtensionForMediaType(mediaType model.MediaType) (string, error) {
	switch mediaType {
	case MediaTypeTar:
		return "tar", nil
	case MediaTypeTarGzip:
		return "tar.gz", nil
	case MediaTypeTarZstd:
		return "tar.zst", nil
	case MediaTypeZip:
		return "zip", nil
	default:
		return "", ErrArchiveFormat
	}
}

// Collect creates an archive that can be used as a back-up of site contents.
func Collect(
	ctx context.Context, contentType model.MediaType, writer io.Writer,
	storage model.BlobStorage, manifest model.Manifest, metadata storage.ManifestMetadata,
) (
	err error,
) {
	switch contentType {
	case MediaTypeTar:
		return CollectTar(ctx, writer, storage, manifest, metadata)

	case MediaTypeTarGzip:
		var gzipWriter *gzip.Writer
		gzipWriter = gzip.NewWriter(writer)
		if err != nil {
			return
		}
		defer gzipWriter.Close()
		return CollectTar(ctx, gzipWriter, storage, manifest, metadata)

	case MediaTypeTarZstd:
		var zstdWriter *zstd.Encoder
		zstdWriter, err = zstd.NewWriter(writer)
		if err != nil {
			return
		}
		defer zstdWriter.Close()
		return CollectTar(ctx, zstdWriter, storage, manifest, metadata)

	case MediaTypeZip:
		return CollectZip(ctx, writer, storage, manifest, metadata)

	default:
		err = fmt.Errorf("%w: %s", ErrArchiveFormat, contentType)
		return
	}
}

// Extract processes an archive into a new manifest.
func Extract(
	ctx context.Context, mediaType model.MediaType, reader io.Reader, writer *model.BlobWriter,
) (
	manifest model.Manifest, err error,
) {
	switch mediaType {
	case MediaTypeTar:
		return ExtractTar(ctx, reader, writer)

	case MediaTypeTarGzip:
		reader, err = gzip.NewReader(reader)
		if err != nil {
			return
		}
		return ExtractTar(ctx, reader, writer)

	case MediaTypeTarZstd:
		reader, err = zstd.NewReader(reader)
		if err != nil {
			return
		}
		return ExtractTar(ctx, reader, writer)

	case MediaTypeZip:
		return ExtractZip(ctx, reader, writer)

	default:
		err = fmt.Errorf("%w: %s", ErrArchiveFormat, mediaType)
		return
	}
}

// Patch combines an existing manifest with an archive.
func Patch(
	ctx context.Context, mediaType model.MediaType, reader io.Reader, writer *model.BlobWriter,
	refManifest model.Manifest,
) (
	manifest model.Manifest, err error,
) {
	switch mediaType {
	case MediaTypeTar:
		return PatchTar(ctx, reader, writer, refManifest)

	case MediaTypeTarGzip:
		reader, err = gzip.NewReader(reader)
		if err != nil {
			return
		}
		return PatchTar(ctx, reader, writer, refManifest)

	case MediaTypeTarZstd:
		reader, err = zstd.NewReader(reader)
		if err != nil {
			return
		}
		return PatchTar(ctx, reader, writer, refManifest)

	default:
		// No MediaTypeZip support as no whiteout marker is defined for this format.
		err = fmt.Errorf("%w: %s", ErrArchiveFormat, mediaType)
		return
	}
}
