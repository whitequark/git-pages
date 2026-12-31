package model

import (
	"context"
	"errors"
	"fmt"
	"io"

	"codeberg.org/git-pages/git-pages/src/ioutil"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/git-pages/src/schema"
	"github.com/c2h5oh/datasize"
	"google.golang.org/protobuf/proto"
)

var ErrEncodingNotAcceptable = errors.New("encoding not acceptable")

// Entry mode.
type Mode int32

const (
	// Entry is a directory.
	Mode_Dir Mode = iota
	// Entry is a file.
	Mode_File
	// Entry is a symlink.
	Mode_Symlink
)

// String returns a string representation.
func (t Mode) String() string {
	switch t {
	case Mode_Dir:
		return "dir"
	case Mode_File:
		return "file"
	case Mode_Symlink:
		return "symlink"
	}
	panic("unexpected Mode")
}

// Description returns a human-readable string representation.
func (t Mode) Description() string {
	switch t {
	case Mode_Dir:
		return "directory"
	case Mode_File:
		return "file"
	case Mode_Symlink:
		return "symbolic link"
	}
	panic("unexpected Mode")
}

// Entry encoding.
type Encoding string

const (
	// No encoding.
	Encoding_Identity Encoding = "identity"
	// Zstandard encoding.
	Encoding_Zstd Encoding = "zstd"
)

func (e Encoding) String() string {
	return string(e)
}

// Entry describes a single directory, file, or symlink, excluding the pathname.
// It wraps [*schema.Entry].
type Entry struct {
	proto *schema.Entry
}

// FIXME transitional
func EntryFromProto(proto *schema.Entry) Entry {
	return Entry{proto}
}

// IsValid determines whether the entry is valid. Empty entries are invalid.
func (e Entry) IsValid() bool {
	return e.proto != nil
}

// MustValid ensures the entry is valid by panicking if it is not.
func (e Entry) MustValid() Entry {
	if !e.IsValid() {
		panic(errors.New("invalid entry"))
	}
	return e
}

// Proto returns underlying Protobuf object, used only for testing and data recovery.
func (e Entry) Proto() *schema.Entry {
	return e.MustValid().proto
}

// EqualEntry compares two entries by value.
func EqualEntry(a Entry, b Entry) bool {
	return proto.Equal(a.Proto(), b.Proto())
}

// Mode returns file mode (i.e. type) of the entry.
func (e Entry) Mode() Mode {
	switch e.Proto().GetType() {
	case schema.Type_Directory:
		return Mode_Dir
	case schema.Type_ExternalFile, schema.Type_InlineFile:
		return Mode_File
	case schema.Type_Symlink:
		return Mode_Symlink
	}
	panic(fmt.Sprintf("unexpected proto.Type: %#v", e.Proto().GetType()))
}

// AsFile reinterprets entry as file, or returns nil if it's not.
func (e Entry) AsFile() *FileEntry {
	if e.IsValid() {
		switch e.Proto().GetType() {
		case schema.Type_InlineFile, schema.Type_ExternalFile:
			return &FileEntry{private{}, e}
		}
	}
	return nil
}

// AsSymlink reinterprets entry as symlink, or returns nil if it's not.
func (e Entry) AsSymlink() *SymlinkEntry {
	if e.IsValid() {
		switch e.Proto().GetType() {
		case schema.Type_Symlink:
			return &SymlinkEntry{private{}, e}
		}
	}
	return nil
}

// Directory entries

func NewDirEntry() Entry {
	return Entry{
		&schema.Entry{
			Type: new(schema.Type_Directory),
		},
	}
}

// File entries

type FileEntry struct {
	private
	Entry
}

// NewFileEntryExplicit creates an inline file entry stored with [Encoding_Identity].
func NewFileEntryExplicit(
	data []byte, contentType ContentType, gitHasher GitObjectFormat,
) FileEntry {
	transform := schema.Encoding_Identity
	transformedData := data
	// Don't compress any entries where we anticipate receiving range requests.
	if !contentType.MediaType().IsRandomAccess() {
		compressedData := zstdCompress(data)
		if len(compressedData) < len(data) {
			transform = schema.Encoding_Zstd
			transformedData = compressedData
		}
	}
	var gitHash *string
	if gitHasher != GitObjectFormat_Invalid {
		gitHash = new(GitObjectIDFromBlob(gitHasher, data).String())
	}
	return FileEntry{
		private{},
		Entry{
			&schema.Entry{
				Type:         new(schema.Type_InlineFile),
				OriginalSize: new(uint64(len(data))),
				Encoding:     new(transform),
				EncodedSize:  new(uint64(len(transformedData))),
				Data:         transformedData,
				ContentType:  new(contentType.String()),
				GitHash:      gitHash,
			},
		},
	}
}

