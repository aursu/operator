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

package validator

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"strings"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/sidecar/pkg/common"
)

// RenderedConfigFile is where the pod gets the configuration the Operator
// rendered for its revision: the volume "configuration" (fork note 27).
const RenderedConfigFile = "/tmp/minio-config/config.env"

// Validate copies the configuration the Operator rendered for the pod's
// revision to where MinIO reads it. The Operator has checked it already: it
// does not render a configuration without root credentials or with a value
// it cannot resolve. Neither the Tenant nor any other Secret is read here,
// so a pod that starts for any reason gets the configuration of its
// revision. The tenant name is not used any more; the flag stays so that
// the pod templates keep their arguments.
func Validate(_ string) {
	if err := CopyRenderedConfig(RenderedConfigFile, miniov2.CfgFile); err != nil {
		// Without the file MinIO would start without the tenant's configuration:
		// stop here, the init container fails and the kubelet runs it again.
		log.Println(err)
		log.Println("MinIO won't start")
		os.Exit(1)
	}
}

// CopyRenderedConfig copies the rendered configuration at src to dst in one
// step (common.WriteConfigFile).
func CopyRenderedConfig(src, dst string) error {
	contents, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("rendered configuration: %w", err)
	}
	if len(contents) == 0 {
		return fmt.Errorf("rendered configuration %s is empty", src)
	}
	return common.WriteConfigFile(dst, string(contents))
}

// ReadTmpConfig reads the seeded configuration from a tmp location
func ReadTmpConfig() (bool, bool, string, error) {
	file, err := os.Open("/tmp/minio-config/config.env")
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()

	rootUserFound := false
	rootPwdFound := false

	scanner := bufio.NewScanner(file)
	newFile := ""
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "MINIO_ROOT_USER") {
			rootUserFound = true
		}
		if strings.Contains(line, "MINIO_ACCESS_KEY") {
			rootUserFound = true
		}
		if strings.Contains(line, "MINIO_ROOT_PASSWORD") {
			rootPwdFound = true
		}
		if strings.Contains(line, "MINIO_SECRET_KEY") {
			rootPwdFound = true
		}
		// We don't allow users to set MINIO_ARGS
		if strings.Contains(line, "MINIO_ARGS") {
			log.Println("MINIO_ARGS in config file found. It will be ignored.")
			continue
		}
		newFile = newFile + line + "\n"
	}
	if err := scanner.Err(); err != nil {
		log.Fatal(err)
	}
	return rootUserFound, rootPwdFound, newFile, nil
}
