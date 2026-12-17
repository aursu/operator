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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/minio/madmin-go/v3"
	miniov1 "github.com/minio/operator/pkg/apis/minio.min.io/v1"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
)

// Operator-driven restarts (fork note 22). The pool StatefulSets are on
// OnDelete: they create missing pods from their update revision and never
// replace a pod. Each sync of a tenant derives where it stands from the pods'
// own revisions, the target recorded on the StatefulSets and the tenant
// status, so an Operator restart resumes where it stopped.

const (
	// StatusRestartingPods is the tenant state while the Operator brings the
	// pods to a new template that restarts MinIO.
	StatusRestartingPods = "Restarting MinIO Pods"
	// StatusUpdatingPods is the tenant state while the Operator brings the
	// pods to a new template without restarting MinIO: pod metadata, or the
	// sidecar image patched in place.
	StatusUpdatingPods = "Updating MinIO Pods"

	// prePullLabel marks the short-lived pods that pull a new image on a
	// node before the restart; its value is the tenant name. They carry no
	// tenant label, so Services, the health check and the budgets do not
	// count them.
	prePullLabel = "v1.min.io/prepull"

	restartBlockedRequeue    = 30 * time.Second
	restartFailedRequeue     = 60 * time.Second
	restartProgressRequeue   = 2 * time.Second
	restartStorageInfoWindow = 10 * time.Second
)

// restartPool is one pool of a tenant as the sync sees it.
type restartPool struct {
	pool *miniov2.Pool
	// expected is the StatefulSet as NewPool builds it from the Tenant.
	expected *appsv1.StatefulSet
	// live is the StatefulSet from the informer cache.
	live *appsv1.StatefulSet
}

// restartView is what one sync knows about a tenant's restart.
type restartView struct {
	target string
	// candidate is the StatefulSet to write per pool, desired its dry-run
	// result.
	candidate map[string]*appsv1.StatefulSet
	desired   map[string]*appsv1.StatefulSet
	// live are the pool StatefulSets from the informer cache.
	live map[string]*appsv1.StatefulSet
	// written: every pool StatefulSet already has the desired template, the
	// strategy OnDelete and the target annotation.
	written bool
	states  []restarts.PodState
	class   restarts.Class
	// updateMatches: the pool's update revision records the desired
	// template, so a pod may be labeled with it without being re-created.
	updateMatches map[string]bool
}

