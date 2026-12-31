package names

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
)

var ErrInvalidBlobName = NameError{"invalid blob name"}

// Name of a git-pages blob.
type Blob struct {
	name string
}

// Blob can be used as a map key.
var _ map[Blob]int

// IsValid checks whether the blob name is valid. The zero value is the only invalid value.
func (b Blob) IsValid() bool {
	return b.name != ""
}

// MustValid ensures the blob name is valid by panicking if it is not.
func (b Blob) MustValid() Blob {
	if !b.IsValid() {
		panic("nil blob name")
	}
	return b
}

// String returns the canonical representation of the blob name.
func (b Blob) String() string {
	return b.name
}

// ParseBlob creates a blob name from the canonical string representation.
func ParseBlob(ref string) (Blob, error) {
	if algo, hash, found := strings.Cut(ref, "-"); found && algo == "sha256" {
		if hashBytes, err := hex.DecodeString(hash); err == nil && len(hashBytes) == 32 {
			return Blob{ref}, nil
		}
	}
	return Blob{}, ErrInvalidBlobName
}

// Path returns the filesystem representation of the blob name (split into multiple segments).
func (b Blob) Path() string {
	if algo, hash, found := strings.Cut(b.MustValid().name, "-"); found {
		return filepath.Join([]string{algo, hash[0:2], hash[2:4], hash[4:]}...)
	} else {
		panic("malformed blob name")
	}
}

// ParseBlobPath creates a blob name from its filesystem representation. Returns an invalid (empty)
// blob name if the transformation is impossible.
func ParseBlobPath(path string) (Blob, error) {
	if segments := strings.Split(path, "/"); len(segments) == 4 {
		return ParseBlob(fmt.Sprintf("%s-%s", segments[0], strings.Join(segments[1:], "")))
	} else {
		return Blob{}, ErrInvalidBlobName
	}
}

// HashBlobData creates a blob name from its contents using SHA-256.
func HashBlobData(data []byte) Blob {
	return Blob{fmt.Sprintf("sha256-%x", sha256.Sum256(data))}
}
