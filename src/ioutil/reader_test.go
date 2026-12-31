package ioutil

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockReader struct {
	io.Reader
	closeErr error
	closeN   *int
	closeOrd int
	closed   bool
}

func (m *mockReader) Close() error {
	m.closed = true
	if m.closeN != nil {
		m.closeOrd = *m.closeN
		*m.closeN += 1
	}
	return m.closeErr
}

func newMockReaderOk(reader io.ReadCloser) (*mockReader, error) {
	return &mockReader{reader, nil, nil, 0, false}, nil
}

func newMockReaderErr(reader io.ReadCloser) (*mockReader, error) {
	return nil, errors.New("newMockReaderErr")
}

func TestPipelineReader(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		closeN := 0
		reader0 := io.NopCloser(bytes.NewReader([]byte("abc")))
		reader1, _ := newMockReaderOk(reader0)
		reader1.closeN = &closeN
		reader2, err := PipelineReader(reader1, newMockReaderOk)
		reader2.(*pipelinedReader).Reader.(*mockReader).closeN = &closeN
		require.NoError(t, err)
		data, err := io.ReadAll(reader2)
		require.NoError(t, err)
		assert.Equal(t, []byte("abc"), data)
		err = reader2.Close()
		require.NoError(t, err)
		assert.True(t, reader1.closed)
		assert.Equal(t, 1, reader1.closeOrd) // inner first
		assert.True(t, reader2.(*pipelinedReader).Reader.(*mockReader).closed)
		assert.Equal(t, 0, reader2.(*pipelinedReader).Reader.(*mockReader).closeOrd)
	})

	t.Run("errMake", func(t *testing.T) {
		reader0 := io.NopCloser(bytes.NewReader([]byte("abc")))
		reader1, _ := newMockReaderErr(reader0)
		reader2, err := PipelineReader(reader1, newMockReaderErr)
		assert.Nil(t, reader2)
		require.EqualError(t, err, "newMockReaderErr")
	})

	t.Run("errClose1", func(t *testing.T) {
		reader0 := io.NopCloser(bytes.NewReader([]byte("abc")))
		reader1, _ := newMockReaderOk(reader0)
		reader1.closeErr = errors.New("closeErr1")
		reader2, err := PipelineReader(reader1, newMockReaderOk)
		require.NoError(t, err)
		err = reader2.Close()
		assert.True(t, reader1.closed)
		assert.True(t, reader2.(*pipelinedReader).Reader.(*mockReader).closed)
		require.EqualError(t, err, "closeErr1")
	})

	t.Run("errClose2", func(t *testing.T) {
		reader0 := io.NopCloser(bytes.NewReader([]byte("abc")))
		reader1, _ := newMockReaderOk(reader0)
		reader2, err := PipelineReader(reader1, newMockReaderOk)
		reader2.(*pipelinedReader).Reader.(*mockReader).closeErr = errors.New("closeErr2")
		require.NoError(t, err)
		err = reader2.Close()
		assert.True(t, reader1.closed)
		assert.True(t, reader2.(*pipelinedReader).Reader.(*mockReader).closed)
		require.EqualError(t, err, "closeErr2")
	})

	t.Run("errClose12", func(t *testing.T) {
		reader0 := io.NopCloser(bytes.NewReader([]byte("abc")))
		reader1, _ := newMockReaderOk(reader0)
		reader1.closeErr = errors.New("closeErr1")
		reader2, err := PipelineReader(reader1, newMockReaderOk)
		reader2.(*pipelinedReader).Reader.(*mockReader).closeErr = errors.New("closeErr2")
		require.NoError(t, err)
		err = reader2.Close()
		assert.True(t, reader1.closed)
		assert.True(t, reader2.(*pipelinedReader).Reader.(*mockReader).closed)
		require.EqualError(t, err, "closeErr2\ncloseErr1")
	})
}

func TestReadAtMost(t *testing.T) {
	t.Run("exact1", func(t *testing.T) {
		reader0 := bytes.NewReader([]byte("abcdef"))
		reader1 := ReadAtMost(reader0, 6, errors.New("too many"))

		buf := make([]byte, 3)
		n, err := reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, []byte("abc"), buf)

		buf = make([]byte, 3)
		n, err = reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, []byte("def"), buf)

		buf = make([]byte, 0)
		n, err = reader1.Read(buf)
		require.ErrorIs(t, err, io.EOF)
		assert.Equal(t, 0, n)
	})

	t.Run("exact2", func(t *testing.T) {
		reader0 := bytes.NewReader([]byte("abcdefghi"))
		reader1 := ReadAtMost(reader0, 6, errors.New("too many"))

		buf := make([]byte, 3)
		n, err := reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, []byte("abc"), buf)

		buf = make([]byte, 3)
		n, err = reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, []byte("def"), buf)

		buf = make([]byte, 0)
		n, err = reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 0, n)

		buf = make([]byte, 3)
		n, err = reader1.Read(buf)
		require.EqualError(t, err, "too many")
		assert.Equal(t, 0, n)
	})

	t.Run("greater", func(t *testing.T) {
		reader0 := bytes.NewReader([]byte("abcdefghi"))
		reader1 := ReadAtMost(reader0, 6, errors.New("too many"))

		buf := make([]byte, 3)
		n, err := reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, []byte("abc"), buf)

		buf = make([]byte, 6)
		n, err = reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		assert.Equal(t, []byte("def"), buf[:n])

		buf = make([]byte, 0)
		n, err = reader1.Read(buf)
		require.NoError(t, err)
		assert.Equal(t, 0, n)

		buf = make([]byte, 1)
		n, err = reader1.Read(buf)
		require.EqualError(t, err, "too many")
		assert.Equal(t, 0, n)
	})
}
