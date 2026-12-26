package hometar

import (
	"errors"
	"io"
)

// ErrTruncated means that a tar ended without its end marker (two zero blocks where a
// header is due), so entries may be missing. archive/tar takes such an end for
// a normal one.
var ErrTruncated = errors.New("the home archive is incomplete: it has no end marker")

// NeedMore returns a reader for tar.NewReader that reports the end of r as
// ErrTruncated. tar.Reader returns io.EOF itself after a complete end marker,
// without reading on; every io.EOF that comes from the stream is therefore too
// early.
func NeedMore(r io.Reader) io.Reader { return needMore{r} }

type needMore struct{ r io.Reader }

func (n needMore) Read(p []byte) (int, error) {
	k, err := n.r.Read(p)
	if errors.Is(err, io.EOF) {
		err = ErrTruncated
		if k > 0 {
			err = nil // the next read reports it, if there is one
		}
	}
	return k, err
}
