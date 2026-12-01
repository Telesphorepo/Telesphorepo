package format

import (
	"archive/tar"
	"errors"
	"io"
)

// Bounds of reading the metadata out of an uploaded archive (an npm tarball, a .crate, a PyPI
// sdist): what the tar stream may decompress to, and how many entries it may hold, before the
// file is found. A real package stays far below both; a decompression bomb stops at them instead
// of costing minutes of CPU.
const (
	MaxArchiveBytes   = 2 << 30 // decompressed bytes
	MaxArchiveEntries = 100_000
)

// ErrArchiveTooLarge is the error of an archive past the bounds.
var ErrArchiveTooLarge = errors.New("the archive decompresses to more than 2 GiB or holds more than 100,000 files")

// BoundedTar reads the tar stream of r, which a decompressor yields, within MaxArchiveBytes and
// MaxArchiveEntries: Next answers ErrArchiveTooLarge past them.
type BoundedTar struct {
	lr *io.LimitedReader
	tr *tar.Reader
	n  int
}

// NewBoundedTar starts reading the tar stream of r.
func NewBoundedTar(r io.Reader) *BoundedTar {
	lr := &io.LimitedReader{R: r, N: MaxArchiveBytes + 1}
	return &BoundedTar{lr: lr, tr: tar.NewReader(lr)}
}

// Next returns the header of the next entry, as tar.Reader.Next.
func (b *BoundedTar) Next() (*tar.Header, error) {
	if b.n++; b.n > MaxArchiveEntries {
		return nil, ErrArchiveTooLarge
	}
	h, err := b.tr.Next()
	if b.lr.N <= 0 {
		return nil, ErrArchiveTooLarge
	}
	return h, err
}

// Read reads the current entry, as tar.Reader.Read.
func (b *BoundedTar) Read(p []byte) (int, error) {
	n, err := b.tr.Read(p)
	if b.lr.N <= 0 {
		return n, ErrArchiveTooLarge
	}
	return n, err
}
