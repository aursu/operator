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
	"errors"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// writeTenantStatus (fork note 47).

// statusWriterBench is a controller over a fake minio clientset with the
// tenant t1; the next n status writes conflict (n < 0: every one).
func statusWriterBench(t *testing.T, n int) (*Controller, *miniov2.Tenant, *int) {
	t.Helper()
	tenant := &miniov2.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", Generation: 3}}
	client := miniofake.NewSimpleClientset(tenant.DeepCopy())
	writes := 0
	client.PrependReactor("update", "tenants", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "status" {
			return false, nil, nil
		}
		writes++
		if n == 0 {
			return false, nil, nil
		}
		n--
		return true, nil, k8serrors.NewConflict(schema.GroupResource{Group: "minio.min.io", Resource: "tenants"}, "t1", errors.New("the object has been modified"))
	})
	return &Controller{minioClientSet: client}, tenant, &writes
}

func TestWriteTenantStatusRetriesConflicts(t *testing.T) {
	c, tenant, writes := statusWriterBench(t, statusWriteAttempts-1)
	got, err := c.writeTenantStatus(context.Background(), tenant, true, func(s *miniov2.TenantStatus) { s.CurrentState = "written" })
	if err != nil || got.Status.CurrentState != "written" || tenant.Status.CurrentState != "written" {
		t.Errorf("after %d conflicts: %v, state %q", statusWriteAttempts-1, err, tenant.Status.CurrentState)
	}
	if *writes != statusWriteAttempts {
		t.Errorf("%d writes, want %d", *writes, statusWriteAttempts)
	}
}

func TestWriteTenantStatusGivesUp(t *testing.T) {
	c, tenant, writes := statusWriterBench(t, -1)
	if _, err := c.writeTenantStatus(context.Background(), tenant, true, func(s *miniov2.TenantStatus) { s.CurrentState = "x" }); !k8serrors.IsConflict(err) {
		t.Errorf("error %v, want the conflict", err)
	}
	if *writes != statusWriteAttempts {
		t.Errorf("%d writes, want %d", *writes, statusWriteAttempts)
	}
}

// A Tenant changed meanwhile: errTenantChanged with the generation check,
// the write without it.
func TestWriteTenantStatusGeneration(t *testing.T) {
	for _, check := range []bool{true, false} {
		c, tenant, _ := statusWriterBench(t, 1)
		changed := tenant.DeepCopy()
		changed.Generation = 4
		if _, err := c.minioClientSet.MinioV2().Tenants("ns").Update(context.Background(), changed, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		_, err := c.writeTenantStatus(context.Background(), tenant, check, func(s *miniov2.TenantStatus) { s.CurrentState = "x" })
		if check && !errors.Is(err, errTenantChanged) {
			t.Errorf("with the check: error %v, want errTenantChanged", err)
		}
		if !check && err != nil {
			t.Errorf("without the check: error %v, want the write", err)
		}
	}
}

// The configuration status survives a few conflicts in a row too (before:
// one retry).
func TestConfigurationStatusSurvivesConflicts(t *testing.T) {
	c, tenant, _ := statusWriterBench(t, 3)
	status := &miniov2.ConfigurationStatus{Applied: "0123456789abcdef"}
	if _, err := c.setConfigurationStatus(context.Background(), tenant, status); err != nil {
		t.Fatalf("three conflicts: %v", err)
	}
	if tenant.Status.Configuration == nil || tenant.Status.Configuration.Applied != status.Applied {
		t.Errorf("status %+v", tenant.Status.Configuration)
	}
}

// Any other error ends the write at once.
func TestWriteTenantStatusOtherError(t *testing.T) {
	c, tenant, writes := statusWriterBench(t, 0)
	c.minioClientSet.(*miniofake.Clientset).PrependReactor("update", "tenants", func(k8stesting.Action) (bool, runtime.Object, error) {
		*writes++
		return true, nil, k8serrors.NewInternalError(errors.New("etcd timeout"))
	})
	if _, err := c.writeTenantStatus(context.Background(), tenant, false, func(s *miniov2.TenantStatus) { s.CurrentState = "x" }); !k8serrors.IsInternalError(err) {
		t.Errorf("error %v, want the internal error", err)
	}
	if *writes != 1 {
		t.Errorf("%d writes, want 1", *writes)
	}
}
