// Copyright (C) 2026, MinIO, Inc.
//
// This code is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License, version 3,
// as published by the Free Software Foundation.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License, version 3,
// along with this program.  If not, see <http://www.gnu.org/licenses/>

package v2

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// writeTarGz writes a gzipped tar with one regular file per name.
func writeTarGz(t *testing.T, path string, names ...string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		body := []byte("content of " + name)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtractTarMissingFiles(t *testing.T) {
	assets := []string{"opt/bin/minio", "opt/bin/minio.sha256sum", "opt/bin/minio.minisig"}

	t.Run("all files present", func(t *testing.T) {
		dir := t.TempDir() + "/"
		writeTarGz(t, filepath.Join(dir, "layer.tar.gz"), assets...)
		if err := ExtractTar(assets, dir, "layer.tar.gz"); err != nil {
			t.Fatalf("ExtractTar: %v", err)
		}
		for _, name := range []string{"minio", "minio.sha256sum", "minio.minisig"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Errorf("%s not extracted: %v", name, err)
			}
		}
	})

	t.Run("signature missing", func(t *testing.T) {
		dir := t.TempDir() + "/"
		writeTarGz(t, filepath.Join(dir, "layer.tar.gz"), assets[:2]...)
		err := ExtractTar(assets, dir, "layer.tar.gz")
		if !errors.Is(err, ErrTarFilesMissing) {
			t.Fatalf("got %v, want an error wrapping ErrTarFilesMissing", err)
		}
	})

	t.Run("not a gzip file is another error", func(t *testing.T) {
		dir := t.TempDir() + "/"
		if err := os.WriteFile(filepath.Join(dir, "layer.tar.gz"), []byte("not gzip"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := ExtractTar(assets, dir, "layer.tar.gz")
		if err == nil || errors.Is(err, ErrTarFilesMissing) {
			t.Fatalf("got %v, want an error other than ErrTarFilesMissing", err)
		}
	})
}
