package ioutil

import (
	"bytes"
	"errors"
	"io"
)

type bytesReadSeekCloser struct {
	*bytes.Reader
}

func (bytesReadSeekCloser) Close() error { return nil }

func NewBytesReadSeekCloser(data []byte) io.ReadSeekCloser {
	return bytesReadSeekCloser{bytes.NewReader(data)}
}

type pipelinedReader struct {
	io.Reader
	closers []io.Closer
}

func (r pipelinedReader) Close() error {
	errs := []error{}
	for _, closer := range r.closers {
		errs = append(errs, closer.Close())
	}
	return errors.Join(errs...)
}

// PipelineReader wraps makeReader(reader) such that calling Close() on the result closes both
// the reader passed in as an argument and the reader created by makeReader().
func PipelineReader[T io.ReadCloser](
	reader io.ReadCloser, makeReader func(io.ReadCloser) (T, error),
) (io.ReadCloser, error) {
	if outerReader, err := makeReader(reader); err != nil {
		return nil, err
	} else {
		return &pipelinedReader{outerReader, []io.Closer{outerReader, reader}}, nil
	}
}

type boundedReader struct {
	inner io.Reader
	fuel  uint64
	err   error
}

func (r *boundedReader) Read(dest []byte) (count int, err error) {
	if len(dest) > 0 {
		if r.fuel == 0 {
			return 0, r.err
		} else if uint64(len(dest)) > r.fuel {
			dest = dest[:r.fuel]
		}
	}
	count, err = r.inner.Read(dest)
	r.fuel -= uint64(count)
	return
}

// ReadAtMost wraps a reader such that no more than a specified amount can be read from it.
// Once this amount is read, any further reads return the specified error.
func ReadAtMost(reader io.Reader, count uint64, err error) io.Reader {
	return &boundedReader{reader, count, err}
}