// syncRestarts brings the pods of a tenant whose restarts the Operator owns to
// the template the Tenant asks for. A non-zero requeue means the restart is
// not finished, or waits: the caller returns and syncs the tenant again
// later. Zero means every pod runs the target, and the sync goes on.
//
// expanding: a pool was added and its servers wait for the others to restart
// with the new arguments. The tenant's health does not hold that restart
// back: it is not green until it is done.
func (c *Controller) syncRestarts(ctx context.Context, tenant *miniov2.Tenant, pools []restartPool, tenantConfiguration map[string][]byte, expanding bool) (time.Duration, error) {
	key := tenant.Namespace + "/" + tenant.Name
	if !c.restartExpectations.Satisfied(key) {
		// pods just deleted are still in the informer cache
		return time.Second, nil
	}
	if waiting := c.podsNotAdopted(pools); waiting != "" {
		// A StatefulSet re-created for its podManagementPolicy (fork note 20)
		// has not taken over its pods yet: they would count as none, and the
		// target would be recorded without the pre-pull and the configuration
		// check that a change of the template needs (fork note 58).
		klog.V(2).Infof("'%s': %s", key, waiting)
		return time.Second, nil
	}

	view, err := c.restartView(ctx, pools)
	if err != nil {
		return 0, err
	}
	status := tenant.Status.Restart
	sameTarget := status != nil && status.Target == view.target
	if status != nil && status.Phase == miniov2.RestartPhasePrePulling && !sameTarget {
		// the change was replaced before it was applied
		if err := c.deletePrePullPods(ctx, tenant); err != nil {
			return 0, err
		}
	}

	if view.written && view.class == restarts.ClassNone {
		if err := c.relabelPods(ctx, view); err != nil {
			return 0, err
		}
		if !podsReady(view, pools) {
			// nothing to restart; Done once every pod is back
			return 0, nil
		}
		if ok, why := patchesVerified(view); !ok {
			// every pod carries the target's revision, but the kubelet has
			// not restarted every patched container yet
			if !sameTarget || status.Message != why {
				if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhaseApplying, nil, why); err != nil {
					return 0, err
				}
			}
			return restartProgressRequeue, nil
		}
		if !sameTarget || status.Phase != miniov2.RestartPhaseDone {
			// The event goes out once the status says so: a write that fails
			// is retried by the next sync, which would emit it again.
			done := sameTarget && status.Phase == miniov2.RestartPhaseApplying
			if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhaseDone, nil, ""); err != nil {
				return 0, err
			}
			if done {
				c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartDone",
					fmt.Sprintf("Every pod runs the target %s", view.target))
			}
		}
		return 0, nil
	}

	preconditions := c.restartPreconditions(tenant, pools, view)
	preconditions.Expanding = expanding
	blockers := preconditions.Check()
	broken := brokenPods(view.states)

	if !view.written {
		if sameTarget && status.Phase == miniov2.RestartPhaseFailed && strings.HasPrefix(status.Message, configCheckRefusedPrefix) {
			// MinIO refused this target's configuration: the same template gets
			// the same answer, so it waits for a change of the Tenant (fork
			// note 54).
			return restartFailedRequeue, nil
		}
		// Nothing is written while a precondition holds, also not after a
		// pre-pull: under OnDelete a pod that starts for any reason takes
		// the template that is written. Pods that cannot start are the
		// exception: they need it (holdingWrite).
		if holding := holdingWrite(view, blockers, broken); len(holding) > 0 {
			return c.restartBlocked(ctx, tenant, view, holding)
		}
		prePulling := sameTarget && status.Phase == miniov2.RestartPhasePrePulling
		// Validating: the pre-pull is done and the configuration check runs
		validating := sameTarget && status.Phase == miniov2.RestartPhaseValidating
		if !prePulling && !validating && view.class != restarts.ClassNone {
			// once per target, before the pre-pull; a target that restarts no
			// pod (only recorded) creates no pod from the new template either
			if err := c.validateRestart(ctx, view); err != nil {
				return c.restartFailed(ctx, tenant, view, "RestartValidationFailed",
					fmt.Sprintf("The new pod template is not accepted: %v", err))
			}
		}
		if images, nodes := prePullNeeded(view); !validating && len(nodes) > 0 {
			done, message, err := c.prePull(ctx, tenant, view, images, nodes)
			if k8serrors.IsForbidden(err) {
				return c.restartFailed(ctx, tenant, view, "RestartPrePullRefused",
					fmt.Sprintf("The pods that pull %s before the restart are not accepted: %v", prePullNames(images), err))
			}
			if err != nil {
				return 0, err
			}
			if !done {
				if !prePulling || message != status.Message {
					if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhasePrePulling, nil, message); err != nil {
						return 0, err
					}
				}
				if !prePulling {
					c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartPrePulling",
						fmt.Sprintf("Pulling %s on %d nodes before the restart to %s", prePullNames(images), len(nodes), view.target))
				}
				return restartProgressRequeue, nil
			}
		}
		if view.class >= restarts.ClassServersImage {
			// A change MinIO reads at start-up restarts every server at once:
			// the new binary checks the new configuration first (fork note 54).
			if wait, err := c.checkConfiguration(ctx, tenant, view, validating); wait > 0 || err != nil {
				return wait, err
			}
		}
		if err := c.writePoolTemplates(ctx, view); err != nil {
			if k8serrors.IsConflict(err) {
				// The StatefulSet in the cache is behind (one just created has
				// its status written by now): the next sync has it, without
				// the queue's backoff for an error.
				return time.Second, nil
			}
			return 0, err
		}
		if len(broken) > 0 && view.class >= restarts.ClassServersImage {
			// The next sync restarts every server whatever the tenant's health
			// says (below): the status does not say it is held by it (fork
			// note 51).
			delete(blockers, restarts.BlockerTenantNotHealthy)
		}
		phase := miniov2.RestartPhaseApplying
		names, message := blockerList(blockers)
		if len(blockers) > 0 {
			phase = miniov2.RestartPhaseBlocked
		}
		if _, err := c.setRestartStatus(ctx, tenant, view, phase, names, message); err != nil {
			return 0, err
		}
		if view.class == restarts.ClassNone {
			c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartTargetRecorded",
				fmt.Sprintf("Target %s recorded; no pod needs a restart", view.target))
		} else {
			c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartStarted",
				fmt.Sprintf("Pod templates written, target %s, class %s", view.target, view.class))
		}
		return time.Second, nil
	}

	// The templates are written. Wait for the StatefulSet controller to
	// see them before its update revision counts.
	for _, p := range pools {
		if p.live.Status.ObservedGeneration != p.live.Generation {
			return time.Second, nil
		}
	}

	// Pods that cannot start on their revision are replaced at once, even
	// when the tenant is not healthy.
	//
	// A change of the class Servers or ServersImage replaces every outdated
	// pod with them: a server alone on the new binary or configuration
	// cannot join servers that still run the old one, so replacing only the
	// broken pod would leave it out for good, the tenant never healthy and
	// the restart held for ever (fork note 30). The tenant's health does not
	// hold that back, since a broken pod makes it unhealthy; the other
	// preconditions still do.
	if len(broken) > 0 && view.class >= restarts.ClassServersImage {
		delete(blockers, restarts.BlockerTenantNotHealthy)
		if len(blockers) > 0 {
			return c.restartBlocked(ctx, tenant, view, blockers)
		}
		t, err := c.updateTenantStatus(ctx, tenant, StatusRestartingPods, tenant.Status.AvailableReplicas)
		if err != nil {
			return 0, err
		}
		if t != tenant {
			*tenant = *t
		}
		// A new image also repairs a pod that crashes on the old one or
		// cannot pull it: patched in place like the others.
		wait, err := c.restartAllServers(ctx, tenant, key, view, fmt.Sprintf(", %d of them unable to start", len(broken)))
		// A conflict on one pod ends the round, the others patched: the
		// restart is applied, and the next sync, a second later, patches that
		// pod (fork notes 40, 51).
		conflict := k8serrors.IsConflict(err)
		if err != nil && !conflict {
			return 0, err
		}
		if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhaseApplying, nil, wait); err != nil {
			return 0, err
		}
		if conflict {
			return time.Second, nil
		}
		return restartProgressRequeue, nil
	}
	if len(broken) > 0 {
		for _, s := range broken {
			if err := c.deleteRestartPod(ctx, key, s.Pod); err != nil {
				return 0, err
			}
			c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartReplacedBrokenPod",
				fmt.Sprintf("Pod %s could not start on its revision (%s): replaced", s.Pod.Name, s.Reason))
		}
		return time.Second, nil
	}

	// A voluntary restart starts only when the preconditions hold. Once it
	// runs for this target they are not checked again: the restart itself
	// makes the tenant unhealthy for a while.
	if !sameTarget || status.Phase != miniov2.RestartPhaseApplying {
		// Some servers already run the new binary or configuration and the
		// others do not (a pod re-created while the restart was held): they
		// cannot form one cluster, so the tenant cannot become healthy
		// before the others restart too.
		if view.class >= restarts.ClassServersImage && len(outdated(view.states)) < len(view.states) {
			delete(blockers, restarts.BlockerTenantNotHealthy)
		}
		if len(blockers) > 0 {
			return c.restartBlocked(ctx, tenant, view, blockers)
		}
	}
	state := StatusRestartingPods
	if view.class <= restarts.ClassSidecar {
		state = StatusUpdatingPods
	}
	t, err := c.updateTenantStatus(ctx, tenant, state, tenant.Status.AvailableReplicas)
	if err != nil {
		return 0, err
	}
	if t != tenant {
		*tenant = *t
	}
	message := ""
	requeue := restartProgressRequeue
	switch {
	case view.class >= restarts.ClassServersImage:
		// Something MinIO compares between servers at start-up: every server
		// at once, an image only by a patch in place.
		message, err = c.restartAllServers(ctx, tenant, key, view, "")
		if k8serrors.IsConflict(err) {
			// the round ran, the others patched: Applying, and the pod with
			// the conflict in the next sync (fork notes 40, 51)
			requeue, err = time.Second, nil
		}
		if err != nil {
			return 0, err
		}
	case view.class == restarts.ClassSidecar:
		// MinIO keeps running; the pod is out of the Service while its
		// sidecar restarts (the pod's readiness is the sidecar's), so one
		// pod at a time.
		var next *restarts.PodState
		next, message = c.nextSidecarPod(ctx, tenant, view, pools, tenantConfiguration)
		if next != nil {
			patched, err := c.patchOrDelete(ctx, tenant, key, view, *next)
			if k8serrors.IsConflict(err) {
				return time.Second, nil
			}
			if err != nil {
				return 0, err
			}
			if patched {
				c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartSidecarPatched",
					fmt.Sprintf("Pod %s brought to the target %s in place: the sidecar restarts, MinIO keeps running", next.Pod.Name, view.target))
			}
		}
	case view.class == restarts.ClassTemplate:
		// One pod at a time; the first one is the canary.
		var next *corev1.Pod
		next, message = c.nextTemplatePod(ctx, tenant, view, pools, tenantConfiguration)
		if next != nil {
			if err := c.deleteRestartPod(ctx, key, next); err != nil {
				return 0, err
			}
			c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartPod",
				fmt.Sprintf("Pod %s deleted for the target %s (class %s)", next.Name, view.target, view.class))
		}
	case view.class == restarts.ClassMetadata:
		if message = updateRevisionsReady(view); message == "" {
			if err := c.patchPodMetadata(ctx, view); err != nil {
				return 0, err
			}
		}
	}
	if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhaseApplying, nil, message); err != nil {
		return 0, err
	}
	return requeue, nil
}

// restartView computes the desired templates, the target and every pod's
// state.
func (c *Controller) restartView(ctx context.Context, pools []restartPool) (*restartView, error) {
	view := &restartView{
		candidate: map[string]*appsv1.StatefulSet{},
		desired:   map[string]*appsv1.StatefulSet{},
		live:      map[string]*appsv1.StatefulSet{},
		written:   true,

		updateMatches: map[string]bool{},
	}
	templates := map[string]*corev1.PodTemplateSpec{}
	for _, p := range pools {
		candidate := candidateStatefulSet(p.live, p.expected)
		desired, err := c.desiredStatefulSet(ctx, candidate)
		if err != nil {
			return nil, fmt.Errorf("dry-run update of StatefulSet %s/%s: %w", p.live.Namespace, p.live.Name, err)
		}
		view.candidate[p.live.Name] = candidate
		view.live[p.live.Name] = p.live
		view.desired[p.live.Name] = desired
		templates[p.live.Name] = &desired.Spec.Template
	}
	target, err := restarts.TargetHash(templates)
	if err != nil {
		return nil, err
	}
	view.target = target
	for _, p := range pools {
		if !equality.Semantic.DeepEqual(p.live.Spec.Template, view.desired[p.live.Name].Spec.Template) ||
			p.live.Spec.UpdateStrategy.Type != appsv1.OnDeleteStatefulSetStrategyType ||
			p.live.Annotations[miniov2.RestartTargetAnnotation] != target {
			view.written = false
		}
		pods, err := c.poolPods(p.live)
		if err != nil {
			return nil, err
		}
		need := []string{p.live.Status.UpdateRevision}
		for _, pod := range pods {
			need = append(need, restarts.PodRevision(pod))
		}
		revisions, err := c.poolRevisions(ctx, p.live, need)
		if err != nil {
			return nil, err
		}
		if update := revisions[p.live.Status.UpdateRevision]; update != nil {
			// a revision that does not parse matches nothing
			view.updateMatches[p.live.Name], _ = restarts.RevisionMatches(update, templates[p.live.Name])
		}
		states, err := restarts.ClassifyPool(pods, revisions, templates[p.live.Name], restarts.DefaultLimits, time.Now())
		if err != nil {
			return nil, err
		}
		view.states = append(view.states, states...)
	}
	view.class = restarts.TenantClass(view.states)
	return view, nil
}

