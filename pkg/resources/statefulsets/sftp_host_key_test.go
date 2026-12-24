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

import (
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// A tenant without TLS that mounts the SFTP host key through
// additionalVolumes passes Validate, and its MinIO container gets the key at
// the path the --sftp argument names (fork note 80).
func TestNewPool_SFTPHostKeyFromAdditionalVolume(t *testing.T) {
	t.Setenv(SidecarImageEnv, "example.com/operator-sidecar:test")
	on, off := true, false
	pool := miniov2.Pool{
		Name: "pool-0", Servers: 4, VolumesPerServer: 1,
		VolumeClaimTemplate: &corev1.PersistentVolumeClaim{Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			},
		}},
	}
	tenant := &miniov2.Tenant{Spec: miniov2.TenantSpec{
		Image:           "minio:v1",
		Configuration:   &corev1.LocalObjectReference{Name: "t1-env-configuration"},
		Pools:           []miniov2.Pool{pool},
		RequestAutoCert: &off,
		Features:        &miniov2.Features{EnableSFTP: &on},
		AdditionalVolumes: []corev1.Volume{{Name: "sftp-host-key", VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: "sftp-host-key", Items: []corev1.KeyToPath{{Key: "ssh-privatekey", Path: "private.key"}}},
		}}},
		AdditionalVolumeMounts: []corev1.VolumeMount{{Name: "sftp-host-key", MountPath: miniov2.MinIOCertPath, ReadOnly: true}},
	}}
	tenant.Name, tenant.Namespace = "t1", "ns"
	tenant.EnsureDefaults()
	if err := tenant.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}

	ss := NewPool(&NewPoolArgs{Tenant: tenant, Pool: &pool, PoolStatus: &miniov2.PoolStatus{}, ServiceName: "t1-hl"})
	minio := ss.Spec.Template.Spec.Containers[0]
	if args := strings.Join(minio.Args, " "); !strings.Contains(args, "ssh-private-key=/tmp/certs/private.key") {
		t.Fatalf("minio args %q name no host key", args)
	}
	for _, m := range minio.VolumeMounts {
		if m.MountPath == miniov2.MinIOCertPath && m.Name == "sftp-host-key" {
			return
		}
	}
	t.Fatalf("no mount of sftp-host-key at %s: %v", miniov2.MinIOCertPath, minio.VolumeMounts)
}
