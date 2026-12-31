package model

import (
	"context"
	"errors"
	"io"
	"time"

	"codeberg.org/git-pages/git-pages/src/ioutil"
	"codeberg.org/git-pages/git-pages/src/names"
	"github.com/c2h5oh/datasize"
)

var ErrBlobMustInline = errors.New("blob must be inline")

// BlobMetadata describes how a blob is stored.
type BlobMetadata struct {
	Name         names.Blob
	Size         datasize.ByteSize
	LastModified time.Time
}

// BlobStorage implements a subset of the full [storage.Storage] interface to break up
// a circular dependency between the [model] and [storage] modules.
type BlobStorage interface {
	// GetBlob retrieves a blob and its metadata. The reader must be closed when done.
	GetBlob(ctx context.Context, name names.Blob) (
		reader io.ReadSeekCloser, metadata BlobMetadata, err error,
	)

	// PutBlob stores a blob. If the blob with this name already exists, does nothing;
	// blobs are content-addressed. Returns [ErrBlobMustInline] for blobs below a lower size
	// limit determined by policy.
	PutBlob(ctx context.Context, name names.Blob, data []byte) error
}

// NopBlobStorage

type NopBlobStorage struct{}

func (NopBlobStorage) GetBlob(ctx context.Context, name names.Blob) (
	reader io.ReadSeekCloser, metadata BlobMetadata, err error,
) {
	err = errors.New("not implemented")
	return
}

func (NopBlobStorage) PutBlob(ctx context.Context, name names.Blob, data []byte) error {
	return errors.New("not implemented")
}

var _ BlobStorage = (*NopBlobStorage)(nil)

// MockBlobStorage

type MockBlobStorage struct {
	data        map[names.Blob][]byte
	inlineLimit int
}

func NewMockBlobStorage() *MockBlobStorage {
	return &MockBlobStorage{data: map[names.Blob][]byte{}, inlineLimit: 0}
}

func NewMockBlobStorageWith(inlineLimit int) *MockBlobStorage {
	return &MockBlobStorage{data: map[names.Blob][]byte{}, inlineLimit: inlineLimit}
}

func (ms MockBlobStorage) GetBlob(ctx context.Context, name names.Blob) (
	reader io.ReadSeekCloser, metadata BlobMetadata, err error,
) {
	if data, ok := ms.data[name]; ok {
		reader = ioutil.NewBytesReadSeekCloser(data)
		metadata = BlobMetadata{
			Name: name,
			Size: datasize.ByteSize(len(data)),
		}
	} else {
		err = errors.New("object not found")
	}
	return
}

func (ms MockBlobStorage) PutBlob(ctx context.Context, name names.Blob, data []byte) error {
	if len(data) < ms.inlineLimit {
		return ErrBlobMustInline
	}
	ms.data[name] = data
	return nil
}

var _ BlobStorage = (*MockBlobStorage)(nil)
