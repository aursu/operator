// This file is part of MinIO Operator
// Copyright (c) 2026 MinIO, Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <http://www.gnu.org/licenses/>.

package validator

import (
	"os"
	"path/filepath"
	"testing"
)

// The init container copies the configuration the Operator rendered, and
// fails when there is none (fork note 27).
func TestCopyRenderedConfig(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "rendered.env")
	dst := filepath.Join(dir, "config.env")
	content := "export MINIO_ROOT_USER=\"u\"\nexport MINIO_ROOT_PASSWORD=\"p\"\n"

	if err := CopyRenderedConfig(src, dst); err == nil {
		t.Fatal("no rendered configuration: want an error")
	}
	if err := os.WriteFile(src, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyRenderedConfig(src, dst); err == nil {
		t.Fatal("empty rendered configuration: want an error")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("%s written after an error: %v", dst, err)
	}

	if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyRenderedConfig(src, dst); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Errorf("copied %q, want %q", got, content)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, want 0644", info.Mode().Perm())
	}
}