// candidateStatefulSet is the live StatefulSet with the template the Tenant
// asks for and the strategy OnDelete. Only the template and the strategy
// change, as in the RollingUpdate path; the zone label of a legacy pool is
// carried over.
func candidateStatefulSet(live, expected *appsv1.StatefulSet) *appsv1.StatefulSet {
	candidate := live.DeepCopy()
	candidate.Spec.Template = *expected.Spec.Template.DeepCopy()
	candidate.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}
	if val, ok := live.Spec.Template.Labels[miniov1.ZoneLabel]; ok {
		if candidate.Spec.Template.Labels == nil {
			candidate.Spec.Template.Labels = map[string]string{}
		}
		candidate.Spec.Template.Labels[miniov1.ZoneLabel] = val
	}
	return candidate
}

// poolPods returns the pods of a pool StatefulSet from the pod informer.
func (c *Controller) poolPods(ss *appsv1.StatefulSet) ([]*corev1.Pod, error) {
	selector, err := metav1.LabelSelectorAsSelector(ss.Spec.Selector)
	if err != nil {
		return nil, err
	}
	objs, err := c.podInformer.GetIndexer().ByIndex(cache.NamespaceIndex, ss.Namespace)
	if err != nil {
		return nil, err
	}
	var pods []*corev1.Pod
	for _, obj := range objs {
		pod, ok := obj.(*corev1.Pod)
		if !ok || !selector.Matches(labels.Set(pod.Labels)) || !metav1.IsControlledBy(pod, ss) {
			continue
		}
		pods = append(pods, pod)
	}
	return pods, nil
}

// podsNotAdopted returns why the pods of a pool are not all its own yet, or
// "" when they are. A pool StatefulSet deleted with orphan propagation and
// created again (recreateStatefulSetForPolicy) leaves its pods without a
// controller, or with the deleted StatefulSet's until the garbage collector
// removes it, for a few seconds. Counted are only the pods the StatefulSet
// controller will take over: named <StatefulSet>-<ordinal>, not being
// deleted, with no controller or the deleted StatefulSet of the same name. A
// pod another controller owns is never adopted and holds nothing.
func (c *Controller) podsNotAdopted(pools []restartPool) string {
	for _, p := range pools {
		selector, err := metav1.LabelSelectorAsSelector(p.live.Spec.Selector)
		if err != nil {
			// restartView reports it
			return ""
		}
		objs, err := c.podInformer.GetIndexer().ByIndex(cache.NamespaceIndex, p.live.Namespace)
		if err != nil {
			return ""
		}
		for _, obj := range objs {
			pod, ok := obj.(*corev1.Pod)
			if !ok || pod.DeletionTimestamp != nil || !selector.Matches(labels.Set(pod.Labels)) ||
				!statefulSetMemberName(p.live.Name, pod.Name) {
				continue
			}
			owner := metav1.GetControllerOf(pod)
			if owner == nil || (owner.Kind == "StatefulSet" && owner.Name == p.live.Name && owner.UID != p.live.UID) {
				return fmt.Sprintf("waiting for StatefulSet %s to adopt pod %s", p.live.Name, pod.Name)
			}
		}
	}
	return ""
}

// statefulSetMemberName reports whether name is that of a pod of the
// StatefulSet ss: <ss>-<ordinal>.
func statefulSetMemberName(ss, name string) bool {
	ordinal, ok := strings.CutPrefix(name, ss+"-")
	if !ok || ordinal == "" {
		return false
	}
	for _, r := range ordinal {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// poolRevisions returns the ControllerRevisions of a pool StatefulSet by name:
// from the informer cache when it has every revision of need (the pods' own
// and the update revision), else from the API. A revision missing from a
// cache that lags would make a pod's revision unknown, which classifies as
// Servers and restarts every server (fork note 45).
func (c *Controller) poolRevisions(ctx context.Context, ss *appsv1.StatefulSet, need []string) (map[string]*appsv1.ControllerRevision, error) {
	selector, err := metav1.LabelSelectorAsSelector(ss.Spec.Selector)
	if err != nil {
		return nil, err
	}
	if c.revisionLister != nil {
		if cached, err := c.revisionLister.ControllerRevisions(ss.Namespace).List(selector); err == nil {
			revisions := map[string]*appsv1.ControllerRevision{}
			for _, revision := range cached {
				if metav1.IsControlledBy(revision, ss) {
					revisions[revision.Name] = revision
				}
			}
			complete := true
			for _, name := range need {
				if _, ok := revisions[name]; name != "" && !ok {
					complete = false
					break
				}
			}
			if complete {
				return revisions, nil
			}
		}
	}
	list, err := c.kubeClientSet.AppsV1().ControllerRevisions(ss.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return nil, err
	}
	revisions := map[string]*appsv1.ControllerRevision{}
	for i := range list.Items {
		if metav1.IsControlledBy(&list.Items[i], ss) {
			revisions[list.Items[i].Name] = &list.Items[i]
		}
	}
	return revisions, nil
}

// restartPreconditions gathers what a voluntary restart depends on.
func (c *Controller) restartPreconditions(tenant *miniov2.Tenant, pools []restartPool, view *restartView) restarts.Preconditions {
	p := restarts.Preconditions{
		Class:   view.class,
		Health:  tenant.Status.HealthStatus,
		Desired: map[string]*corev1.PodTemplateSpec{},
	}
	for _, pool := range pools {
		p.Pools = append(p.Pools, pool.live)
		if desired := view.desired[pool.live.Name]; desired != nil {
			p.Desired[pool.live.Name] = &desired.Spec.Template
		}
	}
	if tenant.HasKESEnabled() {
		kes, err := c.statefulSetLister.StatefulSets(tenant.Namespace).Get(tenant.KESStatefulSetName())
		if err != nil {
			// not there yet: not ready
			kes = &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: tenant.KESStatefulSetName(), Generation: 1}}
		}
		p.KES = kes
	}
	return p
}

// restartBlocked records the blockers and waits.
func (c *Controller) restartBlocked(ctx context.Context, tenant *miniov2.Tenant, view *restartView, blockers map[restarts.Blocker]string) (time.Duration, error) {
	status := tenant.Status.Restart
	names, message := blockerList(blockers)
	changed := status == nil || status.Target != view.target || status.Phase != miniov2.RestartPhaseBlocked || status.Message != message
	if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhaseBlocked, names, message); err != nil {
		return 0, err
	}
	if changed {
		c.recorder.Event(tenant, corev1.EventTypeWarning, "RestartBlocked",
			fmt.Sprintf("Restart to %s (class %s) waits: %s", view.target, view.class, message))
	}
	return restartBlockedRequeue, nil
}

