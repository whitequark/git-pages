package git_pages

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	"codeberg.org/git-pages/git-pages/src/archive"
	"codeberg.org/git-pages/git-pages/src/logc"
	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
)

const BlobReferencePrefix = "/git/blobs/"

type UpdateOptions struct {
	expiresAt time.Time
	problems  model.ProblemScope
}

func (opts *UpdateOptions) Apply(manifest model.Manifest) error {
	if !opts.expiresAt.IsZero() {
		manifest.SetExpiresAt(&opts.expiresAt)
	}
	return manifest.EscalateProblems(opts.problems)
}

type UpdateOutcome int

const (
	UpdateError UpdateOutcome = iota
	UpdateTimeout
	UpdateCreated
	UpdateReplaced
	UpdateDeleted
	UpdateNoChange
)

type UpdateResult struct {
	outcome  UpdateOutcome
	manifest model.Manifest
	err      error
}

func updateError(err error) UpdateResult {
	return UpdateResult{UpdateError, model.Manifest{}, err}
}

func updateTimeout() UpdateResult {
	return UpdateResult{UpdateTimeout, model.Manifest{}, errors.New("update timeout")}
}

var errExpireExistingSite = fmt.Errorf("cannot expire an existing site")

func Update(
	ctx context.Context, site names.Site, oldManifest, newManifest model.Manifest,
	opts ModifyManifestOptions,
) UpdateResult {
	var err error
	var storedManifest model.Manifest

	outcome := UpdateError
	if !oldManifest.IsValid() && oldManifest.ExpiresAt() == nil && newManifest.ExpiresAt() != nil {
		err = errExpireExistingSite
	} else if newManifest.IsEmpty() {
		storedManifest, err = newManifest, dataStorage.DeleteManifest(ctx, site, opts)
		if err == nil {
			if oldManifest.IsValid() {
				outcome = UpdateDeleted
			} else {
				outcome = UpdateNoChange
			}
		}
	} else {
		// FIXME
		// storedManifest, err = StoreManifest(ctx, site, newManifest, opts)
		if err == nil {
			err = backend.CreateDomain(ctx, site.Domain)
			existenceCache.AddSite(ctx, site)
		}
		if err == nil {
			if !oldManifest.IsValid() {
				outcome = UpdateCreated
			} else if model.EqualManifest(oldManifest, storedManifest) {
				outcome = UpdateNoChange
			} else {
				outcome = UpdateReplaced
			}
		}
	}

	if err == nil {
		status := ""
		switch outcome {
		case UpdateCreated:
			status = "created"
		case UpdateReplaced:
			status = "replaced"
		case UpdateDeleted:
			status = "deleted"
		case UpdateNoChange:
			status = "unchanged"
		}
		if expiresAt := newManifest.ExpiresAt(); expiresAt != nil {
			logc.Printf(ctx, "expire %s: at %s", site, expiresAt)
		}
		if sourceInfo := storedManifest.Source(); sourceInfo.Commit.IsValid() {
			logc.Printf(ctx, "update %s ok: %s %s", site, sourceInfo.Commit, status)
		} else {
			logc.Printf(ctx, "update %s ok: %s", site, status)
		}
	} else {
		logc.Warnf(ctx, "update %s err: %s", site, err)
	}

	return UpdateResult{outcome, storedManifest, err}
}

func UpdateFromRepository(
	ctx context.Context,
	site names.Site,
	repoURL *url.URL,
	branch string,
	opts UpdateOptions,
) (result UpdateResult) {
	span, ctx := ObserveFunction(ctx, "UpdateFromRepository", "repo.url", repoURL)
	defer span.Finish()
	defer observeUpdateResult(result)

	logc.Printf(ctx, "update %s: %s %s\n", site, repoURL, branch)

	oldManifest, _, err := dataStorage.GetManifest(ctx, site, GetManifestOptions{})
	if err != nil && !errors.Is(err, ErrObjectNotFound) {
		logc.Warnf(ctx, "update %s err: %s", site, err)
		result = updateError(err)
		return
	}

	newManifest, err := FetchRepository(ctx, repoURL, branch, oldManifest)
	if errors.Is(err, context.DeadlineExceeded) {
		result = updateTimeout()
	} else if err != nil {
		result = updateError(err)
	} else {
		if err = opts.Apply(newManifest); err != nil {
			result = updateError(err)
		} else {
			result = Update(ctx, site, oldManifest, newManifest, ModifyManifestOptions{})
		}
	}

	return
}

