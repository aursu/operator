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

// Re-creating a StatefulSet for a new podManagementPolicy (fork note 20).
//
// `spec.podManagementPolicy` of a StatefulSet cannot change in place. When the
// Tenant asks for another policy, the StatefulSet is deleted with orphan
// propagation - its pods, their volumes and claims stay - and the next sync
// creates it again from the Tenant; the new StatefulSet adopts the running pods.
//
// That is free of restarts only when the new StatefulSet is the old one with
// another policy: same pod template (same revision, so the pods are not
// replaced), same replica count. So a StatefulSet is deleted only when the sync
// has just found its spec already as the Tenant wants it (the update it sent
// did not change the object's generation), its replica count is the Tenant's,
// and its pod template carries no label the create path would not set again.
// With the StatefulSet restart mode a pending template change (a new image, a
// new sidecar) is applied first by the normal update; the policy follows on
// the next sync. With Operator-driven restarts updatePools writes no template
// (syncRestarts does, after the pre-pull and the configuration check), so the
// StatefulSet is re-created at once. The create path gives it the template of
// the StatefulSet it replaces, read from the newest ControllerRevision the
// deleted one left behind (recreatedTemplate), not the Tenant's: a pod the
// StatefulSet controller creates again before the restart (a drain, a
// deleted pod) comes back on the template already checked, never on one
// MinIO may refuse (fork note 61). syncRestarts waits until the new
// StatefulSet has adopted its pods (podsNotAdopted, fork note 58) and then
// brings the Tenant's template as for any change of it: pre-pull, check,
// write, restart. Every pool whose policy differs is deleted in the same
// sync, so the pools of a tenant come back together.
//
// The sync that creates the StatefulSet again must not treat the pool as new:
// for a new pool the Operator restarts the servers of the pools before it so
// that they learn the new pool. A pool whose status is already PoolInitialized
// is part of the cluster, whatever happened to its StatefulSet (poolRecreated).

import (
	"context"
	"fmt"

	miniov1 "github.com/minio/operator/pkg/apis/minio.min.io/v1"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"
)

// poolStatusOf returns the status entry of the pool whose StatefulSet is
// ssName. Entries are found by name, not by the pool's index in the spec: a pool
// added to the spec gets its entry appended at the end of the status, whatever
// its place in the spec. nil when there is none.
func poolStatusOf(tenant *miniov2.Tenant, ssName string) *miniov2.PoolStatus {
	for i := range tenant.Status.Pools {
		if tenant.Status.Pools[i].SSName == ssName {
			return &tenant.Status.Pools[i]
		}
	}
	return nil
}

// poolRecreated reports whether a pool whose StatefulSet is missing was
// initialized before: its StatefulSet was re-created, the pool is not an
// expansion.
func poolRecreated(status *miniov2.PoolStatus) bool {
	return status != nil && status.State == miniov2.PoolInitialized
}

// statefulSetRecreateBlocker says why a pool's StatefulSet cannot be re-created
// without replacing its pods, or "" when it can. expected is what the create
// path would make from the Tenant.
func statefulSetRecreateBlocker(existing, expected *appsv1.StatefulSet) string {
	if existing.Spec.Replicas == nil || expected.Spec.Replicas == nil || *existing.Spec.Replicas != *expected.Spec.Replicas {
		return "its server count differs from the Tenant's"
	}
	if _, ok := existing.Spec.Template.Labels[miniov1.ZoneLabel]; ok {
		return fmt.Sprintf("its pods carry the legacy label %s, which a new StatefulSet would not (a new revision: every pod replaced)", miniov1.ZoneLabel)
	}
	return ""
}

