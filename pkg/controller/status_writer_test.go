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

// The upstream writers on writeTenantStatus (fork note 47).

// After a conflict updatePoolStatus wrote the fresh read as it was and
// reported success: a pool entry the caller added was lost, and so were the
// other fields the caller set with it. Now the caller's status goes on the
// fresh read, and the fields the health check wrote meanwhile stay as it left
// them.
func TestUpdatePoolStatusKeepsTheChangeOnAConflict(t *testing.T) {
	ctx := context.Background()
	c, tenant, _ := statusWriterBench(t, 1)
	// the health check wrote meanwhile
	stored, err := c.minioClientSet.MinioV2().Tenants("ns").Get(ctx, "t1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stored.Status.HealthStatus = miniov2.HealthStatusGreen
	if _, err := c.minioClientSet.MinioV2().Tenants("ns").Update(ctx, stored, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	// the caller's stale copy, with a pool entry added and the fields the
	// decommission sets with it
	tenant.Status.Pools = append(tenant.Status.Pools, miniov2.PoolStatus{SSName: "t1-pool-0", State: miniov2.PoolCreated})
	tenant.Status.CurrentState = StatusRestartingMinIO
	now := metav1.Now()
	tenant.Status.WaitingOnReady = &now
	if _, err := c.updatePoolStatus(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	got, err := c.minioClientSet.MinioV2().Tenants("ns").Get(ctx, "t1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Pools) != 1 || got.Status.Pools[0].SSName != "t1-pool-0" {
		t.Errorf("pools %+v: the caller's pool entry is lost", got.Status.Pools)
	}
	if got.Status.CurrentState != StatusRestartingMinIO || got.Status.WaitingOnReady == nil {
		t.Errorf("state %q, waiting on ready %v: the caller's other fields are lost", got.Status.CurrentState, got.Status.WaitingOnReady)
	}
	if got.Status.HealthStatus != miniov2.HealthStatusGreen {
		t.Errorf("health %q: the health check's write is overwritten", got.Status.HealthStatus)
	}
}

// Every writer: on a failed write the error and the tenant as the caller had
// it (before, the empty Tenant the client returns with an error); two
// conflicts in a row survived (before, one); the caller's object untouched
// (it may come from the informer cache).
func TestStatusWritersOnTheHelper(t *testing.T) {
	type writer struct {
		write   func(*Controller, *miniov2.Tenant) (*miniov2.Tenant, error)
		written func(*miniov2.Tenant) bool
	}
	writers := map[string]writer{
		"tenant": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			return c.updateTenantStatus(context.Background(), t, "written", 4)
		}, func(t *miniov2.Tenant) bool {
			return t.Status.CurrentState == "written" && t.Status.AvailableReplicas == 4
		}},
		"pools": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			t.Status.Pools = []miniov2.PoolStatus{{SSName: "t1-pool-0"}}
			return c.updatePoolStatus(context.Background(), t)
		}, func(t *miniov2.Tenant) bool {
			return len(t.Status.Pools) == 1 && t.Status.Pools[0].SSName == "t1-pool-0"
		}},
		"certificates": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			return c.updateCertificatesStatus(context.Background(), t, true)
		}, func(t *miniov2.Tenant) bool {
			return t.Status.Certificates.AutoCertEnabled != nil && *t.Status.Certificates.AutoCertEnabled
		}},
		"custom certificates": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			return c.updateCustomCertificatesStatus(context.Background(), t, &miniov2.CustomCertificates{})
		}, func(t *miniov2.Tenant) bool { return t.Status.Certificates.CustomCertificates != nil }},
		"users": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			return c.updateProvisionedUsersStatus(context.Background(), t, true)
		}, func(t *miniov2.Tenant) bool { return t.Status.ProvisionedUsers }},
		"buckets": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			return c.updateProvisionedBucketStatus(context.Background(), t, true)
		}, func(t *miniov2.Tenant) bool { return t.Status.ProvisionedBuckets }},
		"sync version": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			return c.updateTenantSyncVersion(context.Background(), t, "v6.0.0")
		}, func(t *miniov2.Tenant) bool { return t.Status.SyncVersion == "v6.0.0" }},
		"health": {func(c *Controller, t *miniov2.Tenant) (*miniov2.Tenant, error) {
			t.Status.HealthStatus = miniov2.HealthStatusRed
			return c.updateHealthStatus(context.Background(), t)
		}, func(t *miniov2.Tenant) bool { return t.Status.HealthStatus == miniov2.HealthStatusRed }},
	}
	for name, w := range writers {
		t.Run(name+": a failed write", func(t *testing.T) {
			c, tenant, _ := statusWriterBench(t, 0)
			c.minioClientSet.(*miniofake.Clientset).PrependReactor("update", "tenants", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, k8serrors.NewInternalError(errors.New("etcd timeout"))
			})
			got, err := w.write(c, tenant)
			if !k8serrors.IsInternalError(err) {
				t.Errorf("error %v, want the internal error", err)
			}
			if got == nil || got.Name != "t1" {
				t.Errorf("returned %v, want the tenant as the caller had it", got)
			}
		})
		t.Run(name+": two conflicts, the caller's object", func(t *testing.T) {
			c, tenant, writes := statusWriterBench(t, 2)
			before := tenant.DeepCopy()
			got, err := w.write(c, tenant)
			if err != nil || *writes != 3 {
				t.Fatalf("two conflicts: %v after %d writes", err, *writes)
			}
			if got == tenant {
				t.Error("the caller's object returned as the tenant written")
			}
			stored, err := c.minioClientSet.MinioV2().Tenants("ns").Get(context.Background(), "t1", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !w.written(got) || !w.written(stored) {
				t.Errorf("the field is not written: returned %+v, stored %+v", got.Status, stored.Status)
			}
			if tenant.ResourceVersion != before.ResourceVersion || tenant.Status.CurrentState != before.Status.CurrentState ||
				tenant.Status.ProvisionedUsers != before.Status.ProvisionedUsers || tenant.Status.SyncVersion != before.Status.SyncVersion {
				t.Error("the caller's object changed")
			}
		})
	}
}
