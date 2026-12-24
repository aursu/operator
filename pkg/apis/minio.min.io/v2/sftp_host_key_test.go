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

package v2

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// Without TLS, SFTP is accepted when the tenant mounts the host key itself
// at /tmp/certs or /tmp/certs/private.key, with as many additional volumes
// as mounts (fork note 80).
func TestTenant_ValidateSFTPHostKeyVolume(t *testing.T) {
	on, off := true, false
	keyVolume := corev1.Volume{Name: "sftp-host-key", VolumeSource: corev1.VolumeSource{
		Secret: &corev1.SecretVolumeSource{SecretName: "sftp-host-key"},
	}}
	otherVolume := corev1.Volume{Name: "other", VolumeSource: corev1.VolumeSource{
		EmptyDir: &corev1.EmptyDirVolumeSource{},
	}}
	tests := []struct {
		name    string
		volumes []corev1.Volume
		mounts  []corev1.VolumeMount
		wantErr bool
	}{
		{name: "no volume", wantErr: true},
		{
			name:    "at the certificates directory",
			volumes: []corev1.Volume{keyVolume},
			mounts:  []corev1.VolumeMount{{Name: "sftp-host-key", MountPath: "/tmp/certs"}},
		},
		{
			name:    "at the certificates directory, trailing slash",
			volumes: []corev1.Volume{keyVolume},
			mounts:  []corev1.VolumeMount{{Name: "sftp-host-key", MountPath: "/tmp/certs/"}},
		},
		{
			name:    "at the key's path",
			volumes: []corev1.Volume{keyVolume},
			mounts:  []corev1.VolumeMount{{Name: "sftp-host-key", MountPath: "/tmp/certs/private.key", SubPath: "private.key"}},
		},
		{
			name:    "elsewhere",
			volumes: []corev1.Volume{keyVolume},
			mounts:  []corev1.VolumeMount{{Name: "sftp-host-key", MountPath: "/etc/sftp"}},
			wantErr: true,
		},
		{
			name:    "counts differ: nothing is mounted",
			volumes: []corev1.Volume{keyVolume, otherVolume},
			mounts:  []corev1.VolumeMount{{Name: "sftp-host-key", MountPath: "/tmp/certs"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tenant := &Tenant{Spec: TenantSpec{
				Configuration:          &corev1.LocalObjectReference{Name: "tenant-env"},
				RequestAutoCert:        &off,
				Features:               &Features{EnableSFTP: &on},
				AdditionalVolumes:      tt.volumes,
				AdditionalVolumeMounts: tt.mounts,
			}}
			if err := tenant.validateSFTP(); (err != nil) != tt.wantErr {
				t.Fatalf("validateSFTP() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
