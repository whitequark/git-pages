package storage

import (
	"context"
	"errors"
	"io"
	"iter"
	"time"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	"github.com/c2h5oh/datasize"
)

var ErrObjectNotFound = errors.New("object not found")
var ErrManifestTooLarge = errors.New("manifest too large")
var ErrBlobMustInline = model.ErrBlobMustInline

type BlobMetadata = model.BlobMetadata

type GetManifestOptions struct {
	// If true and the manifest is past the cache `MaxAge`, `GetManifest` blocks and returns
	// a fresh object instead of revalidating in background and returning a stale object.
	BypassCache bool
}

type ManifestMetadata struct {
	Name         names.Site
	Size         datasize.ByteSize
	LastModified time.Time
	ETag         string
}

type ModifyManifestOptions struct {
	// If non-zero, the request will only succeed if the manifest hasn't been changed since
	// the given time. Whether this is racy or not is can be determined via `HasAtomicCAS()`.
	IfUnmodifiedSince time.Time
	// If non-empty, the request will only succeed if the manifest hasn't changed from
	// the state corresponding to the ETag. Whether this is racy or not is can be determined
	// via `HasAtomicCAS()`.
	IfMatch string
}

type DataStorage interface {
	// GetBlob retrieves a blob and its metadata. The reader must be closed when done.
	// This method is provided for compatibility with [model.BlobStorage].
	GetBlob(ctx context.Context, name names.Blob) (
		reader io.ReadSeekCloser, metadata BlobMetadata, err error,
	)

	// PutBlob stores a blob. If the blob with this name already exists, does nothing;
	// blobs are content-addressed. Returns [model.ErrBlobMustInline] for blobs below a lower size
	// limit determined by policy.
	PutBlob(ctx context.Context, name names.Blob, data []byte) error

	// DeleteBlob unconditionally deletes a blob. This can make existing manifests unusable.
	DeleteBlob(ctx context.Context, name names.Blob) error

	// EnumerateBlobs returns an iterator yielding all blobs present at time of call.
	// It is unspecified whether blobs added during iteration are included in the results.
	EnumerateBlobs(ctx context.Context) iter.Seq2[BlobMetadata, error]

	// HasAtomicCAS reports whether a compare-and-swap operation on a manifest is truly race-free,
	// or only best-effort atomic with a small but non-zero window where two requests may race
	// where the one committing first will have its update lost. (Plain swap operations are always
	// guaranteed to be atomic.)
	HasAtomicCAS(ctx context.Context) bool

	// Retrieve a manifest.
	GetManifest(ctx context.Context, site names.Site, opts GetManifestOptions) (
		manifest model.Manifest, metadata ManifestMetadata, err error,
	)

	// Stage a manifest. This operation stores a new version of a manifest, locking any blobs
	// referenced from it in place (for garbage collection purposes) but without any other side
	// effects.
	StageManifest(ctx context.Context, manifest model.Manifest) error

	// Commit a manifest. This is an atomic operation; `GetManifest` calls will return either
	// the old version or the new version of the manifest, never anything else.
	CommitManifest(ctx context.Context, site names.Site, manifest model.Manifest, opts ModifyManifestOptions) error

	// Delete a manifest. This operation is initiated via the API.
	DeleteManifest(ctx context.Context, site names.Site, opts ModifyManifestOptions) error

	// Expire a manifest. This operation is initiated via a scheduled job.
	ExpireManifest(ctx context.Context, site names.Site) error

	// Iterate through metadata of all manifests. Whether manifests that are newly added during
	// iteration will appear in the results is unspecified.
	EnumerateManifests(ctx context.Context) iter.Seq2[ManifestMetadata, error]

	// Iterate through contents of all manifests. Same considerations apply as for
	// `EnumerateManifests`.
	GetAllManifests(ctx context.Context) iter.Seq2[Tuple[ManifestMetadata, model.Manifest], error]

	// Check whether the set of sites we serve has changed since the time passed to this method.
	HasSiteListChanged(ctx context.Context, since time.Time) (changed bool, lastChanged time.Time, err error)

	// Check whether a domain has any deployments.
	CheckDomain(ctx context.Context, domain names.Domain) (found bool, err error)

	// Create a domain. This allows us to start serving content for the domain.
	CreateDomain(ctx context.Context, domain names.Domain) error

	// Freeze a domain. This allows a site to be administratively locked, e.g. if it
	// is discovered serving abusive content.
	FreezeDomain(ctx context.Context, domain names.Domain) error

	// Thaw a domain. This removes the previously placed administrative lock (if any).
	UnfreezeDomain(ctx context.Context, domain names.Domain) error
}
