package sockproxy

import (
	"archive/tar"
	"errors"
	"io"

	"termiplus/internal/hometar"
)

// Home archives. The gateway reads a home as a tar from an archive helper
// (GET /containers/ot-a-.../archive?path=/home/user) for downloads, snapshots
// and archiving departed users, and writes one back (PUT, same path) to
// restore it. Docker extracts inside the helper's filesystem view, so nothing
// lands outside the container; on top of that, every uploaded tar is rewritten
// here entry by entry and only plain content passes.

// filterHomeTar copies the tar stream in to out. The rules for its entries are
// in hometar.Checker, which the gateway shares. A refused entry ends the
// stream with a denial, and so does a missing end marker; entries before it have
// already been passed on.
func filterHomeTar(in io.Reader, out io.Writer) error {
	tr := tar.NewReader(hometar.NeedMore(in))
	tw := tar.NewWriter(out)
	var rules hometar.Checker
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tw.Close()
		}
		if err != nil {
			return deny("archive: %v", err)
		}
		clean, err := rules.Check(h)
		if err != nil {
			return deny("%v", err)
		}
		if err := tw.WriteHeader(clean); err != nil {
			return err
		}
		if clean.Typeflag == tar.TypeReg {
			if _, err := io.Copy(tw, tr); err != nil {
				return err
			}
		}
	}
}
