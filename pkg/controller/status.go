// This file is part of MinIO Operator
// Copyright (c) 2020 MinIO, Inc.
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

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The status writers below go through writeTenantStatus with a copy of the
// caller's tenant: the caller's object (it may come from the informer cache)
// is left as it is, and the tenant written is returned. On an error the copy
// is returned as the caller had it. Each writer names the fields it owns; after
// a conflict only those are put on the fresh read, the rest of the status
// (the health check's fields among them) is taken as the API server has it
// (fork note 47).

func (c *Controller) updateTenantStatus(ctx context.Context, tenant *miniov2.Tenant, currentState string, availableReplicas int32) (*miniov2.Tenant, error) {
	// If we are updating the tenant with the same status as before we are going to skip it as to avoid a resource number
	// change and have the operator loop re-processing the tenant endlessly
	if tenant.Status.CurrentState == currentState && tenant.Status.AvailableReplicas == availableReplicas {
		return tenant, nil
	}
	return c.writeTenantStatus(ctx, tenant.DeepCopy(), false, func(status *miniov2.TenantStatus) {
		status.CurrentState = currentState
		status.AvailableReplicas = availableReplicas
	})
}

// updatePoolStatus writes the caller's status as it is: its callers change the
// pool entries and, with them, other fields (the decommission sets the current
// state and WaitingOnReady). After a conflict the caller's status goes on the
// fresh read with the health fields of the fresh read: the health check is the
// only other writer, and it writes only those. Before, the retry wrote the
// fresh read as it was and reported success: the caller's change was lost
// (fork note 47).
func (c *Controller) updatePoolStatus(ctx context.Context, tenant *miniov2.Tenant) (*miniov2.Tenant, error) {
	want := tenant.Status.DeepCopy()
	return c.writeTenantStatus(ctx, tenant.DeepCopy(), false, func(status *miniov2.TenantStatus) {
		health := status.DeepCopy()
		*status = *want.DeepCopy()
		copyHealthFields(status, health)
	})
}

func (c *Controller) updateCertificatesStatus(ctx context.Context, tenant *miniov2.Tenant, autoCertEnabled bool) (*miniov2.Tenant, error) {
	return c.writeTenantStatus(ctx, tenant.DeepCopy(), false, func(status *miniov2.TenantStatus) {
		status.Certificates.AutoCertEnabled = &autoCertEnabled
	})
}

func (c *Controller) updateCustomCertificatesStatus(ctx context.Context, tenant *miniov2.Tenant, customCertificates *miniov2.CustomCertificates) (*miniov2.Tenant, error) {
	return c.writeTenantStatus(ctx, tenant.DeepCopy(), false, func(status *miniov2.TenantStatus) {
		status.Certificates.CustomCertificates = customCertificates
	})
}

func (c *Controller) updateProvisionedUsersStatus(ctx context.Context, tenant *miniov2.Tenant, provisionedUsers bool) (*miniov2.Tenant, error) {
	return c.writeTenantStatus(ctx, tenant.DeepCopy(), false, func(status *miniov2.TenantStatus) {
		status.ProvisionedUsers = provisionedUsers
	})
}

func (c *Controller) updateProvisionedBucketStatus(ctx context.Context, tenant *miniov2.Tenant, provisionedBuckets bool) (*miniov2.Tenant, error) {
	return c.writeTenantStatus(ctx, tenant.DeepCopy(), false, func(status *miniov2.TenantStatus) {
		status.ProvisionedBuckets = provisionedBuckets
	})
}

func (c *Controller) updateTenantSyncVersion(ctx context.Context, tenant *miniov2.Tenant, syncVersion string) (*miniov2.Tenant, error) {
	// If we are updating the tenant with the same sync version as before we are going to skip it as to avoid a resource number
	// change and have the operator loop re-processing the tenant endlessly
	if tenant.Status.SyncVersion == syncVersion {
		return tenant, nil
	}
	return c.writeTenantStatus(ctx, tenant.DeepCopy(), false, func(status *miniov2.TenantStatus) {
		status.SyncVersion = syncVersion
	})
}

// statusWriteAttempts is how often writeTenantStatus tries a write on
// conflicts, each time on a fresh read.
const statusWriteAttempts = 5

// writeTenantStatus writes the tenant's status with mutate applied: to the
// tenant as the caller has it, and after a conflict to a fresh read of it, up
// to statusWriteAttempts times. Other writers of the status (the health check
// writes every second while a tenant is not green) can win more than one
// round (fork note 41). With checkGeneration, a fresh read whose generation
// differs from the caller's gives errTenantChanged: the caller decided for an
// older spec. On success *tenant is the tenant as written (fork note 47).
func (c *Controller) writeTenantStatus(ctx context.Context, tenant *miniov2.Tenant, checkGeneration bool, mutate func(*miniov2.TenantStatus)) (*miniov2.Tenant, error) {
	base := tenant
	for attempt := 0; ; attempt++ {
		update := base.DeepCopy()
		update.Spec = miniov2.TenantSpec{}
		mutate(&update.Status)
		t, err := c.minioClientSet.MinioV2().Tenants(base.Namespace).UpdateStatus(ctx, update, metav1.UpdateOptions{})
		if err == nil {
			t.EnsureDefaults()
			*tenant = *t
			return tenant, nil
		}
		if !k8serrors.IsConflict(err) || attempt >= statusWriteAttempts-1 {
			return tenant, err
		}
		if base, err = c.minioClientSet.MinioV2().Tenants(tenant.Namespace).Get(ctx, tenant.Name, metav1.GetOptions{}); err != nil {
			return tenant, err
		}
		if checkGeneration && base.Generation != tenant.Generation {
			return tenant, errTenantChanged
		}
	}
}
