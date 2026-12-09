package testtool

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// PG0Tools are the programs a fake pg0's PostgreSQL bundle holds: the ones
// the native runtime runs.
var PG0Tools = []string{"initdb", "postgres", "pg_ctl", "pg_controldata", "psql", "pg_dump", "pg_restore", "pg_isready", "dropdb", "createdb"}

// TarEntry is one entry of a fake bundle: a directory (Dir), a hard link
// (Link, to another entry's name), a symbolic link (Symlink) or a file.
type TarEntry struct {
	Name    string
	Body    string
	Mode    int64
	Dir     bool
	Link    string
	Symlink string
}

// TarGz is entries as a tar.gz stream (it panics on an entry tar refuses:
// a broken fixture).
func TarGz(entries []TarEntry) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.Name, Mode: e.Mode, Size: int64(len(e.Body)), Typeflag: tar.TypeReg}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		switch {
		case e.Dir:
			h.Typeflag, h.Size, h.Mode = tar.TypeDir, 0, 0o755
		case e.Link != "":
			h.Typeflag, h.Size, h.Linkname = tar.TypeLink, 0, e.Link
		case e.Symlink != "":
			h.Typeflag, h.Size, h.Linkname = tar.TypeSymlink, 0, e.Symlink
		}
		if err := tw.WriteHeader(h); err != nil {
			panic(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.Body)); err != nil {
				panic(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// PG0Bundle is a fake of pg0's embedded PostgreSQL archive for version
// (theseus-rs' layout: one top directory): every PG0Tools program (0644 in
// the archive: pg0 makes bin/ executable), libpq and a symbolic link to it
// (not on Windows), a library pg0 leaves to the system (libstdc++), and a
// timezone file with a hard link to it.
func PG0Bundle(version string) []byte {
	top := "postgresql-" + version + "-x86_64-unknown-linux-gnu/"
	entries := []TarEntry{{Name: top, Dir: true}, {Name: top + "bin/", Dir: true}}
	for _, b := range PG0Tools {
		entries = append(entries, TarEntry{Name: top + "bin/" + b, Body: "#!/bin/sh\n# " + b + " " + version + "\n"})
	}
	entries = append(entries, TarEntry{Name: top + "lib/libpq.so.5.18", Body: "libpq " + version})
	if runtime.GOOS != "windows" { // a symbolic link needs a privilege there
		entries = append(entries, TarEntry{Name: top + "lib/libpq.so.5", Symlink: "libpq.so.5.18"})
	}
	return TarGz(append(entries,
		TarEntry{Name: top + "lib/libstdc++.so.6", Body: "needs a newer glibc"},
		TarEntry{Name: top + "lib/libreadline.so.8", Body: "readline 8.2"},
		TarEntry{Name: top + "share/timezone/Europe/Sarajevo", Body: "TZif"},
		TarEntry{Name: top + "share/timezone/Europe/Skopje", Link: top + "share/timezone/Europe/Sarajevo"},
	))
}

// VectorBundle is a fake of pg0's embedded pgvector archive: its library,
// control file and SQL scripts in their build directories, and a README
// pg0 leaves out.
func VectorBundle() []byte {
	top := "pgvector-x86_64-unknown-linux-gnu-pg18/"
	return TarGz([]TarEntry{
		{Name: top, Dir: true},
		{Name: top + "lib/vector.so", Body: "vector 0.8.7"},
		{Name: top + "share/extension/vector.control", Body: "default_version = '0.8.7'\n"},
		{Name: top + "share/extension/vector--0.8.7.sql", Body: "CREATE TYPE vector;\n"},
		{Name: top + "README.md", Body: "pgvector"},
	})
}

// PG0Binary is a fake pg0 executable: code bytes around the bundles, as
// Rust's include_bytes! lays them out, and a stray gzip magic number
// that starts no archive.
func PG0Binary(bundles ...[]byte) []byte {
	b := []byte("\x7fELF fake pg0\x00\x1f\x8b\x08 not a gzip stream \x00")
	for _, x := range bundles {
		b = append(b, x...)
		b = append(b, []byte("\x00rodata between the bundles\x00")...)
	}
	return b
}

// WritePG0 writes a fake pg0 binary holding bundles to path (none:
// PostgreSQL version's and pgvector's).
func WritePG0(t testing.TB, path, version string, bundles ...[]byte) {
	t.Helper()
	if len(bundles) == 0 {
		bundles = [][]byte{PG0Bundle(version), VectorBundle()}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, PG0Binary(bundles...), 0o755); err != nil {
		t.Fatal(err)
	}
}
