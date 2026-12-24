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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// SFTP needs the TLS private key as its host key (fork note 72).
func TestTenant_ValidateSFTP(t *testing.T) {
	on, off := true, false
	external := []*LocalCertificateReference{{Name: "tenant-tls"}}
	// A pool that Validate accepts, so that a case without an error passes
	// every check of Validate, not only the SFTP one (fork note 77).
	pool := Pool{
		Name:             "pool-0",
		Servers:          4,
		VolumesPerServer: 1,
		VolumeClaimTemplate: &corev1.PersistentVolumeClaim{Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			},
		}},
	}
	tests := []struct {
		name       string
		sftp       *bool
		autoCert   *bool
		externalTL []*LocalCertificateReference
		wantErr    bool
	}{
		{name: "sftp unset", sftp: nil, autoCert: &off},
		{name: "sftp off, no tls", sftp: &off, autoCert: &off},
		{name: "sftp on, autocert by default", sftp: &on, autoCert: nil},
		{name: "sftp on, autocert", sftp: &on, autoCert: &on},
		{name: "sftp on, external certificate", sftp: &on, autoCert: &off, externalTL: external},
		{name: "sftp on, no tls", sftp: &on, autoCert: &off, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tenant := &Tenant{Spec: TenantSpec{
				Pools:              []Pool{pool},
				Configuration:      &corev1.LocalObjectReference{Name: "tenant-env"},
				RequestAutoCert:    tt.autoCert,
				ExternalCertSecret: tt.externalTL,
				Features:           &Features{EnableSFTP: tt.sftp},
			}}
			if err := tenant.validateSFTP(); (err != nil) != tt.wantErr {
				t.Fatalf("validateSFTP() error = %v, wantErr %v", err, tt.wantErr)
			}
			err := tenant.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "features.enableSFTP needs TLS") {
				t.Fatalf("Validate() refused for another reason: %v", err)
			}
		})
	}
}