// restartFailed records why the restart cannot start and tries again later.
func (c *Controller) restartFailed(ctx context.Context, tenant *miniov2.Tenant, view *restartView, reason, message string) (time.Duration, error) {
	status := tenant.Status.Restart
	changed := status == nil || status.Target != view.target || status.Phase != miniov2.RestartPhaseFailed || status.Message != message
	if _, err := c.setRestartStatus(ctx, tenant, view, miniov2.RestartPhaseFailed, nil, message); err != nil {
		return 0, err
	}
	if changed {
		c.recorder.Event(tenant, corev1.EventTypeWarning, reason, message)
	}
	return restartFailedRequeue, nil
}

// holdingWrite returns the blockers that keep the new templates from being
// written. A pod that cannot start on its revision needs the new template:
// for the classes Template and Sidecar it is replaced whatever holds. For a
// change MinIO compares between servers (ServersImage, Servers) every outdated
// pod is replaced with it, which the tenant's health does not hold back (a
// broken pod makes it unhealthy), but KES not ready or an OrderedReady pool
// with a probe still do. A template written while one of them holds would
// wait on an OnDelete StatefulSet, and any pod re-created meanwhile would
// start on it and could not join the others (fork note 39).
func holdingWrite(view *restartView, blockers map[restarts.Blocker]string, broken []restarts.PodState) map[restarts.Blocker]string {
	if len(broken) == 0 {
		return blockers
	}
	if view.class < restarts.ClassServersImage {
		return nil
	}
	holding := make(map[restarts.Blocker]string, len(blockers))
	for b, detail := range blockers {
		if b != restarts.BlockerTenantNotHealthy {
			holding[b] = detail
		}
	}
	return holding
}

func blockerList(blockers map[restarts.Blocker]string) ([]string, string) {
	names := make([]string, 0, len(blockers))
	for b := range blockers {
		names = append(names, string(b))
	}
	sort.Strings(names)
	details := make([]string, 0, len(names))
	for _, name := range names {
		details = append(details, blockers[restarts.Blocker(name)])
	}
	return names, strings.Join(details, "; ")
}

// setRestartStatus writes status.restart when it changed. Pre-pull pods exist
// only while the status is PrePulling: a write that enters another phase, or
// another target, deletes them first.
func (c *Controller) setRestartStatus(ctx context.Context, tenant *miniov2.Tenant, view *restartView, phase miniov2.RestartPhase, blockedBy []string, message string) (*miniov2.Tenant, error) {
	rs := &miniov2.RestartStatus{
		Target:    view.target,
		Class:     view.class.String(),
		Phase:     phase,
		PodsTotal: int32(len(view.states)),
		BlockedBy: blockedBy,
		Message:   message,
	}
	for _, s := range view.states {
		// a pod patched in place counts once its new containers run
		if ok, _ := restarts.PatchVerified(s.Pod, view.target); s.Class == restarts.ClassNone && ok {
			rs.PodsUpdated++
		}
	}
	old := tenant.Status.Restart.DeepCopy()
	if old != nil && old.Target == view.target && old.StartedAt != nil {
		rs.StartedAt = old.StartedAt
	} else {
		now := metav1.Now()
		rs.StartedAt = &now
	}
	if equality.Semantic.DeepEqual(tenant.Status.Restart, rs) {
		return tenant, nil
	}
	if phase != miniov2.RestartPhasePrePulling && (old == nil || old.Phase != phase || old.Target != view.target) {
		// The pre-pull is over, or never got as far as the status: the
		// templates are written, the restart is held or refused, the Tenant
		// went back, or another change replaced it. Its pods would otherwise
		// stay, one in ImagePullBackOff holding its share of the quota (fork
		// notes 42, 49). This includes pods created by a sync whose write of
		// PrePulling failed, and the pods of a pre-pull refused part way by
		// the quota. They go before the write: a delete that fails leaves the
		// status as it was, and the next sync does both again.
		if err := c.deletePrePullPods(ctx, tenant); err != nil {
			return tenant, err
		}
	}
	if _, err := c.writeTenantStatus(ctx, tenant, true, func(status *miniov2.TenantStatus) {
		status.Restart = rs
	}); err != nil {
		return tenant, err
	}
	return tenant, nil
}

// clearRestartStatus removes status.restart and the pre-pull pods of a tenant
// whose restarts went back to the StatefulSet (v1.min.io/restarts:
// statefulset): an Operator-driven restart left there would show a phase and
// a target nothing works on any more (fork note 42).
func (c *Controller) clearRestartStatus(ctx context.Context, tenant *miniov2.Tenant) (*miniov2.Tenant, error) {
	if tenant.Status.Restart == nil {
		return tenant, nil
	}
	if err := c.deletePrePullPods(ctx, tenant); err != nil {
		return tenant, err
	}
	// whatever the spec is now, the restart is not the Operator's any more
	return c.writeTenantStatus(ctx, tenant, false, func(status *miniov2.TenantStatus) {
		status.Restart = nil
	})
}

// validateRestart asks the API server, without writing, whether a pod from
// each new template would be accepted: Pod Security, quotas, webhooks.
//
// The dry run asks for one pod more than the tenant has, so a quota with no
// room for it refuses the pod although the restart only replaces pods. The
// quota is the last admission step: a refusal by it means everything else
// accepted the pod. It is not an error when the restart re-creates no pod of
// the pool with more resources than it has now (replacesPodsWithin).
func (c *Controller) validateRestart(ctx context.Context, view *restartView) error {
	for _, name := range sortedNames(view.desired) {
		pod := checkPod(view.desired[name])
		_, err := c.kubeClientSet.CoreV1().Pods(pod.Namespace).Create(ctx, pod, metav1.CreateOptions{
			DryRun: []string{metav1.DryRunAll},
		})
		if err == nil {
			continue
		}
		if quotaExceeded(err) && replacesPodsWithin(view, name) {
			klog.V(2).Infof("restart of StatefulSet %s/%s: the quota has no room for one more pod; the restart replaces pods within the resources they have: %v",
				pod.Namespace, name, err)
			continue
		}
		return fmt.Errorf("pool StatefulSet %s: %w", name, err)
	}
	return nil
}

// quotaExceeded reports whether a create was refused by a ResourceQuota for
// lack of room (the quota admission plugin's "exceeded quota: ...").
func quotaExceeded(err error) bool {
	return k8serrors.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota")
}

// replacesPodsWithin reports whether the restart re-creates the pods of the
// pool StatefulSet name within the resources they have now: the pool has all
// its replicas, and every outdated pod of it was created from a template that
// counts at least as much against a quota as the new one (resourcesWithin).
// Then the namespace's quota usage does not grow by the restart.
//
// A pool short of replicas (a new pool, or one whose pods the quota did not
// let in) needs room for the missing pods: its refusal stands. Without that
// check a pool with no outdated pod passed, and an expansion that does not
// fit the quota restarted the other pools with arguments naming a pool whose
// servers never come; MinIO then waits for its drives at start-up and the
// tenant is down (fork note 38).
func replacesPodsWithin(view *restartView, name string) bool {
	desired := view.desired[name]
	if desired == nil {
		return false
	}
	replicas := int32(1)
	if desired.Spec.Replicas != nil {
		replicas = *desired.Spec.Replicas
	}
	var pods int32
	for _, s := range view.states {
		if ss := statefulSetOf(view, s.Pod); ss == nil || ss.Name != name {
			continue
		}
		if phase := s.Pod.Status.Phase; phase == corev1.PodFailed || phase == corev1.PodSucceeded {
			// An evicted or ended pod holds no quota; the StatefulSet
			// controller replaces it, and its replacement needs room (fork
			// note 52).
			continue
		}
		pods++
		if s.Class == restarts.ClassNone {
			continue
		}
		if s.Template == nil || !resourcesWithin(&desired.Spec.Template, s.Template) {
			return false
		}
	}
	return pods >= replicas
}

