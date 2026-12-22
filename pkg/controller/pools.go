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
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"
)

func (c *Controller) getSSForPool(tenant *miniov2.Tenant, pool *miniov2.Pool) (*appsv1.StatefulSet, error) {
	ss, err := c.kubeClientSet.AppsV1().StatefulSets(tenant.Namespace).Get(context.Background(), tenant.PoolStatefulsetName(pool), metav1.GetOptions{})
	if err != nil {
		if !k8serrors.IsNotFound(err) {
			return nil, err
		}
		// check if there are legacy statefulsets
		ss, err = c.kubeClientSet.AppsV1().StatefulSets(tenant.Namespace).Get(context.Background(), tenant.LegacyStatefulsetName(pool), metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
	}
	return ss, nil
}

func (c *Controller) getAllSSForTenant(tenant *miniov2.Tenant) (map[int]*appsv1.StatefulSet, error) {
	poolDir := make(map[int]*appsv1.StatefulSet)
	// TODO: Load all statefulsets by using the tenant label in a single list call
	for i := range tenant.Spec.Pools {
		ss, err := c.getSSForPool(tenant, &tenant.Spec.Pools[i])
		if err != nil && !k8serrors.IsNotFound(err) {
			return nil, err
		}
		if ss != nil {
			poolDir[i] = ss
		}
	}
	return poolDir, nil
}

// poolsInitialized marks every pool of the tenant initialized: the servers
// of the pools it had before have restarted with the arguments that name
// the new ones (an expansion with Operator-driven restarts, fork note 28).
func (c *Controller) poolsInitialized(ctx context.Context, tenant *miniov2.Tenant) (*miniov2.Tenant, error) {
	var names []string
	for i := range tenant.Spec.Pools {
		status := poolStatusOf(tenant, tenant.PoolStatefulsetName(&tenant.Spec.Pools[i]))
		if status != nil && status.State != miniov2.PoolInitialized {
			status.State = miniov2.PoolInitialized
			names = append(names, status.SSName)
		}
	}
	if len(names) == 0 {
		return tenant, nil
	}
	updated, err := c.updatePoolStatus(ctx, tenant)
	if err != nil {
		return tenant, err
	}
	c.recorder.Event(updated, corev1.EventTypeNormal, "PoolInitialized",
		fmt.Sprintf("Every server restarted with the new pools: %s", strings.Join(names, ", ")))
	return updated, nil
}

// missingCredentials reports a tenant without root credentials, as before
// the Operator rendered the configuration.
func (c *Controller) missingCredentials(ctx context.Context, tenant *miniov2.Tenant) {
	if _, err := c.updateTenantStatus(ctx, tenant, ErrEmptyRootCredentials.Error(), 0); err != nil {
		klog.V(2).Info(err.Error())
	}
	c.recorder.Event(tenant, corev1.EventTypeWarning, "MissingCreds", "Tenant is missing root credentials")
}
