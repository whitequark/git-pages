package git_pages

import (
	"context"
	"io"
	"iter"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/git-pages/src/schema"
	"codeberg.org/git-pages/git-pages/src/storage"
)

type LegacyStorage struct {
	Backend
}

type nopCloser struct {
	io.ReadSeeker
}

func (nopCloser) Close() error {
	return nil
}

func (s *LegacyStorage) GetBlob(ctx context.Context, name names.Blob) (
	reader io.ReadSeekCloser, metadata storage.BlobMetadata, err error,
) {
	var lReader io.ReadSeeker
	lReader, metadata, err = s.Backend.GetBlob(ctx, name)
	if lReadCloser, ok := lReader.(io.ReadSeekCloser); ok {
		reader = lReadCloser
	} else {
		reader = &nopCloser{lReader}
	}
	return
}

func (s *LegacyStorage) GetManifest(
	ctx context.Context, site names.Site, opts storage.GetManifestOptions,
) (
	manifest model.Manifest, metadata storage.ManifestMetadata, err error,
) {
	var lManifest *schema.Manifest
	lManifest, metadata, err = s.Backend.GetManifest(ctx, site, opts)
	manifest = model.ManifestFromProto(lManifest)
	return
}

func (s *LegacyStorage) StageManifest(ctx context.Context, manifest model.Manifest) error {
	return s.Backend.StageManifest(ctx, manifest.Proto())
}

func (s *LegacyStorage) CommitManifest(
	ctx context.Context, site names.Site, manifest model.Manifest, opts storage.ModifyManifestOptions,
) error {
	return s.Backend.CommitManifest(ctx, site, manifest.Proto(), opts)
}

func (s *LegacyStorage) EnumerateManifests(ctx context.Context) iter.Seq2[storage.ManifestMetadata, error] {
	panic("unimplemented")
}

func (s *LegacyStorage) GetAllManifests(ctx context.Context) iter.Seq2[storage.Tuple[storage.ManifestMetadata, model.Manifest], error] {
	panic("unimplemented")
}

var _ storage.DataStorage = (*LegacyStorage)(nil)
