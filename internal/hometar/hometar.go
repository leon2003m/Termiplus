// Package hometar holds the rules for the entries of a home archive. The
// socket proxy applies them to every uploaded tar (internal/sockproxy), and
// the gateway applies them before it stores or restores a backup, so a stored
// backup never holds an entry that the proxy refuses on restore.
package hometar

import (
	"archive/tar"
	"fmt"
	"path"
	"strings"
)

// Checker checks the entries of one archive, in order. Use a new one per
// archive: it remembers the symlinks seen so far.
type Checker struct {
	symlinks map[string]bool
}

// Check refuses anything but regular files, directories, symlinks and hard
// links with clean relative names; nothing may be below an earlier symlink,
// and hard links may not point at or through one. It returns the header to
// write: without extended attributes (file capabilities, ACLs) and without
// setuid/setgid bits.
func (c *Checker) Check(h *tar.Header) (*tar.Header, error) {
	name, ok := CleanName(h.Name)
	if !ok {
		return nil, fmt.Errorf("archive entry %q not allowed", h.Name)
	}
	// Nothing may be written through a symlink that came earlier in the
	// same archive.
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if c.symlinks[dir] {
			return nil, fmt.Errorf("archive entry %q is below a symlink", h.Name)
		}
	}
	clean := &tar.Header{
		Name:    name,
		Mode:    h.Mode &^ 0o6000, // no setuid/setgid
		Uid:     h.Uid,
		Gid:     h.Gid,
		ModTime: h.ModTime,
		Format:  tar.FormatPAX,
	}
	switch h.Typeflag {
	case tar.TypeReg:
		clean.Typeflag, clean.Size = tar.TypeReg, h.Size
	case tar.TypeDir:
		clean.Typeflag = tar.TypeDir
	case tar.TypeSymlink:
		if h.Linkname == "" || strings.ContainsRune(h.Linkname, 0) {
			return nil, fmt.Errorf("archive symlink %q not allowed", h.Name)
		}
		clean.Typeflag, clean.Linkname = tar.TypeSymlink, h.Linkname
		if c.symlinks == nil {
			c.symlinks = map[string]bool{}
		}
		c.symlinks[name] = true
	case tar.TypeLink:
		target, ok := CleanName(h.Linkname)
		if !ok {
			return nil, fmt.Errorf("archive hard link %q not allowed", h.Name)
		}
		// A hard link to (or through) an earlier symlink would give a
		// second name for that symlink, which the check above does not
		// track.
		for t := target; t != "."; t = path.Dir(t) {
			if c.symlinks[t] {
				return nil, fmt.Errorf("archive hard link %q points at a symlink", h.Name)
			}
		}
		clean.Typeflag, clean.Linkname = tar.TypeLink, target
	default:
		return nil, fmt.Errorf("archive entry %q: type %q not allowed", h.Name, h.Typeflag)
	}
	return clean, nil
}

// CleanName accepts relative names without "..", "." or empty elements
// (a trailing slash on directories is fine) and returns them without it.
func CleanName(name string) (string, bool) {
	name = strings.TrimSuffix(name, "/")
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, 0) || strings.Contains(name, "\\") || path.Clean(name) != name {
		return "", false
	}
	for _, el := range strings.Split(name, "/") {
		if el == ".." || el == "." {
			return "", false
		}
	}
	return name, true
}
