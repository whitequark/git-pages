package model

import (
	"io"

	"github.com/klauspost/compress/zstd"
)

// The zstd package recommends reusing a compressor to avoid reallocation of buffers; this will
// however serialize every call to zstdCompress.
var zstdEncoder = must(zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression)))

// zstdCompress compresses data in one go. All calls to zstdCompress serialize.
func zstdCompress(data []byte) []byte {
	// Pre-allocate a slice with enough capacity to store the result.
	return zstdEncoder.EncodeAll(data, make([]byte, 0, len(data)))
}

// zstdDecompress decompresses data lazily. All calls to zstdDecompress proceed in parallel.
func zstdDecompress(reader io.ReadCloser) (io.ReadCloser, error) {
	if zstdReader, err := zstd.NewReader(reader); err != nil {
		return nil, err
	} else {
		return zstdReader.IOReadCloser(), nil
	}
}