// resourcesWithin reports whether a pod from the template want counts no
// more against a quota than a pod from have:
//   - the same overhead, runtime class and priority class (a priority class
//     can select another quota scope);
//   - the same containers and init containers, each with the same restart
//     policy and the same requests and limits set, none of them higher.
//
// A request or limit set on one side only is not within: a limit range may
// fill in a default, and a quota may require it.
func resourcesWithin(want, have *corev1.PodTemplateSpec) bool {
	if !equality.Semantic.DeepEqual(want.Spec.Overhead, have.Spec.Overhead) ||
		!equality.Semantic.DeepEqual(want.Spec.RuntimeClassName, have.Spec.RuntimeClassName) ||
		want.Spec.PriorityClassName != have.Spec.PriorityClassName {
		return false
	}
	return containersWithin(want.Spec.InitContainers, have.Spec.InitContainers) &&
		containersWithin(want.Spec.Containers, have.Spec.Containers)
}

func containersWithin(want, have []corev1.Container) bool {
	if len(want) != len(have) {
		return false
	}
	byName := make(map[string]corev1.Container, len(have))
	for _, ctr := range have {
		byName[ctr.Name] = ctr
	}
	for _, ctr := range want {
		h, ok := byName[ctr.Name]
		if !ok || !quantitiesWithin(ctr.Resources.Requests, h.Resources.Requests) || !quantitiesWithin(ctr.Resources.Limits, h.Resources.Limits) ||
			!equality.Semantic.DeepEqual(ctr.RestartPolicy, h.RestartPolicy) {
			// an init container with restartPolicy Always (a native sidecar)
			// counts on top of the containers, not as their maximum
			return false
		}
	}
	return true
}

// quantitiesWithin reports whether want and have set the same resources and
// none of want is above have.
func quantitiesWithin(want, have corev1.ResourceList) bool {
	if len(want) != len(have) {
		return false
	}
	for name, q := range want {
		h, ok := have[name]
		if !ok || q.Cmp(h) > 0 {
			return false
		}
	}
	return true
}

// checkPod is the pod the StatefulSet would create as its first replica,
// for a dry-run create: the template with the volumes of the claim
// templates bound to the claims of replica 0.
func checkPod(ss *appsv1.StatefulSet) *corev1.Pod {
	template := ss.Spec.Template.DeepCopy()
	pod := &corev1.Pod{
		ObjectMeta: template.ObjectMeta,
		Spec:       template.Spec,
	}
	pod.Namespace = ss.Namespace
	// replica 0 exists: a name of its own, never stored (dry-run)
	pod.Name = ss.Name + "-restart-check"
	pod.Spec.Hostname = ss.Name + "-0"
	pod.Spec.Subdomain = ss.Spec.ServiceName
	for _, claim := range ss.Spec.VolumeClaimTemplates {
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
			Name: claim.Name,
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
				ClaimName: claim.Name + "-" + ss.Name + "-0",
			}},
		})
	}
	return pod
}

// prePullImage is an image a pre-pull pod pulls: the container of the pod
// template it is the new image of, and a command that ends at once in it.
type prePullImage struct {
	container string
	image     string
	command   []string
	args      []string
}

// minioPrePull pulls the MinIO image.
func minioPrePull(image string) prePullImage {
	return prePullImage{container: miniov2.MinIOServerName, image: image, command: []string{"minio"}, args: []string{"--version"}}
}

// sidecarPrePull pulls the Operator's sidecar image (it also runs the init
// container); its entrypoint prints the version and exits.
func sidecarPrePull(image string) prePullImage {
	return prePullImage{container: "sidecar", image: image, args: []string{"--version"}}
}

// prePullNames lists the images, for the status and the events.
func prePullNames(images []prePullImage) string {
	names := make([]string, 0, len(images))
	for _, img := range images {
		names = append(names, img.image)
	}
	return strings.Join(names, ", ")
}

// prePullNeeded returns the new images and the nodes they must be pulled on
// before the restart: the new MinIO image and the new sidecar image, each on
// the nodes of the outdated pods whose revision runs another one. The kubelet
// stops a container whose image changed before it pulls the new one. An
// image whose pull policy is Never is not pulled.
func prePullNeeded(view *restartView) ([]prePullImage, []string) {
	names := sortedNames(view.desired)
	if len(names) == 0 {
		return nil, nil
	}
	desired := &view.desired[names[0]].Spec.Template
	var images []prePullImage
	nodes := map[string]bool{}
	for _, want := range []struct {
		container string
		pull      func(string) prePullImage
	}{
		{miniov2.MinIOServerName, minioPrePull},
		{"sidecar", sidecarPrePull},
	} {
		ctr := templateContainer(desired, want.container)
		if ctr == nil || ctr.Image == "" || ctr.ImagePullPolicy == corev1.PullNever {
			continue
		}
		needed := false
		for _, s := range view.states {
			if s.Class == restarts.ClassNone || s.Pod.Spec.NodeName == "" {
				continue
			}
			if have := templateContainer(s.Template, want.container); have == nil || have.Image != ctr.Image {
				nodes[s.Pod.Spec.NodeName] = true
				needed = true
			}
		}
		if needed {
			images = append(images, want.pull(ctr.Image))
		}
	}
	list := make([]string, 0, len(nodes))
	for node := range nodes {
		list = append(list, node)
	}
	sort.Strings(list)
	return images, list
}

// nodeTemplate is the desired template of the pool whose outdated pod runs on
// node: the pre-pull pod on that node takes its security context, runtime
// class and priority class (fork note 42). The first pool's when none is found.
func nodeTemplate(view *restartView, node string) *corev1.PodTemplateSpec {
	for _, s := range view.states {
		if s.Class == restarts.ClassNone || s.Pod.Spec.NodeName != node {
			continue
		}
		if ss := statefulSetOf(view, s.Pod); ss != nil && view.desired[ss.Name] != nil {
			return &view.desired[ss.Name].Spec.Template
		}
	}
	return &view.desired[sortedNames(view.desired)[0]].Spec.Template
}

// templateContainer returns the container name of template, nil when the
// template or the container is missing.
func templateContainer(template *corev1.PodTemplateSpec, name string) *corev1.Container {
	if template == nil {
		return nil
	}
	for i := range template.Spec.Containers {
		if template.Spec.Containers[i].Name == name {
			return &template.Spec.Containers[i]
		}
	}
	return nil
}

// prePullPod is a pod that pulls images on node and exits: one container per
// image, with the security context of the template's container it is the
// new image of.
func prePullPod(tenant *miniov2.Tenant, template *corev1.PodTemplateSpec, target string, images []prePullImage, node string) *corev1.Pod {
	limits := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("100m"),
		corev1.ResourceMemory: resource.MustParse("128Mi"),
	}
	containers := make([]corev1.Container, 0, len(images))
	for i, img := range images {
		var securityContext *corev1.SecurityContext
		for _, ctr := range template.Spec.Containers {
			if ctr.Name == img.container && ctr.SecurityContext != nil {
				securityContext = ctr.SecurityContext.DeepCopy()
			}
		}
		name := "pull"
		if i > 0 {
			name = fmt.Sprintf("pull-%d", i)
		}
		containers = append(containers, corev1.Container{
			Name:            name,
			Image:           img.image,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Command:         img.command,
			Args:            img.args,
			SecurityContext: securityContext,
			Resources:       corev1.ResourceRequirements{Requests: limits, Limits: limits},
		})
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      prePullPodName(tenant, target, node),
			Namespace: tenant.Namespace,
			Labels: map[string]string{
				prePullLabel:                    tenant.Name,
				miniov2.RestartTargetAnnotation: target,
			},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(tenant, schema.GroupVersionKind{
				Group:   miniov2.SchemeGroupVersion.Group,
				Version: miniov2.SchemeGroupVersion.Version,
				Kind:    miniov2.MinIOCRDResourceKind,
			})},
		},
		Spec: corev1.PodSpec{
			NodeName:           node,
			RestartPolicy:      corev1.RestartPolicyNever,
			ImagePullSecrets:   template.Spec.ImagePullSecrets,
			SecurityContext:    template.Spec.SecurityContext.DeepCopy(),
			ServiceAccountName: template.Spec.ServiceAccountName,
			// the node's runtime and the quota scope of the tenant's pods
			RuntimeClassName:             template.Spec.RuntimeClassName,
			PriorityClassName:            template.Spec.PriorityClassName,
			AutomountServiceAccountToken: new(bool),
			// the node already runs a server of the tenant
			Tolerations: []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			Containers:  containers,
		},
	}
}

