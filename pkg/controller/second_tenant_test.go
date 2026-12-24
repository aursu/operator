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

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A second Tenant in the namespace is refused in its own status; the Tenant
// created first goes on with its changes and its status is never touched by
// the refusal (fork note 79). Before, every sync of the first Tenant stopped
// at the second one, and the refusal could be written into the first one's
// status while it restarted.
func TestSyncHandler_SecondTenantInTheNamespace(t *testing.T) {
	b := newModeBench(t, true)
	var trace strings.Builder
	b.syncs(&trace, 4)

	second := b.secondTenant()
	if _, err := b.minio.MinioV2().Tenants("ns").Create(context.Background(), second, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	// The first Tenant changes its image while the second one exists: the
	// change reaches the pool's template.
	b.change(func(t *miniov2.Tenant) { t.Spec.Image = "minio:v2" })
	trace.Reset()
	b.syncs(&trace, 6)
	if strings.Contains(trace.String(), StatusFailedAlreadyExists) {
		t.Fatalf("the first Tenant's sync wrote the refusal:\n%s", trace.String())
	}
	sets, err := b.kube.AppsV1().StatefulSets("ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ss := range sets.Items {
		if got := ss.Spec.Template.Spec.Containers[0].Image; got != "minio:v2" {
			t.Fatalf("%s runs %s, want minio:v2:\n%s", ss.Name, got, trace.String())
		}
	}
	if got := b.tenant().Status.CurrentState; got == StatusFailedAlreadyExists {
		t.Fatalf("the first Tenant's state is %q", got)
	}
	t2 := b.tenantNamed("t2")
	if t2.Status.CurrentState != "" {
		t.Fatalf("the first Tenant's sync wrote the second one's state %q", t2.Status.CurrentState)
	}

	// The second Tenant's own sync refuses it, in its own status.
	if _, err := b.c.syncHandler("ns/t2"); err != nil {
		t.Fatal(err)
	}
	if got := b.tenantNamed("t2").Status.CurrentState; got != StatusFailedAlreadyExists {
		t.Fatalf("the second Tenant's state is %q, want %q", got, StatusFailedAlreadyExists)
	}
	if got := b.tenant().Status.CurrentState; got == StatusFailedAlreadyExists {
		t.Fatalf("the second Tenant's sync wrote the first one's state %q", got)
	}
}

// Which Tenant of a namespace is refused: only a later one that is not
// Initialized (fork note 79).
func TestRefusedInNamespace(t *testing.T) {
	early, late := metav1.NewTime(time.Unix(1000, 0)), metav1.NewTime(time.Unix(2000, 0))
	tenant := func(name string, created metav1.Time, state string) miniov2.Tenant {
		var t miniov2.Tenant
		t.Name, t.CreationTimestamp, t.Status.CurrentState = name, created, state
		return t
	}
	tests := []struct {
		name    string
		self    string
		tenants []miniov2.Tenant
		want    bool
	}{
		{"alone", "a", []miniov2.Tenant{tenant("a", early, "")}, false},
		{"first, provisioning", "a", []miniov2.Tenant{tenant("a", early, StatusProvisioningHLService), tenant("b", late, "")}, false},
		{"first, restarting", "a", []miniov2.Tenant{tenant("a", early, StatusRestartingPods), tenant("b", late, StatusFailedAlreadyExists)}, false},
		{"later, provisioning", "b", []miniov2.Tenant{tenant("a", early, StatusInitialized), tenant("b", late, StatusProvisioningHLService)}, true},
		{"later, already refused", "b", []miniov2.Tenant{tenant("a", early, StatusInitialized), tenant("b", late, StatusFailedAlreadyExists)}, true},
		{"later, Initialized", "b", []miniov2.Tenant{tenant("a", early, StatusInitialized), tenant("b", late, StatusInitialized)}, false},
		{"same time, name after", "b", []miniov2.Tenant{tenant("b", early, ""), tenant("a", early, "")}, true},
		{"same time, name before", "a", []miniov2.Tenant{tenant("b", early, ""), tenant("a", early, "")}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := refusedInNamespace(tt.self, tt.tenants); got != tt.want {
				t.Fatalf("refusedInNamespace(%q) = %v, want %v", tt.self, got, tt.want)
			}
		})
	}
}

func (b *modeBench) tenantNamed(name string) *miniov2.Tenant {
	b.t.Helper()
	tenant, err := b.minio.MinioV2().Tenants("ns").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	return tenant
}

// secondTenant is a copy of the bench's Tenant under the name t2, created
// after it.
func (b *modeBench) secondTenant() *miniov2.Tenant {
	first := b.tenant()
	second := &miniov2.Tenant{Spec: *first.Spec.DeepCopy()}
	second.Name, second.Namespace, second.UID = "t2", "ns", "uid-t2"
	second.CreationTimestamp = metav1.Now()
	return second
}