func UpdateFromArchive(
	ctx context.Context,
	site names.Site,
	repoURL *url.URL,
	mediaType model.MediaType,
	reader io.Reader,
	opts UpdateOptions,
) (result UpdateResult) {
	var err error
	var oldManifest, newManifest model.Manifest

	span, ctx := ObserveFunction(ctx, "UpdateFromArchive",
		"repo.url", repoURL, "archive.type", mediaType)
	defer span.Finish()
	defer observeUpdateResult(result)

	if archiveExt, err := archive.ExtensionForMediaType(mediaType); err == nil {
		logc.Printf(ctx, "update %s: (%s)", site, archiveExt)
	}

	oldManifest, _, err = dataStorage.GetManifest(ctx, site, GetManifestOptions{})
	if err == nil || errors.Is(err, ErrObjectNotFound) {
		writer := model.NewBlobWriter(dataStorage, config.Limits.MaxSiteSize)
		if oldManifest.IsValid() {
			writer.IndexManifest(oldManifest)
		}
		newManifest, err = archive.Extract(ctx, mediaType, reader, &writer)
	}

	if err != nil {
		logc.Warnf(ctx, "update %s err: %s", site, err)
		result = updateError(err)
	} else {
		newManifest.SetSource(model.Source{RepoURL: repoURL})
		if err = opts.Apply(newManifest); err != nil {
			result = updateError(err)
		} else {
			result = Update(ctx, site, oldManifest, newManifest, ModifyManifestOptions{})
		}
	}
	return
}

var errPartialUpdateSiteMustExist = errors.New("site must exist to apply partial update")

func PartialUpdateFromArchive(
	ctx context.Context,
	site names.Site,
	mediaType model.MediaType,
	reader io.Reader,
	opts UpdateOptions,
) (result UpdateResult) {
	span, ctx := ObserveFunction(ctx, "PartialUpdateFromArchive", "archive.type", mediaType)
	defer span.Finish()
	defer observeUpdateResult(result)

	if archiveExt, err := archive.ExtensionForMediaType(mediaType); err == nil {
		logc.Printf(ctx, "patch %s: (%s)", site, archiveExt)
	}

	// Here the old manifest is used both as a substrate to which a patch is applied, as well
	// as a "load linked" operation for a future "store conditional" update which, taken together,
	// create an atomic compare-and-swap operation.
	oldManifest, oldMetadata, err := dataStorage.GetManifest(ctx, site,
		GetManifestOptions{BypassCache: true})
	if err != nil {
		if errors.Is(err, ErrObjectNotFound) {
			err = joinErrors(errPartialUpdateSiteMustExist, err)
		}
		logc.Warnf(ctx, "patch %s err: %s", site, err)
		result = updateError(err)
		return
	}

	writer := model.NewBlobWriter(dataStorage, config.Limits.MaxSiteSize)
	if oldManifest.IsValid() {
		writer.IndexManifest(oldManifest)
	}
	newManifest, err := archive.Patch(ctx, mediaType, reader, &writer, oldManifest)

	if err != nil {
		logc.Warnf(ctx, "patch %s err: %s", site, err)
		result = updateError(err)
	} else {
		if err = opts.Apply(newManifest); err != nil {
			result = updateError(err)
		} else {
			result = Update(ctx, site, oldManifest, newManifest,
				ModifyManifestOptions{
					IfUnmodifiedSince: oldMetadata.LastModified,
					IfMatch:           oldMetadata.ETag,
				})
			// The `If-Unmodified-Since` precondition is internally generated here, which means its
			// failure shouldn't be surfaced as-is in the HTTP response. If we also accepted options
			// from the client, then that precondition failure should surface in the response.
			if errors.Is(result.err, ErrPreconditionFailed) {
				result.err = ErrWriteConflict
			}
		}
	}

	return
}

func observeUpdateResult(result UpdateResult) {
	var errUnresolvedRef model.UnresolvedRefError
	if errors.As(result.err, &errUnresolvedRef) {
		// This error is an expected outcome of an incremental update's probe phase.
	} else if errors.Is(result.err, ErrWriteConflict) {
		// This error is an expected outcome of an incremental update losing a race.
	} else if result.err != nil {
		ObserveError(result.err)
	}
}
