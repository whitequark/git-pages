package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/storage"
	"github.com/klauspost/compress/zstd"
)

// The zstd package recommends reusing a compressor to avoid reallocation of buffers; this will
// however serialize every use of zstdZipCompressor.
var zstdZipCompressor = zstd.ZipCompressor()

// CollectZip creates a zip archive that can be used as a back-up of site contents.
func CollectZip(
	ctx context.Context, writer io.Writer, storage model.BlobStorage,
	manifest model.Manifest, metadata storage.ManifestMetadata,
) (
	err error,
) {
	archive := zip.NewWriter(writer)
	archive.SetComment(manifest.Comment())

	// Support Zstandard-compressed files inside zip archives.
	archive.RegisterCompressor(zstd.ZipMethodWinZip, zstdZipCompressor)

	// Include special files like `_redirects`.
	for path, entry := range manifest.IterEntries(model.IterEntries_Internal) {
		if path == "" {
			continue
		}

		header := &zip.FileHeader{
			Name:     path,
			Modified: metadata.LastModified,
		}
		switch entry.Mode() {
		case model.Mode_Dir:
			header.Name += "/"
			_, err = archive.CreateHeader(header)
			if err != nil {
				return
			}

		case model.Mode_File:
			header.Method = zstd.ZipMethodWinZip
			writer, err = archive.CreateHeader(header)
			if err != nil {
				return
			}

			var reader io.ReadCloser
			reader, err = entry.AsFile().Read(ctx, storage, model.Encoding_Identity)
			if err != nil {
				err = fmt.Errorf("blob: %w", err)
				return
			}
			_, err = io.Copy(writer, reader)
			reader.Close() // close even if an error happened
			if err != nil {
				err = fmt.Errorf("blob: %w", err)
				return
			}

		case model.Mode_Symlink:
			header.SetMode(os.ModeSymlink)
			writer, err = archive.CreateHeader(header)
			if err != nil {
				return
			}

			_, err = fmt.Fprintf(writer, "%s", entry.AsSymlink().Target())
			if err != nil {
				return
			}
		}
	}

	err = archive.Close()
	return
}

// The zstd package recommends reusing a compressor to avoid reallocation of buffers; this will
// however serialize every use of zstdZipDecompressor.
var zstdZipDecompressor = zstd.ZipDecompressor()

// ExtractZip processes a zip archive into a new manifest.
func ExtractZip(
	ctx context.Context, reader io.Reader, writer *model.BlobWriter,
) (
	manifest model.Manifest, err error,
) {
	manifest = model.NewManifest()
	rootNode := model.RootFSNode()

	var data []byte
	data, err = io.ReadAll(writer.LimitReader(reader))
	if err != nil {
		return
	}

	var archive *zip.Reader
	archive, err = zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return
	}

	// Support Zstandard-compressed files inside zip archives.
	archive.RegisterDecompressor(zstd.ZipMethodWinZip, zstdZipDecompressor)
	archive.RegisterDecompressor(zstd.ZipMethodPKWare, zstdZipDecompressor)

	if archive.Comment != "" {
		manifest.SetComment(archive.Comment)
	}

	for _, file := range archive.File {
		filePath := cleanArchivePath(file.Name)
		fileSegments := model.PathSegments(filePath)

		var entry model.Entry
		if file.Mode()&os.ModeDir != 0 {
			rootNode.MakeDirs(fileSegments...)
			continue
		} else { // file
			var fileReader io.ReadCloser
			fileReader, err = file.Open()
			if err != nil {
				err = fmt.Errorf("zip: %s: %w", file.Name, err)
				return
			}

			var fileData []byte
			fileData, err = io.ReadAll(writer.LimitReader(fileReader))
			fileReader.Close()
			if err != nil {
				err = fmt.Errorf("zip: %s: %w", file.Name, err)
				return
			}

			if file.Mode()&os.ModeSymlink != 0 {
				target := string(fileData)
				var isBlobRef bool
				if isBlobRef, entry = writer.Find(target); isBlobRef {
					if !entry.IsValid() {
						continue // missing blob
					}
				} else {
					entry = model.NewSymlinkEntry(target).Entry
				}
			} else {
				entry = model.NewFileEntry(fileData, filePath).Entry
				if err = writer.Store(ctx, entry); err != nil {
					err = fmt.Errorf("blob: %w", err)
					return
				}
			}
		}
		rootNode.Insert(entry, fileSegments...)
	}

	rootNode.Export(manifest)
	err = writer.Finish(ctx)
	return
}