// prePullPodName names the pre-pull pod of target on node: the same for a
// node in every sync, whatever the other nodes are.
func prePullPodName(tenant *miniov2.Tenant, target, node string) string {
	sum := sha256.Sum256([]byte(node))
	return fmt.Sprintf("%s-prepull-%s-%s", tenant.Name, target[:8], hex.EncodeToString(sum[:])[:8])
}

const (
	// prePullRetry is how long a pre-pull pod that failed without pulling
	// (refused by its node's kubelet, evicted) stays before it is replaced.
	prePullRetry = time.Minute
	// prePullSlow is after how long a pre-pull pod that has not started is
	// named in the status.
	prePullSlow = 5 * time.Minute
)

// prePull makes sure a pre-pull pod of the target is on every node of nodes
// and reports whether each has pulled the images. Until then message names
// the pods that fail or take long. A pod that failed without pulling is
// replaced after prePullRetry; one whose node is gone is deleted by the pod
// garbage collector, and its node is no longer in nodes.
func (c *Controller) prePull(ctx context.Context, tenant *miniov2.Tenant, view *restartView, images []prePullImage, nodes []string) (bool, string, error) {
	list, err := c.kubeClientSet.CoreV1().Pods(tenant.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set{prePullLabel: tenant.Name, miniov2.RestartTargetAnnotation: view.target}.String(),
	})
	if err != nil {
		return false, "", err
	}
	now := time.Now()
	byNode := map[string]*corev1.Pod{}
	for i := range list.Items {
		byNode[list.Items[i].Spec.NodeName] = &list.Items[i]
	}
	for _, node := range nodes {
		pod := byNode[node]
		if pod != nil && pod.DeletionTimestamp == nil && prePullFailed(pod) && now.Sub(pod.CreationTimestamp.Time) > prePullRetry {
			uid := pod.UID
			if err := c.kubeClientSet.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{
				Preconditions: &metav1.Preconditions{UID: &uid},
			}); err != nil && !k8serrors.IsNotFound(err) {
				return false, "", err
			}
			continue
		}
		if pod != nil {
			continue
		}
		pod = prePullPod(tenant, nodeTemplate(view, node), view.target, images, node)
		if _, err := c.kubeClientSet.CoreV1().Pods(tenant.Namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil && !k8serrors.IsAlreadyExists(err) {
			return false, "", fmt.Errorf("pre-pull pod %s: %w", pod.Name, err)
		}
	}
	done, message := prePullProgress(list.Items, nodes, now)
	return done, message, nil
}

// prePullPulled reports whether every container of the pod ran, whatever
// its exit code: every image is on the node.
func prePullPulled(pod *corev1.Pod) bool {
	if len(pod.Status.ContainerStatuses) < len(pod.Spec.Containers) || len(pod.Status.ContainerStatuses) == 0 {
		return false
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Terminated == nil && status.State.Running == nil {
			return false
		}
	}
	return true
}

// prePullFailed reports whether the pod ended without pulling: its node's
// kubelet refused it (OutOfcpu, OutOfpods, ...) or evicted it.
func prePullFailed(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodFailed && !prePullPulled(pod)
}

// prePullProgress reports whether a pre-pull pod has pulled the images on
// every node of nodes, and names the pods that fail or take long.
func prePullProgress(pods []corev1.Pod, nodes []string, now time.Time) (bool, string) {
	byNode := map[string]*corev1.Pod{}
	for i := range pods {
		byNode[pods[i].Spec.NodeName] = &pods[i]
	}
	done := true
	var problems []string
	for _, node := range nodes {
		pod := byNode[node]
		if pod == nil {
			done = false
			continue
		}
		if prePullPulled(pod) {
			continue
		}
		done = false
		switch {
		case prePullFailed(pod):
			reason := pod.Status.Reason
			if reason == "" {
				reason = "Failed"
			}
			problems = append(problems, fmt.Sprintf("%s on %s: %s", pod.Name, node, reason))
		case prePullWaiting(pod) != "":
			problems = append(problems, fmt.Sprintf("%s on %s: %s", pod.Name, node, prePullWaiting(pod)))
		case now.Sub(pod.CreationTimestamp.Time) > prePullSlow:
			problems = append(problems, fmt.Sprintf("%s on %s: not started for %s", pod.Name, node,
				now.Sub(pod.CreationTimestamp.Time).Round(time.Minute)))
		}
	}
	sort.Strings(problems)
	return done, strings.Join(problems, "; ")
}

// prePullWaiting returns why the pod's pull fails, "" when it does not.
func prePullWaiting(pod *corev1.Pod) string {
	for _, status := range pod.Status.ContainerStatuses {
		if w := status.State.Waiting; w != nil && (w.Reason == "ErrImagePull" || w.Reason == "ImagePullBackOff" || w.Reason == "InvalidImageName") {
			return w.Reason
		}
	}
	return ""
}

// deletePrePullPods removes every pre-pull pod of the tenant.
func (c *Controller) deletePrePullPods(ctx context.Context, tenant *miniov2.Tenant) error {
	return c.kubeClientSet.CoreV1().Pods(tenant.Namespace).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{
		LabelSelector: labels.Set{prePullLabel: tenant.Name}.String(),
	})
}

// writePoolTemplates writes every pool's candidate with the target. A crash
// between two pools is a normal in-progress state: the next sync writes the
// rest towards the same target.
func (c *Controller) writePoolTemplates(ctx context.Context, view *restartView) error {
	for _, name := range sortedNames(view.candidate) {
		ss := view.candidate[name].DeepCopy()
		if ss.Annotations == nil {
			ss.Annotations = map[string]string{}
		}
		ss.Annotations[miniov2.RestartTargetAnnotation] = view.target
		if _, err := c.kubeClientSet.AppsV1().StatefulSets(ss.Namespace).Update(ctx, ss, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("writing the template of StatefulSet %s/%s: %w", ss.Namespace, ss.Name, err)
		}
	}
	return nil
}

// deleteRestartPod deletes a pod, by its UID, and remembers the deletion.
func (c *Controller) deleteRestartPod(ctx context.Context, key string, pod *corev1.Pod) error {
	if pod.DeletionTimestamp != nil {
		return nil
	}
	uid := pod.UID
	// Expected before the request: the informer may see the pod go before
	// Delete returns.
	c.restartExpectations.ExpectDeletion(key, uid)
	err := c.kubeClientSet.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	})
	if err != nil {
		c.restartExpectations.ForgetDeletion(key, uid)
	}
	if k8serrors.IsNotFound(err) || k8serrors.IsConflict(err) {
		// gone, or already another pod of that name
		return nil
	}
	if err != nil {
		return fmt.Errorf("deleting pod %s/%s: %w", pod.Namespace, pod.Name, err)
	}
	return nil
}

