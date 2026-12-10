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
	"fmt"
	"maps"
	"strings"
	"time"

	miniov1 "github.com/minio/operator/pkg/apis/minio.min.io/v1"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/resources/statefulsets"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

// restartMode is how the pods of a tenant come to its pod templates (fork
// note 48): restarted by the Operator (operatorRestarts, the default, fork
// note 22) or by the StatefulSet controller (statefulSetRestarts, with
// v1.min.io/restarts: statefulset). syncHandler is the same for both but at
// these points, in the order it reaches them.
type restartMode interface {
	// newPool handles a pool that is not initialized yet, before it is
	// marked initialized. anyInitialized says whether the tenant has an
	// initialized pool; initializedPool is the last one before this pool in
	// the spec. wait keeps the pool uninitialized for now; restarted ends
	// the sync with ErrMinIORestarting once the pool is marked.
	newPool(ctx context.Context, s *tenantSync, anyInitialized bool, initializedPool miniov2.Pool) (wait, restarted bool, err error)
	// beforeUpdate runs once every pool is initialized, before the pools'
	// StatefulSets are updated.
	beforeUpdate(ctx context.Context, s *tenantSync) (*Result, error)
	// writeTemplate brings a pool's StatefulSet whose template differs from
	// the Tenant's to it, and returns the StatefulSet as it is then.
	writeTemplate(ctx context.Context, s *tenantSync, existingStatefulSet, expectedStatefulSet *appsv1.StatefulSet) (*appsv1.StatefulSet, *Result)
	// restartForConfig runs for each pool kept for the restart.
	restartForConfig(ctx context.Context, s *tenantSync, existingStatefulSet, expectedStatefulSet *appsv1.StatefulSet) error
	// afterUpdate runs once every pool's StatefulSet is updated.
	afterUpdate(ctx context.Context, s *tenantSync) (*Result, error)
}

// restartModeFor returns the restart mode of the tenant.
func (c *Controller) restartModeFor(tenant *miniov2.Tenant) restartMode {
	if tenant.RestartsByOperator() {
		return operatorRestarts{c}
	}
	return statefulSetRestarts{c}
}

// operatorRestarts: the Operator brings the pods to the Tenant's templates
// itself, after the pool loop (syncRestarts, fork note 22).
type operatorRestarts struct{ c *Controller }

func (operatorRestarts) newPool(_ context.Context, s *tenantSync, anyInitialized bool, _ miniov2.Pool) (bool, bool, error) {
	if anyInitialized {
		// The servers' arguments are in the rendered configuration, so the
		// expansion is a change of the pod templates of the class Servers:
		// syncRestarts restarts the initialized pools, once, with the new
		// arguments. An in-process restart here would only restart them
		// with the arguments they have (fork note 28). The pool stays
		// uninitialized until that restart is done.
		s.expanding = true
		return true, false, nil
	}
	return false, false, nil
}

// beforeUpdate: nothing. Pools on different images are a restart in
// progress, resumed from its target, and an image change is a restart like
// any other (fork note 22).
func (operatorRestarts) beforeUpdate(context.Context, *tenantSync) (*Result, error) {
	return nil, nil
}

// writeTemplate: nothing here; syncRestarts writes the templates, after
// validation.
func (operatorRestarts) writeTemplate(_ context.Context, _ *tenantSync, existingStatefulSet, _ *appsv1.StatefulSet) (*appsv1.StatefulSet, *Result) {
	return existingStatefulSet, nil
}

// restartForConfig: nothing. The system configuration is read only by the
// StatefulSet mode; with Operator-driven restarts it was read from the API
// and thrown away in every sync (fork note 44).
func (operatorRestarts) restartForConfig(context.Context, *tenantSync, *appsv1.StatefulSet, *appsv1.StatefulSet) error {
	return nil
}

// afterUpdate restarts the pods to the templates (syncRestarts), then marks
// the pools of an expansion initialized and deletes the pools taken out of
// the spec.
func (m operatorRestarts) afterUpdate(ctx context.Context, s *tenantSync) (*Result, error) {
	c := m.c
	tenant, tenantConfiguration, expanding, poolsRemoved := s.tenant, s.credentials, s.expanding, s.poolsRemoved
	defer func() { s.tenant = tenant }()
	requeue, err := c.syncRestarts(ctx, tenant, s.pools, tenantConfiguration, expanding)
	if errors.Is(err, errTenantChanged) {
		return stopWith(Result{RequeueAfter: time.Second}, nil)
	}
	if err != nil {
		return stopWith(Result{}, err)
	}
	if requeue > 0 {
		return stopWith(Result{RequeueAfter: requeue}, nil)
	}
	if expanding {
		// every pod runs the configuration with the new pool
		if tenant, err = c.poolsInitialized(ctx, tenant); err != nil {
			return stopWith(Result{}, err)
		}
	}
	if len(poolsRemoved) > 0 {
		// every remaining pod runs the configuration without them
		if tenant, err = c.removePools(ctx, tenant, poolsRemoved); err != nil {
			return stopWith(Result{}, err)
		}
	}
	return nil, nil
}

