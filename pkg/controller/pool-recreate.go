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

// Re-creating a pool's StatefulSet (fork note 20).
//
// `spec.podManagementPolicy` of a StatefulSet cannot change in place. The Tenant
// has the field, but an update of the pool copies only the pod template and the
// update strategy, so a changed policy was silently ignored. When it differs,
// the StatefulSet is deleted with orphan propagation: the pods, their volumes
// and their claims stay, the next sync creates the StatefulSet again from the
// Tenant, and the new StatefulSet adopts the pods (same name, selector and
// template: same revision, no restart).
//
// The sync that creates it must not treat the pool as new: for a new pool the
// Operator restarts the servers of the pools before it so that they learn the
// new pool. A pool whose status is already PoolInitialized is part of the
// cluster, whatever happened to its StatefulSet (poolRecreated).

import (
	"context"
	"fmt"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"
)

// poolRecreated reports whether a pool whose StatefulSet is missing was initialized
// before: its StatefulSet was re-created, the pool is not an expansion.
func poolRecreated(status miniov2.PoolStatus) bool {
	return status.State == miniov2.PoolInitialized
}

// recreatePoolStatefulSet deletes the pool's StatefulSet with orphan propagation
// when its podManagementPolicy differs from the one the Tenant asks for. It
// returns true while the StatefulSet is being re-created: the caller stops this
// sync and requeues. A StatefulSet the Tenant does not control is left alone
// (the sync reports it as not owned).
func recreatePoolStatefulSet(ctx context.Context, kubeClient kubernetes.Interface, recorder record.EventRecorder,
	tenant *miniov2.Tenant, existing, expected *appsv1.StatefulSet,
) (bool, error) {
	if existing.Spec.PodManagementPolicy == expected.Spec.PodManagementPolicy {
		return false, nil
	}
	if !metav1.IsControlledBy(existing, tenant) {
		return false, nil
	}
	if existing.DeletionTimestamp != nil {
		// already being deleted (orphaning the pods takes a moment)
		return true, nil
	}
	orphan := metav1.DeletePropagationOrphan
	uid := existing.UID
	err := kubeClient.AppsV1().StatefulSets(existing.Namespace).Delete(ctx, existing.Name, metav1.DeleteOptions{
		PropagationPolicy: &orphan,
		Preconditions:     &metav1.Preconditions{UID: &uid},
	})
	if err != nil && !k8serrors.IsNotFound(err) {
		return false, fmt.Errorf("re-creating StatefulSet %s/%s for podManagementPolicy %s: %w",
			existing.Namespace, existing.Name, expected.Spec.PodManagementPolicy, err)
	}
	msg := fmt.Sprintf("StatefulSet %s re-created for podManagementPolicy %s (was %s); pods kept",
		existing.Name, expected.Spec.PodManagementPolicy, existing.Spec.PodManagementPolicy)
	klog.Infof("'%s/%s': %s", tenant.Namespace, tenant.Name, msg)
	if recorder != nil {
		recorder.Event(tenant, corev1.EventTypeNormal, "PoolStatefulSetRecreated", msg)
	}
	return true, nil
}
