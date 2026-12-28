// Package compress provides transparent zstd compression/decompression of
// cache object bodies.
package compress

import (
	"io"

	"github.com/klauspost/compress/zstd"
)

// CompressingReader wraps src, returning an io.ReadCloser that yields the
// zstd-compressed form of src's bytes. Compression happens incrementally as
// the returned reader is read, via an in-process pipe, so callers can hand
// it directly to a streaming uploader without buffering the whole object in
// memory.
func CompressingReader(src io.Reader) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		enc, err := zstd.NewWriter(pw)
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		_, copyErr := io.Copy(enc, src)
		closeErr := enc.Close()
		err = copyErr
		if err == nil {
			err = closeErr
		}
		pw.CloseWithError(err)
	}()
	return pr
}

// decompressingReadCloser adapts a *zstd.Decoder (which only exposes Close,
// not matching the error-returning signature some decoders use) together
// with the underlying source's Closer so both get released together.
type decompressingReadCloser struct {
	dec    *zstd.Decoder
	src    io.ReadCloser
	hasSrc bool
}

func (d *decompressingReadCloser) Read(p []byte) (int, error) {
	return d.dec.Read(p)
}

func (d *decompressingReadCloser) Close() error {
	d.dec.Close()
	if d.hasSrc {
		return d.src.Close()
	}
	return nil
}

// DecompressingReader wraps src (zstd-compressed bytes) and returns an
// io.ReadCloser yielding the decompressed bytes. Closing the returned
// reader also closes src if src implements io.Closer.
func DecompressingReader(src io.Reader) (io.ReadCloser, error) {
	dec, err := zstd.NewReader(src)
	if err != nil {
		return nil, err
	}
	rc := &decompressingReadCloser{dec: dec}
	if c, ok := src.(io.ReadCloser); ok {
		rc.src = c
		rc.hasSrc = true
	}
	return rc, nil
}
