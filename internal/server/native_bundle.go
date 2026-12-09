package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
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
// pgvector's: each the first gzip member whose first tar entry is in it.
func findPG0Bundles(raw []byte, version string) (pg, vector pg0Bundle, err error) {
	pgTop := "postgresql-" + version + "-" + pg0BundleTarget + "/"
	vecPrefix := "pgvector-" + pg0BundleTarget + "-"
	pg.off, vector.off = -1, -1
	for i := 0; i < len(raw) && (pg.off < 0 || vector.off < 0); i++ {
		j := bytes.Index(raw[i:], []byte{0x1f, 0x8b, 0x08})
		if j < 0 {
			break
		}
		i += j
		top, ok := firstTarEntry(raw[i:])
		switch {
		case !ok:
		case strings.HasPrefix(top, pgTop) && pg.off < 0:
			pg = pg0Bundle{off: i, top: top}
		case strings.HasPrefix(top, vecPrefix) && vector.off < 0:
			vector = pg0Bundle{off: i, top: top}
		}
	}
	if pg.off < 0 {
		return pg, vector, fmt.Errorf("no PostgreSQL %s bundle (%s) in it", version, strings.TrimSuffix(pgTop, "/"))
	}
	if vector.off < 0 {
		return pg, vector, fmt.Errorf("no pgvector bundle (%s*) in it", vecPrefix)
	}
	return pg, vector, nil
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
	tr, err := tarAt(raw, pg)
	if err != nil {
		return err
	}
	if err := extractPostgresTar(ctx, tr, dst); err != nil {
		return fmt.Errorf("extracting PostgreSQL from %s: %w", pg0, err)
	}
	for _, d := range []string{"bin", "lib"} {
		entries, err := os.ReadDir(filepath.Join(dst, d))
		if errors.Is(err, os.ErrNotExist) {
			continue // what is missing is named after the extraction
		}
		if err != nil {
			return fmt.Errorf("extracting PostgreSQL from %s: %w", pg0, err)
		}
		for _, e := range entries {
			if e.Type().IsRegular() {
				if err := os.Chmod(filepath.Join(dst, d, e.Name()), 0o755); err != nil {
					return err
				}
			}
		}
	}
	if tr, err = tarAt(raw, vector); err != nil {
		return err
	}
	if err := extractVectorTar(ctx, tr, dst); err != nil {
		return fmt.Errorf("extracting pgvector from %s: %w", pg0, err)
	}
	return nil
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

// extractPostgresTar writes the PostgreSQL archive's entries under dst.
func extractPostgresTar(ctx context.Context, tr *tar.Reader, dst string) error {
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
		p := filepath.Join(dst, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeLink:
			target, err := bundlePath(h.Linkname)
			if err != nil || target == "" {
				return fmt.Errorf("hard link %q to %q: outside the archive", h.Name, h.Linkname)
			}
			_ = os.Remove(p)
			if err := os.Link(filepath.Join(dst, filepath.FromSlash(target)), p); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if t := path.Join(path.Dir(rel), h.Linkname); path.IsAbs(h.Linkname) || t == ".." || strings.HasPrefix(t, "../") {
				return fmt.Errorf("symbolic link %q to %q: outside the archive", h.Name, h.Linkname)
			}
			_ = os.Remove(p)
			if err := os.Symlink(h.Linkname, p); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := writeEntry(tr, p, os.FileMode(h.Mode)&0o777); err != nil {
				return err
			}
		default:
			return fmt.Errorf("entry %q: unexpected type %q", h.Name, h.Typeflag)
		}
	}
}

// extractVectorTar puts pgvector's libraries into dst/lib and its control
// and SQL files into dst/share/extension, whatever their directory in the
// archive (install_pgvector).
func extractVectorTar(ctx context.Context, tr *tar.Reader, dst string) error {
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
		mode := os.FileMode(h.Mode) & 0o777
		switch {
		case strings.HasSuffix(name, ".so"):
			p, mode = filepath.Join(dst, "lib", name), 0o755
		case name == "vector.control" || strings.HasPrefix(name, "vector--"):
			p = filepath.Join(dst, "share", "extension", name)
			found = found || name == "vector.control"
		default:
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := writeEntry(tr, p, mode); err != nil {
			return err
		}
	}
	if !found {
		return errors.New("no vector.control in the pgvector archive")
	}
	return nil
}

// writeEntry writes r to a new file p with mode (a symlink in its place is
// replaced, never followed).
func writeEntry(r io.Reader, p string, mode os.FileMode) error {
	_ = os.Remove(p)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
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
	return os.Chmod(p, mode) // the umask's bits back
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
