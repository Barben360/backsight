package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// pg0 carries PostgreSQL and pgvector inside its own binary, as two
// tar.gz archives (theseus-rs' PostgreSQL build, whose top directory is
// postgresql-<version>-<target>/, and pgvector's, pgvector-<target>-pg18/),
// and extracts them only at its first `pg0 start`. That start puts the
// bundle's lib/ on LD_LIBRARY_PATH for its children, and from PostgreSQL
// 18.7 the bundle ships its own libreadline.so.8: initdb's `postgres -V`,
// run through /bin/sh, then dies where /bin/sh is bash linked to readline
// 8.3 (issue 412, reported as hindsightai/pg0#62). So on Linux backsight
// extracts both archives from the pinned pg0 itself, as pg0 0.18.1 does
// (extract_bundled_postgresql, install_pgvector), and never runs pg0.

// pg0BundleTarget is the theseus-rs target the Linux bundle is built for.
const pg0BundleTarget = "x86_64-unknown-linux-gnu"

// pg0SystemLibs are the bundle's libraries pg0 leaves out, so the system's
// are used: they need a newer glibc than pg0's baseline (is_newer_glibc_lib).
var pg0SystemLibs = []string{"libstdc++.so.6", "libcrypt.so.1", "libexpat.so.1"}

// pg0Bundle is one archive embedded in pg0: where its gzip stream starts.
type pg0Bundle struct {
	off int
	top string // the archive's first entry
}

// findPG0Bundles finds, in pg0's bytes, the gzip streams of the PostgreSQL
// archive whose top directory is postgresql-<version>-<target>/ and of
// pgvector's for that PostgreSQL major, pgvector-<target>-pg<major>/: the
// gzip members whose first tar entry is in it, exactly one of each (two
// would leave the choice to chance).
func findPG0Bundles(raw []byte, version string) (pg, vector pg0Bundle, err error) {
	major, _, _ := strings.Cut(version, ".")
	pgTop := "postgresql-" + version + "-" + pg0BundleTarget + "/"
	vecTop := "pgvector-" + pg0BundleTarget + "-pg" + major + "/"
	var pgs, vecs []pg0Bundle
	for i := 0; i < len(raw); i++ {
		j := bytes.Index(raw[i:], []byte{0x1f, 0x8b, 0x08})
		if j < 0 {
			break
		}
		i += j
		top, ok := firstTarEntry(raw[i:])
		switch {
		case !ok:
		case strings.HasPrefix(top, pgTop):
			pgs = append(pgs, pg0Bundle{off: i, top: top})
		case strings.HasPrefix(top, vecTop):
			vecs = append(vecs, pg0Bundle{off: i, top: top})
		}
	}
	for _, c := range []struct {
		found []pg0Bundle
		what  string
	}{{pgs, "PostgreSQL " + version + " bundle (" + strings.TrimSuffix(pgTop, "/") + ")"}, {vecs, "pgvector bundle (" + strings.TrimSuffix(vecTop, "/") + ")"}} {
		switch len(c.found) {
		case 0:
			return pg, vector, fmt.Errorf("no %s in it", c.what)
		case 1:
		default:
			return pg, vector, fmt.Errorf("%d of the %s in it", len(c.found), c.what)
		}
	}
	return pgs[0], vecs[0], nil
}

// firstTarEntry is the name of the first entry of the tar.gz stream at the
// start of b, when b starts one.
func firstTarEntry(b []byte) (string, bool) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return "", false
	}
	zr.Multistream(false)
	h, err := tar.NewReader(zr).Next()
	if err != nil {
		return "", false
	}
	return h.Name, true
}

// tarAt is the tar reader of the bundle at b.off in raw.
func tarAt(raw []byte, b pg0Bundle) (*tar.Reader, error) {
	zr, err := gzip.NewReader(bytes.NewReader(raw[b.off:]))
	if err != nil {
		return nil, err
	}
	zr.Multistream(false)
	return tar.NewReader(zr), nil
}

