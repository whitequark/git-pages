package archive

import (
	"archive/tar"
	"context"
	"fmt"
	"io"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/storage"
)

func appendTar(archive *tar.Writer, header *tar.Header, data []byte) (err error) {
	header.Size = int64(len(data))
	err = archive.WriteHeader(header)
	if err != nil {
		return fmt.Errorf("tar: %w", err)
	}
	_, err = archive.Write(data)
	if err != nil {
		return fmt.Errorf("tar: %w", err)
	}
	return
}

// CollectTar creates a tar archive that can be used as a back-up of site contents.
func CollectTar(
	ctx context.Context, writer io.Writer, storage model.BlobStorage,
	manifest model.Manifest, metadata storage.ManifestMetadata,
) (
	err error,
) {
	archive := tar.NewWriter(writer)

	if comment := manifest.Comment(); comment != "" {
		header := &tar.Header{
			Typeflag: tar.TypeXGlobalHeader,
			PAXRecords: map[string]string{
				"comment": comment,
			},
		}
		if err = appendTar(archive, header, []byte{}); err != nil {
			return
		}
	}

	// Include special files like `_redirects`.
	for path, entry := range manifest.IterEntries(model.IterEntries_Internal) {
		if path == "" {
			continue
		}

		header := &tar.Header{
			Name:    path,
			ModTime: metadata.LastModified,
		}
		switch entry.Mode() {
		case model.Mode_Dir:
			header.Typeflag = tar.TypeDir
			header.Mode = 0755
			if err = appendTar(archive, header, []byte{}); err != nil {
				return
			}

		case model.Mode_File:
			var reader io.ReadCloser
			var data []byte

			reader, err = entry.AsFile().Read(ctx, storage, model.Encoding_Identity)
			if err != nil {
				err = fmt.Errorf("blob: %w", err)
				return
			}
			data, err = io.ReadAll(reader)
			reader.Close() // close even if an error happened
			if err != nil {
				err = fmt.Errorf("blob: %w", err)
				return
			}

			header.Typeflag = tar.TypeReg
			header.Mode = 0644
			if err = appendTar(archive, header, data); err != nil {
				return
			}

		case model.Mode_Symlink:
			header.Typeflag = tar.TypeSymlink
			header.Mode = 0644
			header.Linkname = entry.AsSymlink().Target()
			if err = appendTar(archive, header, []byte{}); err != nil {
				return
			}

		default:
			panic("unexpected model.Mode")
		}
	}

	err = archive.Close()
	return
}

func processTar(
	ctx context.Context, reader io.Reader, writer *model.BlobWriter, manifest model.Manifest,
) (
	err error,
) {
	var rootNode *model.FSNode
	rootNode, err = model.ImportFSNode(manifest, model.IterEntries_External)
	if err != nil {
		return
	}
	manifest.ClearEntries()

	archive := tar.NewReader(writer.LimitReader(reader))
	hardLinks := map[string]model.Entry{}
	for {
		var header *tar.Header
		header, err = archive.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			return
		}

		filePath := cleanArchivePath(header.Name)
		fileSegments := model.PathSegments(filePath)

		var entry model.Entry
		switch header.Typeflag {
		case tar.TypeXGlobalHeader:
			// `git-archive <commit-ish>` puts the commit hash in the `comment` field, but we don't
			// know where the archive comes from or what information it really contains, so put
			// it as a comment and not source metadata.
			if comment, found := header.PAXRecords["comment"]; found {
				manifest.SetComment(comment)
			}
			continue

		case tar.TypeDir:
			rootNode.MakeDirs(fileSegments...)
			continue

		case tar.TypeReg:
			var data []byte
			if data, err = io.ReadAll(writer.LimitReader(archive)); err != nil {
				err = fmt.Errorf("tar: %s: %w", header.Name, err)
				return
			}

			entry = model.NewFileEntry(data, filePath).Entry
			hardLinks[header.Name] = entry

			if err = writer.Store(ctx, entry); err != nil {
				err = fmt.Errorf("blob: %w", err)
				return
			}

		case tar.TypeSymlink:
			var isBlobRef bool
			if isBlobRef, entry = writer.Find(header.Linkname); isBlobRef {
				if !entry.IsValid() {
					continue // missing blob
				}
			} else {
				entry = model.NewSymlinkEntry(header.Linkname).Entry
			}

		case tar.TypeLink:
			var found bool
			if entry, found = hardLinks[header.Linkname]; !found {
				manifest.AddFileProblem(filePath, "tar: invalid hardlink to %q", header.Linkname)
				continue
			}

		case tar.TypeChar:
			if header.Devmajor == 0 && header.Devminor == 0 { // chr 0,0 is whiteout marker
				rootNode.Remove(fileSegments...)
				continue
			} else {
				manifest.AddFileProblem(header.Name,
					"tar: unsupported chardev %d,%d", header.Devmajor, header.Devminor)
				continue
			}

		default:
			manifest.AddFileProblem(filePath, "tar: unsupported type '%c'", header.Typeflag)
			continue
		}
		rootNode.Insert(entry, fileSegments...)
	}

	rootNode.Export(manifest)
	err = writer.Finish(ctx)
	return
}

// ExtractTar processes a tar archive into a new manifest.
func ExtractTar(
	ctx context.Context, reader io.Reader, writer *model.BlobWriter,
) (
	manifest model.Manifest, err error,
) {
	manifest = model.NewManifest()
	err = processTar(ctx, reader, writer, manifest)
	return
}

// PatchTar combines an existing manifest with a tar archive.
func PatchTar(
	ctx context.Context, reader io.Reader, writer *model.BlobWriter, refManifest model.Manifest,
) (
	manifest model.Manifest, err error,
) {
	manifest = model.CopyManifest(refManifest.MustValid())
	manifest.SetSource(model.Source{}) // no provenance anymore
	err = processTar(ctx, reader, writer, manifest)
	return
}