// deleteRestartPods deletes the pods concurrently, so that the last delete
// does not wait for the API server's answers to all the others: one after
// another they spread over 0.75-1.9 s on a 7-server tenant, 5.7 s while the
// API server was slow (issue #74), and every server deleted first stayed
// down that much longer (fork note 62). A pod that cannot be deleted does
// not hold back the others; the errors are returned together.
func (c *Controller) deleteRestartPods(ctx context.Context, key string, pods []restarts.PodState) error {
	errs := make([]error, len(pods))
	var wg sync.WaitGroup
	for i, s := range pods {
		wg.Go(func() {
			errs[i] = c.deleteRestartPod(ctx, key, s.Pod)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// observePodDeletion is called by the pod informer when a pod is gone.
func (c *Controller) observePodDeletion(obj interface{}) {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			return
		}
		if pod, ok = tombstone.Obj.(*corev1.Pod); !ok {
			return
		}
	}
	if tenant, ok := pod.Labels[miniov2.TenantLabel]; ok {
		c.restartExpectations.DeletionObserved(pod.Namespace+"/"+tenant, pod.UID)
	}
}

func brokenPods(states []restarts.PodState) []restarts.PodState {
	var broken []restarts.PodState
	for _, s := range states {
		if s.Unstartable && s.Class != restarts.ClassNone {
			broken = append(broken, s)
		}
	}
	return broken
}

func outdated(states []restarts.PodState) []restarts.PodState {
	var out []restarts.PodState
	for _, s := range states {
		if s.Class != restarts.ClassNone {
			out = append(out, s)
		}
	}
	return out
}

// podsReady reports whether every pool has all its replicas, Ready and not
// being deleted.
func podsReady(view *restartView, pools []restartPool) bool {
	want := 0
	for _, p := range pools {
		if p.live.Spec.Replicas != nil {
			want += int(*p.live.Spec.Replicas)
		}
	}
	if len(view.states) < want {
		return false
	}
	for _, s := range view.states {
		if s.Pod.DeletionTimestamp != nil || !podReady(s.Pod) {
			return false
		}
	}
	return true
}

func podReady(pod *corev1.Pod) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// nextTemplatePod returns the next pod to restart for a change of the class
// Template, or nil and why it waits. The next pod goes only when every pod
// of the tenant is back and Ready and every server sees every drive again:
// one server away at a time.
func (c *Controller) nextTemplatePod(ctx context.Context, tenant *miniov2.Tenant, view *restartView, pools []restartPool, tenantConfiguration map[string][]byte) (*corev1.Pod, string) {
	pending := outdated(view.states)
	if len(pending) == 0 {
		return nil, ""
	}
	for _, s := range view.states {
		if s.Class == restarts.ClassNone && s.Unstartable {
			return nil, fmt.Sprintf("pod %s does not start on the new template: %s", s.Pod.Name, s.Reason)
		}
	}
	if !podsReady(view, pools) {
		return nil, "waiting for every pod to be Ready"
	}
	// A pod is Ready as soon as its server listens, and a server answers
	// /minio/health/cluster with 200 with just a quorum of drives: neither
	// says that the servers see each other again. Each server's own view of
	// the drives does.
	if ok, why := c.serversSeeAllDrives(ctx, tenant, view.states, tenantConfiguration); !ok {
		return nil, "waiting for every server to see every drive: " + why
	}
	return pending[0].Pod, ""
}

// serversSeeAllDrives reports whether every pod's own MinIO server sees
// every drive of the tenant online. The admin StorageInfo is answered from
// the drive slots of the server asked: a peer's drives it has not
// reconnected yet show as offline there.
func (c *Controller) serversSeeAllDrives(ctx context.Context, tenant *miniov2.Tenant, states []restarts.PodState, tenantConfiguration map[string][]byte) (bool, string) {
	for _, s := range states {
		address := fmt.Sprintf("%s:%d", tenant.MinIOHLPodHostname(s.Pod.Name), miniov2.MinIOPort)
		clnt, err := tenant.NewMinIOAdminForAddress(address, tenantConfiguration, c.getTransport())
		if err != nil {
			return false, fmt.Sprintf("server %s: %v", s.Pod.Name, err)
		}
		sctx, cancel := context.WithTimeout(ctx, restartStorageInfoWindow)
		info, err := clnt.StorageInfo(sctx)
		cancel()
		if err != nil {
			return false, fmt.Sprintf("server %s: %v", s.Pod.Name, err)
		}
		offline := 0
		for _, disk := range info.Disks {
			if disk.State != madmin.DriveStateOk {
				offline++
			}
		}
		klog.V(2).Infof("'%s/%s' restart: server %s (pod uid %s) sees %d of %d drives not ok",
			tenant.Namespace, tenant.Name, s.Pod.Name, s.Pod.UID, offline, len(info.Disks))
		if offline > 0 || len(info.Disks) == 0 {
			return false, fmt.Sprintf("server %s sees %d of %d drives not ok", s.Pod.Name, offline, len(info.Disks))
		}
	}
	return true, ""
}

// patchPodMetadata gives each outdated pod the labels and annotations of the
// target and its update revision: a change of the class Metadata.
func (c *Controller) patchPodMetadata(ctx context.Context, view *restartView) error {
	for _, s := range outdated(view.states) {
		ss := statefulSetOf(view, s.Pod)
		if ss == nil {
			continue
		}
		patch, err := metadataPatch(s.Template, &view.desired[ss.Name].Spec.Template, ss.Status.UpdateRevision)
		if err != nil {
			return err
		}
		if _, err := c.kubeClientSet.CoreV1().Pods(s.Pod.Namespace).Patch(ctx, s.Pod.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("patching pod %s/%s: %w", s.Pod.Namespace, s.Pod.Name, err)
		}
	}
	return nil
}

// relabelPods moves pods whose revision differs from the update revision
// only in its serialization (nothing differs after defaulting) to the update
// revision, without a restart.
func (c *Controller) relabelPods(ctx context.Context, view *restartView) error {
	for _, s := range view.states {
		ss := statefulSetOf(view, s.Pod)
		if ss == nil || ss.Status.UpdateRevision == "" || s.Revision == ss.Status.UpdateRevision || s.Class != restarts.ClassNone {
			continue
		}
		if !view.updateMatches[ss.Name] {
			// The StatefulSet controller has not caught up with the template
			// written last (a change taken back): its update revision records
			// another template, and stamped on these pods it would make them
			// outdated (fork note 39).
			continue
		}
		patch, err := json.Marshal(map[string]interface{}{"metadata": map[string]interface{}{
			"labels": map[string]string{appsv1.ControllerRevisionHashLabelKey: ss.Status.UpdateRevision},
		}})
		if err != nil {
			return err
		}
		if _, err := c.kubeClientSet.CoreV1().Pods(s.Pod.Namespace).Patch(ctx, s.Pod.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("relabelling pod %s/%s: %w", s.Pod.Namespace, s.Pod.Name, err)
		}
	}
	return nil
}

// metadataPatch is a merge patch that turns the labels and annotations of
// the template from into those of to, and sets the revision label.
func metadataPatch(from, to *corev1.PodTemplateSpec, revision string) ([]byte, error) {
	if from == nil {
		return nil, errors.New("the pod's revision is unknown")
	}
	labelPatch := map[string]interface{}{}
	for k := range from.Labels {
		if _, ok := to.Labels[k]; !ok {
			labelPatch[k] = nil
		}
	}
	for k, v := range to.Labels {
		labelPatch[k] = v
	}
	labelPatch[appsv1.ControllerRevisionHashLabelKey] = revision
	annotationPatch := map[string]interface{}{}
	for k := range from.Annotations {
		if _, ok := to.Annotations[k]; !ok {
			annotationPatch[k] = nil
		}
	}
	for k, v := range to.Annotations {
		annotationPatch[k] = v
	}
	return json.Marshal(map[string]interface{}{"metadata": map[string]interface{}{
		"labels":      labelPatch,
		"annotations": annotationPatch,
	}})
}

// statefulSetOf returns the live StatefulSet that owns pod.
func statefulSetOf(view *restartView, pod *corev1.Pod) *appsv1.StatefulSet {
	for _, ss := range view.live {
		if metav1.IsControlledBy(pod, ss) {
			return ss
		}
	}
	return nil
}

// errPatchRefused wraps why a pod cannot be patched in place; the pod is
// deleted instead.
type errPatchRefused struct{ reason string }

// errPodGone: the pod to patch is gone (NotFound). Nothing was patched; the
// StatefulSet creates it again from the update revision.
var errPodGone = errors.New("the pod is gone")

func (e *errPatchRefused) Error() string { return e.reason }

// patchInPlace brings an outdated pod to the target by one Update of its
// images, metadata and revision label (restarts.InPlacePod). The pod as the
// informer saw it carries its resourceVersion: a pod changed since is a
// conflict, patched in the next sync. A pod that cannot be patched gives an
// *errPatchRefused.
func (c *Controller) patchInPlace(ctx context.Context, view *restartView, s restarts.PodState) error {
	ss := statefulSetOf(view, s.Pod)
	switch {
	case ss == nil:
		return &errPatchRefused{"it has no pool StatefulSet"}
	case s.Template == nil:
		return &errPatchRefused{"its revision is unknown"}
	case restarts.ImagesRewritten(s.Pod, s.Template):
		// a mutating webhook rewrites images on create: a patched image
		// would not be the one it makes
		return &errPatchRefused{"its images differ from its revision's (rewritten when it was created)"}
	case !view.updateMatches[ss.Name]:
		// checked by updateRevisionsReady before: a pod deleted now would
		// come back on the old revision
		return fmt.Errorf("the update revision %s of %s does not record the target", ss.Status.UpdateRevision, ss.Name)
	}
	pod, err := restarts.InPlacePod(s.Pod, s.Template, &view.desired[ss.Name].Spec.Template, ss.Status.UpdateRevision, view.target)
	if err != nil {
		return &errPatchRefused{err.Error()}
	}
	_, err = c.kubeClientSet.CoreV1().Pods(pod.Namespace).Update(ctx, pod, metav1.UpdateOptions{})
	switch {
	case err == nil:
		return nil
	case k8serrors.IsNotFound(err):
		return errPodGone
	case k8serrors.IsForbidden(err), k8serrors.IsInvalid(err):
		// a webhook or a policy refuses the update of a pod
		return &errPatchRefused{fmt.Sprintf("the update was refused: %v", err)}
	case k8serrors.IsConflict(err):
		return err
	}
	return fmt.Errorf("patching pod %s/%s in place: %w", s.Pod.Namespace, s.Pod.Name, err)
}

// patchOrDelete patches an outdated pod in place, or deletes it when it
// cannot be patched; patched says which.
func (c *Controller) patchOrDelete(ctx context.Context, tenant *miniov2.Tenant, key string, view *restartView, s restarts.PodState) (bool, error) {
	err := c.patchInPlace(ctx, view, s)
	if errors.Is(err, errPodGone) {
		return false, nil
	}
	var refused *errPatchRefused
	if !errors.As(err, &refused) {
		return err == nil, err
	}
	if err := c.deleteRestartPod(ctx, key, s.Pod); err != nil {
		return false, err
	}
	c.recorder.Event(tenant, corev1.EventTypeWarning, "RestartPatchFallback",
		fmt.Sprintf("Pod %s deleted instead of patched in place for the target %s: %s", s.Pod.Name, view.target, refused.reason))
	return false, nil
}

// updateRevisionsReady returns "" when the update revision of every pool
// with an outdated pod records the target, so that a pod may be labeled
// with it; otherwise why the patch waits.
func updateRevisionsReady(view *restartView) string {
	for _, s := range outdated(view.states) {
		if ss := statefulSetOf(view, s.Pod); ss != nil && !view.updateMatches[ss.Name] {
			return fmt.Sprintf("waiting for the update revision of %s to record the target (now %q)", ss.Name, ss.Status.UpdateRevision)
		}
	}
	return ""
}

// restartAllServers brings every outdated pod to the target at once: for a
// change of the class ServersImage by a patch in place (only the patched
// containers restart), for the class Servers by deleting the pods. A
// non-empty wait says why nothing was done yet.
func (c *Controller) restartAllServers(ctx context.Context, tenant *miniov2.Tenant, key string, view *restartView, detail string) (string, error) {
	pods := outdated(view.states)
	if view.class != restarts.ClassServersImage {
		if err := c.deleteRestartPods(ctx, key, pods); err != nil {
			return "", err
		}
		c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartServers",
			fmt.Sprintf("Every outdated pod deleted at once%s (class %s, target %s)", detail, view.class, view.target))
		return "", nil
	}
	if wait := updateRevisionsReady(view); wait != "" {
		return wait, nil
	}
	// Every pod in one round: a conflict on one pod (the informer behind a
	// status update of the kubelet) does not hold back the others; that pod
	// is patched in the next sync (fork note 40).
	patched := 0
	var conflict error
	for _, s := range pods {
		ok, err := c.patchOrDelete(ctx, tenant, key, view, s)
		if k8serrors.IsConflict(err) {
			conflict = err
			continue
		}
		if err != nil {
			return "", err
		}
		if ok {
			patched++
		}
	}
	switch {
	case patched > 0:
		c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartImagesPatched",
			fmt.Sprintf("%d of %d outdated pods patched in place at once%s (class %s, target %s)", patched, len(pods), detail, view.class, view.target))
	case conflict == nil:
		// every pod was deleted instead (RestartPatchFallback) or is gone
		c.recorder.Event(tenant, corev1.EventTypeNormal, "RestartServers",
			fmt.Sprintf("No outdated pod could be patched in place: every one deleted at once%s (class %s, target %s)", detail, view.class, view.target))
	}
	return "", conflict
}

