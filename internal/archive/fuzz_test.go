package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// seedTar is a tar with one entry of the given name.
func seedTar(name string) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	_ = w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	_, _ = w.Write([]byte("ok"))
	_ = w.Close()
	return b.Bytes()
}

func gzipped(data []byte) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write(data)
	_ = w.Close()
	return b.Bytes()
}

// What arrives from another machine never writes outside its folder nor past the limits.
func fuzzExtract(f *testing.F, seeds [][]byte, unpack func(io.Reader, string, int64) error) {
	const maxBytes, maxEntries = 1 << 16, 100
	old := MaxEntries
	MaxEntries = maxEntries
	f.Cleanup(func() { MaxEntries = old })
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		root := t.TempDir()
		err := unpack(bytes.NewReader(data), filepath.Join(root, "dest"), maxBytes)
		if top, rerr := os.ReadDir(root); rerr != nil || len(top) > 1 || len(top) == 1 && top[0].Name() != "dest" {
			t.Fatalf("something was written outside the destination: %v %v (%v)", top, rerr, err)
		}
		var total int64
		files := 0
		_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, werr error) error {
			if werr == nil && !d.IsDir() {
				files++
				if info, ierr := d.Info(); ierr == nil {
					total += info.Size()
				}
			}
			return nil
		})
		if total > maxBytes || files > maxEntries {
			t.Fatalf("limits exceeded: %d bytes in %d files", total, files)
		}
	})
}

func FuzzUnpack(f *testing.F) {
	fuzzExtract(f, [][]byte{seedTar("a/b.txt"), seedTar("../escape"), seedTar("/absolute")}, Unpack)
}

func FuzzUnpackGzip(f *testing.F) {
	fuzzExtract(f, [][]byte{gzipped(seedTar("a/b.txt")), gzipped(seedTar("../escape"))}, UnpackGzip)
}
