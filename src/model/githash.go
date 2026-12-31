package model

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
)

// GitObjectFormat enumerates known Git object formats (hash algorithms).
type GitObjectFormat int32

const (
	GitObjectFormat_Invalid GitObjectFormat = iota
	GitObjectFormat_SHA1
	GitObjectFormat_SHA256
	// Best current format. May change in the future.
	GitObjectFormat_Best = GitObjectFormat_SHA256
)

var ErrInvalidGitObjectID = errors.New("invalid git object ID")

// GitObjectFormatFromSize returns the right algorithm for size bytes of output.
func GitObjectFormatFromSize(size int) (GitObjectFormat, error) {
	switch size {
	case sha1.New().Size():
		return GitObjectFormat_SHA1, nil
	case sha256.New().Size():
		return GitObjectFormat_SHA256, nil
	default:
		return GitObjectFormat_Invalid, ErrInvalidGitObjectID
	}
}

// GitObjectID represents Git object identifiers as raw bytes.
type GitObjectID struct {
	hex string
}

// GitObjectID can be used as a map key.
var _ map[GitObjectID]int

// GitObjectIDFromHex parses a hex string as a Git hash.
func GitObjectIDFromHex(hex string) (GitObjectID, error) {
	oid := GitObjectID{hex}
	if oid.Format() == GitObjectFormat_Invalid {
		return GitObjectID{}, ErrInvalidGitObjectID
	}
	return oid, nil
}

// GitObjectIDFromBlob computes a Git blob hash for the given data.
func GitObjectIDFromBlob(format GitObjectFormat, data []byte) GitObjectID {
	var hasher hash.Hash
	switch format {
	case GitObjectFormat_SHA1:
		hasher = sha1.New()
	case GitObjectFormat_SHA256:
		hasher = sha256.New()
	default:
		panic(fmt.Sprintf("unexpected model.GitHashAlgo: %#v", format))
	}

	fmt.Fprintf(hasher, "blob %d\x00", len(data))
	hasher.Write(data)
	return GitObjectID{fmt.Sprintf("%x", hasher.Sum([]byte{}))}
}

// IsValid checks whether the object identifier is valid. The empty value is the only invalid value.
func (oid GitObjectID) IsValid() bool {
	return oid.hex != ""
}

// MustValid ensures the object identifier is valid by panicking if it is not.
func (oid GitObjectID) MustValid() GitObjectID {
	if !oid.IsValid() {
		panic("invalid git object id")
	}
	return oid
}

// String returns hexadecimal string representation.
func (oid GitObjectID) String() string {
	return oid.MustValid().hex
}

// Format returns object format (hash algorithm) of this object identifier.
func (oid GitObjectID) Format() GitObjectFormat {
	if data, err := hex.DecodeString(oid.hex); err != nil {
		return GitObjectFormat_Invalid
	} else if hasher, err := GitObjectFormatFromSize(len(data)); err != nil {
		return GitObjectFormat_Invalid
	} else {
		return hasher
	}
}