// nextSidecarPod returns the next pod to patch for a change of the class
// Sidecar, or nil and why it waits: the previous patch has taken effect and
// every pod is Ready, so at most one pod is out of the Service at a time.
//
// A pod on the target without a record of a patch for it was re-created: a
// patch refused and the pod deleted instead (patchOrDelete). Its server
// restarted, so, as for the class Template, the next pod goes only once every
// server sees every drive again (fork note 39).
func (c *Controller) nextSidecarPod(ctx context.Context, tenant *miniov2.Tenant, view *restartView, pools []restartPool, tenantConfiguration map[string][]byte) (*restarts.PodState, string) {
	pending := outdated(view.states)
	if len(pending) == 0 {
		return nil, ""
	}
	for _, s := range view.states {
		if s.Class == restarts.ClassNone && s.Unstartable {
			return nil, fmt.Sprintf("pod %s does not start on the new template: %s", s.Pod.Name, s.Reason)
		}
	}
	if ok, why := patchesVerified(view); !ok {
		return nil, "waiting: " + why
	}
	if !podsReady(view, pools) {
		return nil, "waiting for every pod to be Ready"
	}
	if wait := updateRevisionsReady(view); wait != "" {
		return nil, wait
	}
	for _, s := range view.states {
		if s.Class == restarts.ClassNone && !restarts.PatchedFor(s.Pod, view.target) {
			if ok, why := c.serversSeeAllDrives(ctx, tenant, view.states, tenantConfiguration); !ok {
				return nil, "waiting for every server to see every drive: " + why
			}
			break
		}
	}
	return &pending[0], ""
}

// patchesVerified reports whether every pod patched in place for the target
// runs its new containers (restarts.PatchVerified), and names the first one
// that does not.
func patchesVerified(view *restartView) (bool, string) {
	for _, s := range view.states {
		if ok, why := restarts.PatchVerified(s.Pod, view.target); !ok {
			return false, why
		}
	}
	return true, ""
}

func sortedNames(m map[string]*appsv1.StatefulSet) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