// recreateStatefulSetForPolicy deletes existing with orphan propagation when its
// podManagementPolicy differs from policy and nothing else would change with
// it. specSettled: the update the sync has just sent left the spec as it was.
// blocker: why the StatefulSet cannot be re-created without replacing its pods
// ("" for none). It returns true while the StatefulSet is being re-created: the
// caller skips the rest of this StatefulSet's sync and requeues. A StatefulSet
// the Tenant does not control is left alone.
func recreateStatefulSetForPolicy(ctx context.Context, kubeClient kubernetes.Interface, recorder record.EventRecorder,
	tenant *miniov2.Tenant, existing *appsv1.StatefulSet, policy appsv1.PodManagementPolicyType, specSettled bool, blocker string,
) (bool, error) {
	if existing.Spec.PodManagementPolicy == policy || !metav1.IsControlledBy(existing, tenant) {
		return false, nil
	}
	if existing.DeletionTimestamp != nil {
		// deleted by an earlier sync; the pods are being orphaned
		return true, nil
	}
	if blocker != "" {
		msg := fmt.Sprintf("StatefulSet %s keeps podManagementPolicy %s (the Tenant asks for %s): %s",
			existing.Name, existing.Spec.PodManagementPolicy, policy, blocker)
		klog.V(2).Infof("'%s/%s': %s", tenant.Namespace, tenant.Name, msg)
		if recorder != nil {
			// the recorder aggregates repeated events
			recorder.Event(tenant, corev1.EventTypeWarning, "StatefulSetNotRecreated", msg)
		}
		return false, nil
	}
	if !specSettled {
		// the pod template has just changed: the next sync, when the update
		// changes nothing, re-creates it
		klog.V(2).Infof("'%s/%s': StatefulSet %s: podManagementPolicy %s after its update", tenant.Namespace, tenant.Name, existing.Name, policy)
		return false, nil
	}
	orphan := metav1.DeletePropagationOrphan
	uid := existing.UID
	err := kubeClient.AppsV1().StatefulSets(existing.Namespace).Delete(ctx, existing.Name, metav1.DeleteOptions{
		PropagationPolicy: &orphan,
		Preconditions:     &metav1.Preconditions{UID: &uid},
	})
	if k8serrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("re-creating StatefulSet %s/%s for podManagementPolicy %s: %w",
			existing.Namespace, existing.Name, policy, err)
	}
	msg := fmt.Sprintf("StatefulSet %s deleted to be re-created with podManagementPolicy %s (was %s); pods kept",
		existing.Name, policy, existing.Spec.PodManagementPolicy)
	klog.Infof("'%s/%s': %s", tenant.Namespace, tenant.Name, msg)
	if recorder != nil {
		recorder.Event(tenant, corev1.EventTypeNormal, "StatefulSetRecreated", msg)
	}
	return true, nil
}

// recreatedTemplate returns the pod template of the StatefulSet that ss
// replaces: the one recorded by the newest ControllerRevision of ss's
// selector that the deleted StatefulSet left behind, or nil when there is
// none. Left behind are the revisions without a controller (orphaned with
// the StatefulSet) or still controlled by a StatefulSet of ss's name. The
// newest revision is the deleted StatefulSet's own template: the StatefulSet
// controller gives the highest number to the revision of the current
// template, also when it reuses an older one. A StatefulSet created with that
// template takes the same revision again, so its pods are not outdated by
// the re-creation alone.
func recreatedTemplate(ctx context.Context, kubeClient kubernetes.Interface, ss *appsv1.StatefulSet) (*corev1.PodTemplateSpec, error) {
	selector, err := metav1.LabelSelectorAsSelector(ss.Spec.Selector)
	if err != nil {
		return nil, err
	}
	list, err := kubeClient.AppsV1().ControllerRevisions(ss.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return nil, fmt.Errorf("the revisions of StatefulSet %s/%s: %w", ss.Namespace, ss.Name, err)
	}
	var newest *appsv1.ControllerRevision
	for i := range list.Items {
		revision := &list.Items[i]
		if !selector.Matches(labels.Set(revision.Labels)) {
			continue
		}
		if owner := metav1.GetControllerOf(revision); owner != nil && (owner.Kind != "StatefulSet" || owner.Name != ss.Name) {
			continue
		}
		if newest == nil || revision.Revision > newest.Revision ||
			(revision.Revision == newest.Revision && revision.Name > newest.Name) {
			newest = revision
		}
	}
	if newest == nil {
		return nil, nil
	}
	return restarts.TemplateFromRevision(newest)
}