// statefulSetRestarts: the StatefulSet controller rolls the pods
// (RollingUpdate); the Operator restarts MinIO in process for a new pool and
// deletes the pods for a new system configuration.
type statefulSetRestarts struct{ c *Controller }

// newPool restarts MinIO in process, through a pod of an initialized pool,
// so the servers take the new pool's arguments.
func (m statefulSetRestarts) newPool(ctx context.Context, s *tenantSync, _ bool, initializedPool miniov2.Pool) (bool, bool, error) {
	c := m.c
	tenant, key, tenantConfiguration := s.tenant, s.key, s.credentials
	defer func() { s.tenant = tenant }()
	var err error
	var restarted bool
	// Only restart if there is an existing initialized pool, if there are no initialized
	// pools no need to restart.
	if initializedPool.Name != "" && s.addingNewPool {
		// Restart services to get new args since we are expanding the deployment here.
		if err := c.restartInitializedPool(ctx, tenant, initializedPool, tenantConfiguration); err != nil {
			klog.Infof("'%s' restart call failed", key)
			return false, false, err
		}
		metaNowTime := metav1.Now()
		tenant.Status.WaitingOnReady = &metaNowTime
		tenant.Status.CurrentState = StatusRestartingMinIO
		if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
			klog.Infof("'%s' Can't update tenant status: %v", key, err)
			return false, false, err
		}
		klog.Infof("'%s' was restarted", key)
		restarted = true
	}
	return false, restarted, nil
}

// beforeUpdate requires every pool on the same image, and writes a new image
// to the StatefulSets when MinIO is healthy.
func (m statefulSetRestarts) beforeUpdate(ctx context.Context, s *tenantSync) (*Result, error) {
	c := m.c
	tenant, key, tenantConfig, images, totalAvailableReplicas := s.tenant, s.key, s.config, s.images, s.availableReplicas
	defer func() { s.tenant = tenant }()
	tenantName := tenant.Name
	uOpts := metav1.UpdateOptions{}
	var err error

	// compare all the images across all pools, they should always be the same.
	compareImage := ""
	for i, image := range images {
		if compareImage == "" {
			compareImage = image
		}
		if compareImage != image {
			if _, err = c.updateTenantStatus(ctx, tenant, StatusInconsistentMinIOVersions, totalAvailableReplicas); err != nil {
				return stopWith(Result{}, err)
			}
			return stopWith(Result{}, fmt.Errorf("Pool %d is running incorrect image version, all pools are required to be on the same MinIO version. Attempting update of the inconsistent pool", i+1))
		}
	}

	// In loop above we compared all the versions in all pools.
	// So comparing tenant.Spec.Image (version to update to) against one value from images slice is fine.
	ssImages := strings.Split(images[0], ":")
	specImages := strings.Split(tenant.Spec.Image, ":")
	var ssImage string
	var specImage string
	if len(specImages) > 1 {
		specImage = specImages[1]
	}
	if len(ssImages) > 1 {
		ssImage = ssImages[1]
	}
	if specImage != ssImage && tenant.Status.CurrentState != StatusUpdatingMinIOVersion {
		if !tenant.MinIOHealthCheck(c.getTransport()) {
			klog.Infof("%s is not running can't update image online", key)
			return stopWith(Result{}, ErrMinIONotReady)
		}

		// Images different with the newer state change, continue to verify
		// if upgrade is possible
		tenant, err = c.updateTenantStatus(ctx, tenant, StatusUpdatingMinIOVersion, totalAvailableReplicas)
		if err != nil {
			return stopWith(Result{}, err)
		}

		// MinIO's in-place update (ServerUpdateV2 from artifacts the
		// Operator served) is gone: the StatefulSet rolls the new image
		// (fork note 33).
		klog.V(4).Infof("Tenant '%s': updating the StatefulSets from %s to %s", tenantName, images[0], tenant.Spec.Image)

		for _, pool := range tenant.Spec.Pools {
			// Now proceed to make the yaml changes for the tenant statefulset.
			ssName := tenant.PoolStatefulsetName(&pool)
			ss := statefulsets.NewPool(&statefulsets.NewPoolArgs{
				Tenant:              tenant,
				SkipEnvVars:         tenantConfig.seeded,
				ConfigurationSecret: tenantConfig.secret,
				Pool:                &pool,
				PoolStatus:          poolStatusOf(tenant, ssName),
				ServiceName:         tenant.MinIOHLServiceName(),
				HostsTemplate:       c.hostsTemplate,
				OperatorVersion:     c.operatorVersion,
			})
			// podManagementPolicy cannot change in place: keep the live one, a new
			// policy is applied by re-creating the StatefulSet (fork note 20). Never
			// write over a StatefulSet that is being deleted: an update without its
			// finalizers would drop the orphan finalizer, and its pods would go with
			// it. The live resourceVersion turns a stale cache into a conflict.
			if live, err := c.statefulSetLister.StatefulSets(tenant.Namespace).Get(ssName); err == nil {
				if live.DeletionTimestamp != nil {
					return stopWith(Result{RequeueAfter: 2 * time.Second}, nil)
				}
				ss.Spec.PodManagementPolicy = live.Spec.PodManagementPolicy
				ss.ResourceVersion = live.ResourceVersion
				ss.Finalizers = live.Finalizers
			}
			if _, err = c.kubeClientSet.AppsV1().StatefulSets(tenant.Namespace).Update(ctx, ss, uOpts); err != nil {
				return stopWith(Result{}, err)
			}
			c.recorder.Event(tenant, corev1.EventTypeNormal, "PoolUpdated", fmt.Sprintf("Tenant pool %s updated", pool.Name))
		}

	}
	return nil, nil
}