// NewFileEntry calls [NewFileEntryExplicit] with a content type detected by [DetectContentType]
// and hasher [GitObjectFormat_Best].
func NewFileEntry(data []byte, path string) FileEntry {
	return NewFileEntryExplicit(data, DetectContentType(data, path), GitObjectFormat_Best)
}

// Size returns size of original contents.
func (e FileEntry) Size() datasize.ByteSize {
	return datasize.ByteSize(e.Proto().GetOriginalSize())
}

// Encoding returns storage transformation of contents.
func (e FileEntry) Encoding() Encoding {
	switch e.Proto().GetEncoding() {
	case schema.Encoding_Identity:
		return Encoding_Identity
	case schema.Encoding_Zstd:
		return Encoding_Zstd
	default:
		panic(fmt.Sprintf("unexpected proto.Transform: %#v", e.Proto().GetEncoding()))
	}
}

// EncodedSize returns size of stored (encoded) contents.
func (e FileEntry) EncodedSize() datasize.ByteSize {
	return datasize.ByteSize(e.Proto().GetEncodedSize())
}

// Read retrieves an entry's original or encoded contents. The reader must be closed when
// done. Blobs encoded using [Encoding_Identity] can only be read using the same compression.
// Depending on requested compression, returned reader might be an [io.ReadSeekCloser].
func (e FileEntry) Read(
	ctx context.Context, storage BlobStorage, encoding Encoding,
) (reader io.ReadCloser, err error) {
	proto := e.Proto()
	switch proto.GetType() {
	case schema.Type_InlineFile:
		reader = ioutil.NewBytesReadSeekCloser(proto.GetData())
	case schema.Type_ExternalFile:
		var blobName names.Blob
		if blobName, err = names.ParseBlob(string(proto.GetData())); err != nil {
			return
		} else if reader, _, err = storage.GetBlob(ctx, blobName); err != nil {
			return
		}
	default:
		panic(fmt.Sprintf("unexpected proto.Type: %#v", proto.GetType()))
	}

	if e.Encoding() == encoding {
		// nothing to do
	} else if e.Encoding() == Encoding_Zstd && encoding == Encoding_Identity {
		reader, err = ioutil.PipelineReader(reader, zstdDecompress)
	} else {
		err = ErrEncodingNotAcceptable
	}
	if err != nil {
		reader.Close()
		reader = nil
	}
	return
}

// Store writes an entry's data into storage.
func (e FileEntry) Store(ctx context.Context, storage BlobStorage) error {
	proto := e.Proto()
	switch proto.GetType() {
	case schema.Type_InlineFile:
		blobName := names.HashBlobData(proto.GetData())
		err := storage.PutBlob(ctx, blobName, proto.GetData())
		if errors.Is(err, ErrBlobMustInline) {
			return nil // must be stored inline
		} else if err != nil {
			return err
		}
		proto.Data = []byte(blobName.String())
		proto.Type = new(schema.Type_ExternalFile)
		return nil
	case schema.Type_ExternalFile:
		return nil // already stored
	}
	panic(fmt.Sprintf("unexpected proto.Type: %#v", e.proto.GetType()))
}

// ContentType returns memorized content type for the original data.
func (e FileEntry) ContentType() ContentType {
	return ContentType(e.proto.GetContentType())
}

// GitHash returns Git object ID for a blob consisting of the original contents.
// Returned value may use any of the valid formats, or be invalid.
func (e FileEntry) GitHash() GitObjectID {
	gitHash, _ := GitObjectIDFromHex(e.proto.GetGitHash())
	return gitHash
}

// SymlinkEntry represents a symbolic link.
type SymlinkEntry struct {
	private
	Entry
}

// NewSymlinkEntry creates a symlink pointing to [target].
func NewSymlinkEntry(target string) SymlinkEntry {
	return SymlinkEntry{
		private{},
		Entry{
			&schema.Entry{
				Type: new(schema.Type_Symlink),
				Data: []byte(target),
			},
		},
	}
}

// Target returns the path that the symlink is pointing to.
func (e SymlinkEntry) Target() string {
	return string(e.proto.GetData())
}
