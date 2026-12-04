// This file is part of MinIO Operator
// Copyright (c) 2024 MinIO, Inc.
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

import (
	"fmt"
	"os"
	"regexp"
	"sync"

	"github.com/minio/operator/pkg"
)

const (
	// SidecarImageRepository is where the fork publishes the sidecar image. A release
	// publishes it under the same tag as the operator image, or publishes neither.
	SidecarImageRepository = "ghcr.io/aursu/minio/operator-sidecar"
	// SidecarImageEnv names the variable that sets the sidecar image explicitly.
	SidecarImageEnv = "OPERATOR_SIDECAR_IMAGE"
)

// forkReleaseTag matches the fork's release tags: v<upstream version>-aursu.<N>.
var forkReleaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+-aursu\.[0-9]+$`)

var (
	sidecarImage  string
	sidecarSource string
	sidecarErr    error
	sidecarOnce   sync.Once
)

// ResolveSidecarImage picks the image of the init container and the sidecar of tenant
// pods. An image set explicitly (override) wins. Otherwise a release build of the
// operator takes the sidecar of its own release. Any other build - a development build,
// or a tag not in the fork's format - has no sidecar of its own and needs the override:
// any image chosen for it here would be an older sidecar, without the fixes of this
// build. It returns the image and where it came from.
func ResolveSidecarImage(override, releaseTag string) (image, source string, err error) {
	if override != "" {
		return override, SidecarImageEnv, nil
	}
	if forkReleaseTag.MatchString(releaseTag) {
		return SidecarImageRepository + ":" + releaseTag, "operator release " + releaseTag, nil
	}
	return "", "", fmt.Errorf("%s is not set, and this operator build (tag %q) is not a release, so it has no sidecar image of its own", SidecarImageEnv, releaseTag)
}

// SidecarImage returns the sidecar image of this operator process, resolved once from
// the environment and the build's release tag, and where it came from. StartOperator
// calls it first and stops on an error.
func SidecarImage() (image, source string, err error) {
	sidecarOnce.Do(func() {
		sidecarImage, sidecarSource, sidecarErr = ResolveSidecarImage(os.Getenv(SidecarImageEnv), pkg.ReleaseTag)
	})
	return sidecarImage, sidecarSource, sidecarErr
}

// getSidecarImage returns the sidecar image. StartOperator stops the operator when there
// is none, so an error here means that check was skipped.
func getSidecarImage() string {
	image, _, err := SidecarImage()
	if err != nil {
		panic(err)
	}
	return image
}