// writeTemplate writes the Tenant's template to the StatefulSet.
func (m statefulSetRestarts) writeTemplate(ctx context.Context, s *tenantSync, existingStatefulSet, expectedStatefulSet *appsv1.StatefulSet) (*appsv1.StatefulSet, *Result) {
	c := m.c
	tenant, ssName := s.tenant, existingStatefulSet.Name
	uOpts := metav1.UpdateOptions{}
	var err error
	// for legacy reasons, if the zone label is present in SS we must carry it over
	carryOverLabels := make(map[string]string)
	if val, ok := existingStatefulSet.Spec.Template.ObjectMeta.Labels[miniov1.ZoneLabel]; ok {
		carryOverLabels[miniov1.ZoneLabel] = val
	}

	newStatefulSet := existingStatefulSet.DeepCopy()

	newStatefulSet.Spec.Template = expectedStatefulSet.Spec.Template
	newStatefulSet.Spec.UpdateStrategy = expectedStatefulSet.Spec.UpdateStrategy
	// The target of an Operator-driven restart means nothing here.
	// Left on the StatefulSet of a tenant that moved to
	// v1.min.io/restarts: statefulset, it made this comparison fail,
	// and this update repeat, in every sync.
	delete(newStatefulSet.Annotations, miniov2.RestartTargetAnnotation)

	if existingStatefulSet.Spec.Template.ObjectMeta.Labels == nil {
		newStatefulSet.Spec.Template.ObjectMeta.Labels = make(map[string]string)
	}
	for k, v := range carryOverLabels {
		newStatefulSet.Spec.Template.ObjectMeta.Labels[k] = v
	}

	if existingStatefulSet, err = c.kubeClientSet.AppsV1().StatefulSets(tenant.Namespace).Update(ctx, newStatefulSet, uOpts); err != nil {
		klog.Errorf("[Will try again in 5sec] Update tenant %s statefulset %s error %s", tenant.Name, ssName, err)
		return existingStatefulSet, &Result{RequeueAfter: time.Second * 5}
	}
	return existingStatefulSet, nil
}

// restartForConfig deletes the pool's pods when the system configuration of
// its new template differs.
func (m statefulSetRestarts) restartForConfig(ctx context.Context, _ *tenantSync, existingStatefulSet, expectedStatefulSet *appsv1.StatefulSet) error {
	c := m.c
	// check if the system config has changed
	// if changed, minio request the systemCfg must be the same to restart.
	expectedSystemCfg, err := c.getSystemCfgFromStatefulSet(ctx, expectedStatefulSet)
	if err != nil {
		return err
	}
	existingSystemCfg, err := c.getSystemCfgFromStatefulSet(ctx, existingStatefulSet)
	if err != nil {
		return err
	}
	if !maps.Equal(expectedSystemCfg, existingSystemCfg) {
		// find all existing statefulSet pods and delete them
		err = c.DeletePodsByStatefulSet(ctx, existingStatefulSet)
		if err != nil {
			return err
		}
	}
	return nil
}

// afterUpdate clears a restart status left from Operator-driven restarts.
func (m statefulSetRestarts) afterUpdate(ctx context.Context, s *tenantSync) (*Result, error) {
	var err error
	if s.tenant, err = m.c.clearRestartStatus(ctx, s.tenant); err != nil {
		return stopWith(Result{}, err)
	}
	return nil, nil
}