// extractPG0 extracts pg0's PostgreSQL (version, as its directory under
// ~/.pg0/installation names it) and pgvector from the pg0 binary at pg0
// into dst, which must not exist yet, as pg0 0.18.1 would: the PostgreSQL
// archive without its top directory and without pg0SystemLibs, every file
// of bin/ and lib/ 0755, then pgvector's libraries into lib/ (0755) and
// its vector.control and vector--*.sql into share/extension/.
//
// Every write, link and chmod goes through an os.Root on dst, so none
// lands outside it whatever the links already extracted say; and a
// symbolic link must point within its own directory or below (the
// bundle's only point to a sibling library), so no chain of them climbs.
func extractPG0(ctx context.Context, pg0, version, dst string) error {
	raw, err := os.ReadFile(pg0)
	if err != nil {
		return err
	}
	pg, vector, err := findPG0Bundles(raw, version)
	if err != nil {
		return fmt.Errorf("%s: %w", pg0, err)
	}
	if err := os.Mkdir(dst, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tr, err := tarAt(raw, pg)
	if err != nil {
		return err
	}
	if err := extractPostgresTar(ctx, tr, root); err != nil {
		return fmt.Errorf("extracting PostgreSQL from %s: %w", pg0, err)
	}
	for _, d := range []string{"bin", "lib"} {
		entries, err := readRootDir(root, d)
		if errors.Is(err, fs.ErrNotExist) {
			continue // what is missing is named after the extraction
		}
		if err != nil {
			return fmt.Errorf("extracting PostgreSQL from %s: %w", pg0, err)
		}
		for _, e := range entries {
			if e.Type().IsRegular() {
				if err := root.Chmod(path.Join(d, e.Name()), 0o755); err != nil {
					return err
				}
			}
		}
	}
	if tr, err = tarAt(raw, vector); err != nil {
		return err
	}
	if err := extractVectorTar(ctx, tr, root); err != nil {
		return fmt.Errorf("extracting pgvector from %s: %w", pg0, err)
	}
	return nil
}

// readRootDir lists dir in root, which must be a directory there, not a
// link to one.
func readRootDir(root *os.Root, dir string) ([]fs.DirEntry, error) {
	fi, err := root.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	f, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.ReadDir(-1)
}

// bundlePath is the tar entry name below the archive's top directory,
// "" for the top directory itself; an absolute name or one that climbs
// out is an error.
func bundlePath(name string) (string, error) {
	clean := path.Clean(strings.TrimPrefix(name, "./"))
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("entry %q leaves the archive", name)
	}
	_, rest, _ := strings.Cut(clean, "/")
	if rest == "" {
		return "", nil
	}
	if r := path.Clean(rest); r == ".." || strings.HasPrefix(r, "../") {
		return "", fmt.Errorf("entry %q leaves the archive", name)
	}
	return rest, nil
}

// extractPostgresTar writes the PostgreSQL archive's entries in root.
func extractPostgresTar(ctx context.Context, tr *tar.Reader, root *os.Root) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := bundlePath(h.Name)
		if err != nil {
			return err
		}
		if rel == "" {
			continue
		}
		if path.Dir(rel) == "lib" && hasAnyPrefix(path.Base(rel), pg0SystemLibs) {
			continue
		}
		if err := root.MkdirAll(path.Dir(rel), 0o755); err != nil {
			return outside(h.Name, err)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(rel, 0o755); err != nil {
				return outside(h.Name, err)
			}
		case tar.TypeLink:
			target, err := bundlePath(h.Linkname)
			if err != nil || target == "" {
				return fmt.Errorf("hard link %q to %q: outside the archive", h.Name, h.Linkname)
			}
			_ = root.Remove(rel)
			if err := root.Link(target, rel); err != nil {
				return outside(h.Name, err)
			}
		case tar.TypeSymlink:
			if !localLink(h.Linkname) {
				return fmt.Errorf("symbolic link %q to %q: outside the archive (a link must point within its own directory)", h.Name, h.Linkname)
			}
			_ = root.Remove(rel)
			if err := root.Symlink(h.Linkname, rel); err != nil {
				return outside(h.Name, err)
			}
		case tar.TypeReg:
			if err := writeEntry(tr, root, rel, os.FileMode(h.Mode)&0o755); err != nil {
				return outside(h.Name, err)
			}
		default:
			return fmt.Errorf("entry %q: unexpected type %q", h.Name, h.Typeflag)
		}
	}
}

// extractVectorTar puts pgvector's libraries into lib/ and its control
// and SQL files into share/extension/ of root, whatever their directory in
// the archive (install_pgvector).
func extractVectorTar(ctx context.Context, tr *tar.Reader, root *os.Root) error {
	found := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Base(h.Name)
		var p string
		mode := os.FileMode(h.Mode) & 0o755
		switch {
		case strings.HasSuffix(name, ".so"):
			p, mode = path.Join("lib", name), 0o755
		case name == "vector.control" || strings.HasPrefix(name, "vector--"):
			p = path.Join("share", "extension", name)
			found = found || name == "vector.control"
		default:
			continue
		}
		if err := root.MkdirAll(path.Dir(p), 0o755); err != nil {
			return outside(h.Name, err)
		}
		if err := writeEntry(tr, root, p, mode); err != nil {
			return outside(h.Name, err)
		}
	}
	if !found {
		return errors.New("no vector.control in the pgvector archive")
	}
	return nil
}

// writeEntry writes r to a new file p in root with mode (a symlink in its
// place is replaced, never followed).
func writeEntry(r io.Reader, root *os.Root, p string, mode os.FileMode) error {
	_ = root.Remove(p)
	f, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Chmod(p, mode) // the umask's bits back
}

// localLink: a symbolic link's text names a path within the link's own
// directory or below it: relative, no "..".
func localLink(target string) bool {
	if target == "" || path.IsAbs(target) || filepath.IsAbs(target) || strings.ContainsRune(target, '\\') {
		return false
	}
	return !slices.Contains(strings.Split(target, "/"), "..")
}

// outside is an entry's error, said as an escape when the root refused
// to follow a path out of the extraction.
func outside(name string, err error) error {
	if strings.Contains(err.Error(), "escapes from parent") {
		return fmt.Errorf("entry %q: outside the archive: %w", name, err)
	}
	return fmt.Errorf("entry %q: %w", name, err)
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
