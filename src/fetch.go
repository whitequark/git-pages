package git_pages

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"

	"codeberg.org/git-pages/git-pages/src/logc"
	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/schema"
	"github.com/c2h5oh/datasize"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/cache"
	"github.com/go-git/go-git/v6/plumbing/client"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/protocol/packp"
	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/go-git/go-git/v6/storage/filesystem"
	"google.golang.org/protobuf/proto"
)

var ErrRepositoryTooLarge = errors.New("repository too large")

func FetchRepository(
	ctx context.Context, repoURL *url.URL, branch string, oldManifest model.Manifest,
) (
	manifest model.Manifest, err error,
) {
	span, ctx := ObserveFunction(ctx, "FetchRepository",
		"git.repository", repoURL, "git.branch", branch)
	defer span.Finish()

	var repo *git.Repository
	var storer *filesystem.Storage
	for _, filter := range []packp.Filter{packp.FilterBlobNone(), packp.Filter("")} {
		var tempDir string
		if tempDir, err = os.MkdirTemp("", "fetchRepo"); err != nil {
			err = fmt.Errorf("mkdtemp: %w", err)
			return
		}
		defer os.RemoveAll(tempDir)

		storer = filesystem.NewStorageWithOptions(
			osfs.New(tempDir, osfs.WithBoundOS()),
			cache.NewObjectLRUDefault(),
			filesystem.Options{
				ExclusiveAccess:      true,
				LargeObjectThreshold: int64(config.Limits.GitLargeObjectThreshold.Bytes()),
			},
		)
		repo, err = git.CloneContext(ctx, storer, nil, &git.CloneOptions{
			Bare:          true,
			URL:           repoURL.String(),
			ReferenceName: plumbing.NewBranchReferenceName(branch),
			SingleBranch:  true,
			Depth:         1,
			Tags:          git.NoTags,
			Filter:        filter,
		})
		if err != nil {
			logc.Warnf(ctx, "clone err: %s %s filter=%q\n", repoURL, branch, filter)
			continue
		} else {
			logc.Printf(ctx, "clone ok: %s %s filter=%q\n", repoURL, branch, filter)
			break
		}
	}
	if err != nil {
		err = fmt.Errorf("git clone: %w", err)
		return
	}

	ref, err := repo.Head()
	if err != nil {
		err = fmt.Errorf("git head: %w", err)
		return
	}

	commit, err := repo.CommitObject(ref.Hash())
	if err != nil {
		err = fmt.Errorf("git commit: %w", err)
		return
	}

	tree, err := repo.TreeObject(commit.TreeHash)
	if err != nil {
		err = fmt.Errorf("git tree: %w", err)
		return
	}

	walker := object.NewTreeWalker(tree, true, make(map[plumbing.Hash]bool))
	defer walker.Close()

	// Create a manifest for the tree object corresponding to `branch`, but do not populate it
	// with data yet; instead, record all the blobs we'll need.
	manifest = model.NewManifest()
	manifest.SetSource(model.Source{
		RepoURL: repoURL,
		Branch:  branch,
		Commit:  Must(model.GitObjectIDFromHex(ref.Hash().String())),
	})
	blobsNeeded := map[plumbing.Hash]*schema.Entry{}
	for {
		var name string
		var treeEntry object.TreeEntry
		name, treeEntry, err = walker.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			err = fmt.Errorf("git walker: %w", err)
			return
		} else {
			manifestEntry := &schema.Entry{}
			if existingManifestEntry, found := blobsNeeded[treeEntry.Hash]; found {
				// If the same blob is present twice, we only need to fetch it once (and both
				// instances will alias the same `Entry` structure in the manifest).
				manifestEntry = existingManifestEntry
			} else if treeEntry.Mode.IsFile() {
				blobsNeeded[treeEntry.Hash] = manifestEntry
				if treeEntry.Mode == filemode.Symlink {
					manifestEntry.Type = Type_Symlink.Enum()
				} else {
					manifestEntry.Type = Type_InlineFile.Enum()
				}
				manifestEntry.GitHash = new(treeEntry.Hash.String())
			} else if treeEntry.Mode == filemode.Dir {
				manifestEntry.Type = Type_Directory.Enum()
			} else {
				manifest.AddFileProblem(name, "unsupported mode %#o", treeEntry.Mode)
				continue
			}
			manifest.InsertEntry(name, model.EntryFromProto(manifestEntry))
		}
	}

	// Collect checkout statistics.
	var dataBytesRecycled uint64
	var dataBytesTransferred uint64

	// First, see if we can extract the blobs from the old manifest. This is the preferred option
	// because it avoids both network transfers and recompression. Note that we do not request
	// blobs from the backend under any circumstances to avoid creating a blob existence oracle.
	for _, oldManifestEntry := range oldManifest.Proto().GetContents() {
		if hash, ok := plumbing.FromHex(oldManifestEntry.GetGitHash()); ok {
			if manifestEntry, found := blobsNeeded[hash]; found {
				manifestEntry.Reset()
				proto.Merge(manifestEntry, oldManifestEntry)
				dataBytesRecycled += oldManifestEntry.GetOriginalSize()
				delete(blobsNeeded, hash)
			}
		}
	}

	// Second, fill the manifest entries with data from the git checkout we just made.
	// This will only succeed if a `blob:none` filter isn't supported and we got a full
	// clone despite asking for a partial clone.
	for hash, manifestEntry := range blobsNeeded {
		if err = readGitBlob(repo, hash, manifestEntry, &dataBytesTransferred); err == nil {
			delete(blobsNeeded, hash)
		} else if errors.Is(err, ErrRepositoryTooLarge) {
			return
		}
	}

	// Third, if we still don't have data for some manifest entries, re-establish a git transport
	// and request the missing blobs (only) from the server.
	if len(blobsNeeded) > 0 {
		gitClient := client.New()
		request := &transport.Request{
			URL:     repoURL,
			Command: transport.UploadPackService,
		}
		var session transport.Session
		session, err = gitClient.Handshake(ctx, request)
		if err != nil {
			err = fmt.Errorf("git connection: %w", err)
			return
		}
		defer session.Close()

		if err = session.Fetch(ctx, storer, &transport.FetchRequest{
			Wants: slices.Collect(maps.Keys(blobsNeeded)),
			Depth: 1,
			// Git CLI behaves like this, even if the wants above are references to blobs.
			Filter: "blob:none",
		}); err != nil && !errors.Is(err, transport.ErrNoChange) {
			err = fmt.Errorf("git blob fetch request: %w", err)
			return
		}

		// All remaining blobs should now be available.
		for hash, manifestEntry := range blobsNeeded {
			if err = readGitBlob(repo, hash, manifestEntry, &dataBytesTransferred); err != nil {
				return
			}
			delete(blobsNeeded, hash)
		}
	}

	logc.Printf(ctx,
		"reuse: %s recycled, %s transferred\n",
		datasize.ByteSize(dataBytesRecycled).HR(),
		datasize.ByteSize(dataBytesTransferred).HR(),
	)

	warnAboutGitLFS(ctx, manifest)

	return manifest, nil
}

