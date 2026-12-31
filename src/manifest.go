package git_pages

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/git-pages/src/storage"
	"github.com/c2h5oh/datasize"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/protobuf/proto"
)

var (
	siteCompressionSpaceSaving = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "git_pages_site_compression_space_saving",
		Help:    "Reduction in site size after compression relative to the uncompressed size",
		Buckets: []float64{.01, .025, .05, .1, .25, .5, .75, 1, 1.25, 1.5, 1.75, 2, 2.5, 5, 10},

		NativeHistogramBucketFactor:     1.1,
		NativeHistogramMaxBucketNumber:  100,
		NativeHistogramMinResetDuration: 10 * time.Minute,
	})
)

func init() {
	// FIXME unused
	siteCompressionSpaceSaving.Desc()
}

func EncodeManifest(manifest *Manifest) (data []byte) {
	if manifest.ExpiresAt != nil && manifest.ExpiresAt.AsTime().IsZero() {
		panic("invalid expires_at value") // ambiguous and shouldn't happen
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(manifest)
	if err != nil {
		panic(err)
	}
	return
}

func DecodeManifest(data []byte) (manifest *Manifest, err error) {
	manifest = &Manifest{}
	err = proto.Unmarshal(data, manifest)
	return
}

var ErrNotRegularFile = errors.New("not a regular file")

func GetEntryContents(ctx context.Context, entry *Entry) (data []byte, err error) {
	switch entry.GetType() {
	case Type_InlineFile:
		data = entry.GetData()
	case Type_ExternalFile:
		blobName, err := names.ParseBlob(string(entry.Data))
		if err != nil {
			return nil, err
		}
		reader, _, err := backend.GetBlob(ctx, blobName)
		if err != nil {
			return nil, err
		}
		data, err = io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
	default:
		return nil, ErrNotRegularFile
	}

	switch entry.GetEncoding() {
	case Encoding_Identity:
	case Encoding_Zstd:
		data, err = zstdDecoder.DecodeAll(data, []byte{})
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unexpected transform")
	}

	return
}

var ErrSiteTooLarge = model.ErrSiteTooLarge
var ErrManifestTooLarge = storage.ErrManifestTooLarge

// Limits the number of concurrent uploads, globally across the entire git-pages process.
// As created, there is no limit, but reinitializing the semaphore with a bounded channel
// limits the concurrency to the channel size. Note that the default *configuration* does
// limit the number of uploads.
var putBlobSemaphore = make(chan struct{})

// Uploads inline file data over certain size to the storage backend. Returns a copy of
// the manifest updated to refer to an external content-addressable store.
func StoreManifest(
	ctx context.Context, site names.Site, manifest *Manifest, opts ModifyManifestOptions,
) (*Manifest, error) {
	span, ctx := ObserveFunction(ctx, "StoreManifest", "manifest.name", site)
	defer span.Finish()

	extManifest := &Manifest{}
	proto.Merge(extManifest, manifest)

	// Replace inline files over certain size with references to external data.
	extManifest.Contents = make(map[string]*Entry)
	for name, entry := range manifest.Contents {
		cannotBeInlined := entry.GetType() == Type_InlineFile &&
			entry.GetEncodedSize() > uint64(config.Limits.MaxInlineFileSize.Bytes())
		if cannotBeInlined {
			extManifest.Contents[name] = &Entry{
				Type:         Type_ExternalFile.Enum(),
				OriginalSize: entry.OriginalSize,
				EncodedSize:  entry.EncodedSize,
				Data:         []byte(names.HashBlobData(entry.Data).String()),
				Encoding:     entry.Encoding,
				ContentType:  entry.ContentType,
				GitHash:      entry.GitHash,
			}
		} else {
			extManifest.Contents[name] = entry
		}
	}

	// Compute the total and deduplicated storage size.
	totalSize := uint64(0)
	blobSizes := map[string]uint64{}
	for _, entry := range extManifest.Contents {
		totalSize += entry.GetOriginalSize()
		if entry.GetType() == Type_ExternalFile {
			blobSizes[string(entry.Data)] = entry.GetEncodedSize()
		}
	}
	if uint64(totalSize) > config.Limits.MaxSiteSize.Bytes() {
		return nil, fmt.Errorf("%w: contents size %s exceeds %s limit",
			ErrSiteTooLarge,
			datasize.ByteSize(totalSize).HR(),
			config.Limits.MaxSiteSize.HR(),
		)
	}
	extManifest.StoredSize = new(uint64(0))
	for _, blobSize := range blobSizes {
		*extManifest.StoredSize += blobSize
	}

	// Upload the resulting manifest and the blob it references.
	extManifestData := EncodeManifest(extManifest)
	if uint64(len(extManifestData)) > config.Limits.MaxManifestSize.Bytes() {
		return nil, fmt.Errorf("%w: manifest size %s exceeds %s limit",
			ErrManifestTooLarge,
			datasize.ByteSize(len(extManifestData)).HR(),
			config.Limits.MaxManifestSize,
		)
	}

	if err := backend.StageManifest(ctx, extManifest); err != nil {
		return nil, fmt.Errorf("stage manifest: %w", err)
	}

	wg := sync.WaitGroup{}
	ch := make(chan error, len(extManifest.Contents))
	for name, entry := range extManifest.Contents {
		// Upload external entries (those that were decided as ineligible for being stored inline).
		// If the entry in the original manifest is already an external reference, there's no need
		// to externalize it (and no way for us to do so, since the entry only contains the blob name).
		if entry.GetType() == Type_ExternalFile && manifest.Contents[name].GetType() == Type_InlineFile {
			putBlobSemaphore <- struct{}{} // acquire (and maybe block)
			wg.Go(func() {
				defer func() { <-putBlobSemaphore }() // release
				blobName, _ := names.ParseBlob(string(entry.Data))
				err := backend.PutBlob(ctx, blobName, manifest.Contents[name].Data)
				if err != nil {
					ch <- fmt.Errorf("put blob %s: %w", name, err)
				}
			})
		}
	}
	wg.Wait()
	close(ch)
	for err := range ch {
		return nil, err // currently ignores all but 1st error
	}

	if err := backend.CommitManifest(ctx, site, extManifest, opts); err != nil {
		if errors.Is(err, ErrDomainFrozen) {
			return nil, err
		} else {
			return nil, fmt.Errorf("commit manifest: %w", err)
		}
	}

	return extManifest, nil
}
