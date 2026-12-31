package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"codeberg.org/git-pages/git-pages/src/ioutil"
	"codeberg.org/git-pages/git-pages/src/logc"
	"github.com/c2h5oh/datasize"
)

const BlobReferencePrefix = "/git/blobs/"

var ErrSiteTooLarge = errors.New("site too large")
var ErrFileTooLarge = errors.New("file too large")

// ObservedReader wraps a reader and keeps track of the total amount read from it.
type observedReader struct {
	io.ReadCloser
	total *datasize.ByteSize
}

func (r *observedReader) Read(dest []byte) (count int, err error) {
	count, err = r.ReadCloser.Read(dest)
	*r.total += datasize.ByteSize(count)
	return
}

// UnresolvedRefError reports the object IDs of the blobs that need to be uploaded.
type UnresolvedRefError struct {
	missing []GitObjectID
}

// Error returns "NNN unresolved blob references".
func (err UnresolvedRefError) Error() string {
	return fmt.Sprintf("%d unresolved blob references", len(err.missing))
}

// Objects returns the missing object IDs.
func (err UnresolvedRefError) Objects() []GitObjectID {
	return err.missing
}

// BlobWriter handles blob reuse and deduplication, limits site size, and collects statistics.
//
// Note that the statistics collected by BlobWriter differs from the statistics contained within
// a manifest: the former relates to the _upload session_ and the latter relates to the manifest
// contents as a whole. These are not the same during partial updates.
type BlobWriter struct {
	noCopy noCopy

	storage BlobStorage

	// Index of existing blobs that can be reused.
	Index map[GitObjectID]Entry
	// List of missing blobs that must be uploaded.
	Missing map[GitObjectID]unit

	// Statistic: Total size of data read from the network.
	TransferBytes datasize.ByteSize
	// Statistic: Size of data saved by reusing blobs.
	RecycledBytes datasize.ByteSize
	// Statistic: Size of data placed in the blob storage (new and reused).
	StoredBytes datasize.ByteSize

	// Limit on size of data placed in the blob storage.
	MaxStoredBytes datasize.ByteSize
}

// NewBlobWriter creates a blob index from a manifest.
func NewBlobWriter(storage BlobStorage, maxStoredBytes datasize.ByteSize) BlobWriter {
	return BlobWriter{
		storage:        storage,
		Index:          map[GitObjectID]Entry{},
		Missing:        map[GitObjectID]unit{},
		TransferBytes:  datasize.ByteSize(0),
		RecycledBytes:  datasize.ByteSize(0),
		StoredBytes:    datasize.ByteSize(0),
		MaxStoredBytes: maxStoredBytes,
	}
}

// IndexManifest prepares blobs referenced in manifest for reuse.
func (bw *BlobWriter) IndexManifest(manifest Manifest) {
	bw.Index = manifest.IndexByGitHash()
}

// ObserveReader returns a reader that accumulates total data read in TransferBytes.
// This method is used to generate accurate statistics. Use it to wrap the HTTP request body.
func (bw *BlobWriter) ObserveReader(reader io.ReadCloser) io.ReadCloser {
	return &observedReader{reader, &bw.TransferBytes}
}

// LimitReader returns a reader that will read no more than [Budget] bytes. This method is used
// to prevent memory exhaustion. Use it to wrap each archive member and the archive as a whole
// (in other words: whenever the amount of data being read can expand beyond container size).
func (bw *BlobWriter) LimitReader(reader io.Reader) io.Reader {
	return ioutil.ReadAtMost(reader, bw.Budget().Bytes(),
		fmt.Errorf("%w: %s budget exceeded", ErrFileTooLarge, bw.Budget().HR()))
}

// Budget returns MaxStoredBytes - StoredBytes.
func (bw *BlobWriter) Budget() datasize.ByteSize {
	return bw.MaxStoredBytes - bw.StoredBytes
}

// Store stores entry in the blob storage if the total stored size is below MaxStoredSize,
// or returns [storage.ErrSiteTooLarge] otherwise. Does nothing for non-file entries.
func (bw *BlobWriter) Store(ctx context.Context, entry Entry) error {
	file := entry.AsFile()
	if file == nil {
		return nil
	}
	if bw.StoredBytes+file.EncodedSize() > bw.MaxStoredBytes {
		return ErrSiteTooLarge
	} else {
		gitHash := file.GitHash()
		if _, found := bw.Index[gitHash]; !found {
			bw.Index[gitHash] = entry
			bw.StoredBytes += file.EncodedSize()
		}
		return file.Store(ctx, bw.storage)
	}
}

// Find determines whether the symlink target is a blob reference (a path in a reserved namespace,
// "/git/blobs/<hash>") and, if it is a blob reference that is included in the index, it returns
// the corresponding entry.
func (bw *BlobWriter) Find(target string) (isBlobRef bool, entry Entry) {
	if hash, found := strings.CutPrefix(target, BlobReferencePrefix); found {
		if objectID, _ := GitObjectIDFromHex(hash); objectID.IsValid() {
			if entry, found := bw.Index[objectID]; found {
				bw.RecycledBytes += entry.AsFile().Size()
				return true, entry
			} else {
				bw.Missing[objectID] = unit{}
			}
			return true, Entry{}
		}
	}
	return false, Entry{}
}

// Finish returns any blob references that weren't included in the index as an [UnresolvedRefError],
// or nil if there weren't any.
func (bw *BlobWriter) Finish(ctx context.Context) error {
	if len(bw.Missing) > 0 {
		return UnresolvedRefError{slices.Collect(maps.Keys(bw.Missing))}
	}

	logc.Printf(ctx,
		"reuse: %s transferred, %s recycled, %s stored\n",
		bw.TransferBytes.HR(),
		bw.RecycledBytes.HR(),
		bw.StoredBytes.HR(),
	)
	return nil
}