func readGitBlob(
	repo *git.Repository, hash plumbing.Hash, entry *Entry, bytesTransferred *uint64,
) error {
	blob, err := repo.BlobObject(hash)
	if err != nil {
		return fmt.Errorf("git blob %s: %w", hash, err)
	}

	*bytesTransferred += uint64(blob.Size)
	if uint64(*bytesTransferred) > config.Limits.MaxSiteSize.Bytes() {
		return fmt.Errorf("%w: fetch exceeds %s limit",
			ErrRepositoryTooLarge,
			config.Limits.MaxSiteSize.HR(),
		)
	}

	reader, err := blob.Reader()
	if err != nil {
		return fmt.Errorf("git blob open: %w", err)
	}
	defer reader.Close()

	data, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("git blob read: %w", err)
	}

	switch entry.GetType() {
	case Type_InlineFile, Type_Symlink:
		// okay
	default:
		panic(fmt.Errorf("readGitBlob encountered invalid entry: %v, %v",
			entry.GetType(), entry.GetEncoding()))
	}

	entry.Data = data
	entry.OriginalSize = new(uint64(blob.Size))
	entry.Encoding = Encoding_Identity.Enum()
	entry.EncodedSize = new(uint64(blob.Size))

	return nil
}

func warnAboutGitLFS(ctx context.Context, manifest model.Manifest) {
	gitattributes := ReadGitAttributes(ctx, manifest)
	for path, entry := range manifest.IterEntries(model.IterEntries_External) {
		if entry.AsFile() == nil {
			continue
		}
		parts := strings.Split(path, "/")
		attrs, _ := gitattributes.Match(parts, nil)
		if attr, ok := attrs["filter"]; ok && attr.Value() == "lfs" {
			manifest.AddFileProblem(path, "git-pages does not support Git LFS; "+
				"move this file into Git or use `actions/git-pages`")
		}
	}
}
