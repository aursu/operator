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

package statefulsets

import "testing"

func TestResolveSidecarImage(t *testing.T) {
	cases := []struct {
		name       string
		override   string
		releaseTag string
		wantImage  string
		wantSource string
		wantErr    bool
	}{
		{
			name:       "override wins over the release",
			override:   "registry.example/sidecar:test",
			releaseTag: "v7.1.1-aursu.3",
			wantImage:  "registry.example/sidecar:test",
			wantSource: SidecarImageEnv,
		},
		{
			name:       "override on a development build",
			override:   "minio/operator-sidecar:noop",
			releaseTag: "(no tag)",
			wantImage:  "minio/operator-sidecar:noop",
			wantSource: SidecarImageEnv,
		},
		{
			name:       "release build takes its own sidecar",
			releaseTag: "v7.1.1-aursu.3",
			wantImage:  "ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.3",
			wantSource: "operator release v7.1.1-aursu.3",
		},
		{
			name:       "development build without override",
			releaseTag: "(no tag)",
			wantErr:    true,
		},
		{
			name:       "upstream tag format",
			releaseTag: "v7.1.1",
			wantErr:    true,
		},
		{
			name:       "git describe output past a tag",
			releaseTag: "v7.1.1-aursu.3-2-g9a50f405",
			wantErr:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			image, source, err := ResolveSidecarImage(tc.override, tc.releaseTag)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("no error, image %q", image)
				}
				if image != "" {
					t.Errorf("image = %q with an error, want empty", image)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if image != tc.wantImage {
				t.Errorf("image = %q, want %q", image, tc.wantImage)
			}
			if source != tc.wantSource {
				t.Errorf("source = %q, want %q", source, tc.wantSource)
			}
		})
	}
}
