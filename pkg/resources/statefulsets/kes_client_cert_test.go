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
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	corev1 "k8s.io/api/core/v1"
)

// The keys NewPool takes from an external KES client certificate depend on
// the Secret's type only, with or without an external KES server
// certificate; before fork note 77 the third type compared the KES server
// certificate's type and panicked when it was not set.
func TestNewPool_KESClientCertKeys(t *testing.T) {
	t.Setenv(SidecarImageEnv, "example.com/operator-sidecar:test")
	want := map[string][2]string{
		"":                         {"public.crt", "private.key"},
		"kubernetes.io/tls":        {"tls.crt", "tls.key"},
		"cert-manager.io/v1alpha2": {"tls.crt", "tls.key"},
		"cert-manager.io/v1":       {"tls.crt", "tls.key"},
	}
	kesServerCerts := map[string]*miniov2.LocalCertificateReference{
		"AutoCert KES certificate": nil,
		"external KES certificate": {Name: "kes-tls", Type: "kubernetes.io/tls"},
	}
	for certType, keys := range want {
		for kesName, kesCert := range kesServerCerts {
			t.Run(kesName+"/"+certType, func(t *testing.T) {
				pool := miniov2.Pool{Name: "pool-0", Servers: 4, VolumesPerServer: 2}
				tenant := &miniov2.Tenant{Spec: miniov2.TenantSpec{
					Image:                    "minio:v1",
					Configuration:            &corev1.LocalObjectReference{Name: "t1-env-configuration"},
					Pools:                    []miniov2.Pool{pool},
					KES:                      &miniov2.KESConfig{ExternalCertSecret: kesCert},
					ExternalClientCertSecret: &miniov2.LocalCertificateReference{Name: "minio-kes-client", Type: certType},
				}}
				tenant.Name, tenant.Namespace = "t1", "ns"
				tenant.EnsureDefaults()

				ss := NewPool(&NewPoolArgs{Tenant: tenant, Pool: &pool, PoolStatus: &miniov2.PoolStatus{}, ServiceName: "t1-hl"})

				items := clientCertItems(ss.Spec.Template.Spec.Volumes, "minio-kes-client")
				if len(items) != 2 {
					t.Fatalf("client certificate items %v, want 2", items)
				}
				got := map[string]string{}
				for _, item := range items {
					got[item.Path] = item.Key
				}
				if got["client.crt"] != keys[0] || got["client.key"] != keys[1] {
					t.Fatalf("client.crt from %q, client.key from %q; want %q, %q", got["client.crt"], got["client.key"], keys[0], keys[1])
				}
			})
		}
	}
}

// clientCertItems returns the items of the projected Secret source that
// names secretName.
func clientCertItems(volumes []corev1.Volume, secretName string) []corev1.KeyToPath {
	for _, v := range volumes {
		if v.Projected == nil {
			continue
		}
		for _, src := range v.Projected.Sources {
			if src.Secret != nil && src.Secret.Name == secretName {
				return src.Secret.Items
			}
		}
	}
	return nil
}
