package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"

	"github.com/klauspost/compress/zstd"
)

var archiveErrors = []error{
	tar.ErrHeader,
	tar.ErrWriteTooLong,
	tar.ErrFieldTooLong,
	tar.ErrWriteAfterClose,
	tar.ErrInsecurePath,

	zip.ErrFormat,
	zip.ErrAlgorithm,
	zip.ErrChecksum,
	zip.ErrInsecurePath,

	gzip.ErrChecksum,
	gzip.ErrHeader,

	zstd.ErrReservedBlockType,
	zstd.ErrCompressedSizeTooBig,
	zstd.ErrBlockTooSmall,
	zstd.ErrUnexpectedBlockSize,
	zstd.ErrMagicMismatch,
	zstd.ErrWindowSizeExceeded,
	zstd.ErrWindowSizeTooSmall,
	zstd.ErrDecoderSizeExceeded,
	zstd.ErrUnknownDictionary,
	zstd.ErrFrameSizeExceeded,
	zstd.ErrFrameSizeMismatch,
	zstd.ErrCRCMismatch,
}

func IsArchiveError(err error) bool {
	for _, target := range archiveErrors {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
