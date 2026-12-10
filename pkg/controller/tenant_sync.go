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
	"time"

	miniov1 "github.com/minio/operator/pkg/apis/minio.min.io/v1"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/resources/statefulsets"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

// The steps of syncHandler that bring the pools to the Tenant and provision
// it (fork note 48). Each step takes the state of the sync and returns nil to
// go on, or the result the sync ends with. The code of each step is the code
// syncHandler had in its place; a step reads the state into the local names
// that code used, and the tenant it last read or wrote goes back to the state
// when it returns.

// tenantSync is what one sync of a tenant carries from step to step.
type tenantSync struct {
	key string
	// tenant is the Tenant as the sync last read or wrote it.
	tenant *miniov2.Tenant
	// credentials are the root credentials and the rest of the tenant's
	// configuration (getTenantCredentials).
	credentials map[string][]byte
	// config is the rendered configuration the pod templates use.
	config *tenantConfiguration
	// poolsRemoved are the pools taken out of the spec, deleted once the
	// remaining servers run without them (Operator-driven restarts).
	poolsRemoved []string
	// images is the MinIO image of each pool's StatefulSet, in spec order.
	images []string
	// availableReplicas is the sum of the pools' available replicas.
	availableReplicas int32
	// addingNewPool: a pool is not initialized yet.
	addingNewPool bool
	// expanding: a pool was added to an initialized tenant and waits for
	// the servers of the others to restart with the new arguments.
	expanding bool
	// pools are the pools for the restart (updatePools).
	pools []restartPool
}

// stopWith is how a step ends the sync.
func stopWith(result Result, err error) (*Result, error) {
	return &result, err
}

// ensurePools gives every pool of the spec its status entry and its
// StatefulSet, and counts the pools' available replicas and their images.
func (c *Controller) ensurePools(ctx context.Context, s *tenantSync) (*Result, error) {
	tenant, key, tenantConfig := s.tenant, s.key, s.config
	defer func() { s.tenant = tenant }()
	cOpts := metav1.CreateOptions{}
	var err error
	var totalAvailableReplicas int32
	var images []string

	// consolidate the status of all pools. this is meant to cover for legacy tenants
	// this status value is zero only for new tenants or legacy tenants
	if len(tenant.Status.Pools) == 0 {
		pools, err := c.getAllSSForTenant(tenant)
		if err != nil {
			return stopWith(Result{}, err)
		}
		for _, pool := range pools {
			if pool != nil {
				tenant.Status.Pools = append(tenant.Status.Pools, miniov2.PoolStatus{
					SSName: pool.Name,
					State:  miniov2.PoolCreated,
				})
			}
		}
		// push updates to status
		if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
			return stopWith(Result{}, err)
		}

		klog.Info("Detected we are updating a legacy tenant deployment")
	}

	// Check if this is fresh setup not an expansion.
	// addingNewPool := len(tenant.Spec.Pools) == len(tenant.Status.Pools)
	addingNewPool := false
	// count the number of initialized pools, if at least 1 is not Initialized, we are still adding a new pool
	for _, poolStatus := range tenant.Status.Pools {
		if poolStatus.State != miniov2.PoolInitialized {
			addingNewPool = true
			break
		}
	}
	if addingNewPool {
		klog.Infof("%s Detected we are adding a new pool", key)
	}

	// Check if we need to create any of the pools. It's important not to update the statefulsets
	// in this loop because we need all the pools "as they are" for the hot-update below
	for _, pool := range tenant.Spec.Pools {
		// Get the StatefulSet with the name specified in Tenant.status.pools[i].SSName

		// if this index is in the status of pools use it, else capture the desired name in the status and store it
		ssName := tenant.PoolStatefulsetName(&pool)

		poolInStatus := false
		for _, poolStatus := range tenant.Status.Pools {
			if poolStatus.SSName == ssName {
				poolInStatus = true
				break
			}
		}

		if !poolInStatus {
			tenant.Status.Pools = append(tenant.Status.Pools, miniov2.PoolStatus{
				SSName: ssName,
				State:  miniov2.PoolNotCreated,
			})
			// push updates to status
			if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
				return stopWith(Result{}, err)
			}
		}
		ss, err := c.statefulSetLister.StatefulSets(tenant.Namespace).Get(ssName)
		if k8serrors.IsNotFound(err) {
			klog.Infof("'%s/%s': Deploying pool %s", tenant.Namespace, tenant.Name, pool.Name)
			if tenant, err = c.updateTenantStatus(ctx, tenant, StatusProvisioningStatefulSet, 0); err != nil {
				return stopWith(Result{}, err)
			}
			ss = statefulsets.NewPool(&statefulsets.NewPoolArgs{
				Tenant:              tenant,
				SkipEnvVars:         tenantConfig.seeded,
				ConfigurationSecret: tenantConfig.secret,
				Pool:                &pool,
				PoolStatus:          poolStatusOf(tenant, ssName),
				ServiceName:         tenant.MinIOHLServiceName(),
				HostsTemplate:       c.hostsTemplate,
				OperatorVersion:     c.operatorVersion,
			})
			ss, err = c.kubeClientSet.AppsV1().StatefulSets(tenant.Namespace).Create(ctx, ss, cOpts)
			if err != nil {
				return stopWith(Result{}, err)
			}
			if poolStatusOf(tenant, ssName) == nil {
				return stopWith(Result{}, fmt.Errorf("pool %s has no status entry", pool.Name))
			}
			if poolRecreated(poolStatusOf(tenant, ssName)) {
				// The pool was initialized before: its StatefulSet was re-created (see
				// recreateStatefulSetForPolicy, or deleted by hand with --cascade=orphan). The servers
				// of the other pools already have this pool in their arguments, so this is not an
				// expansion: keep the pool initialized and do not restart MinIO.
				c.recorder.Event(tenant, corev1.EventTypeNormal, "PoolRecreated",
					fmt.Sprintf("StatefulSet of initialized pool %s re-created; no restart", pool.Name))
			} else {
				c.recorder.Event(tenant, corev1.EventTypeNormal, "PoolCreated", fmt.Sprintf("Tenant pool %s created", pool.Name))
				// Report the pool is properly created
				poolStatusOf(tenant, ssName).State = miniov2.PoolCreated
				// mark we are adding a new pool to the next block can act accordingly
				addingNewPool = true
				// push updates to status
				if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
					return stopWith(Result{}, err)
				}
			}
		}

		// keep track of all replicas
		totalAvailableReplicas += ss.Status.AvailableReplicas
		images = append(images, ss.Spec.Template.Spec.Containers[0].Image)
	}

	s.availableReplicas, s.images, s.addingNewPool = totalAvailableReplicas, images, addingNewPool
	return nil, nil
}

// initializePools marks the pools that are not initialized yet: a pool of a
// new tenant at once; a pool added to an initialized tenant after the servers
// of the others restarted with it (an in-process restart here, or with
// Operator-driven restarts the restart after the pool loop: expanding).
func (c *Controller) initializePools(ctx context.Context, s *tenantSync) (*Result, error) {
	tenant, key, tenantConfiguration, addingNewPool := s.tenant, s.key, s.credentials, s.addingNewPool
	defer func() { s.tenant = tenant }()
	var err error

	// With Operator-driven restarts (the default) the Operator brings the pods
	// to the Tenant's template itself, after the pool loop below (fork note
	// 22). The in-process restart for a new pool, the image guard, MinIO's
	// in-place update and the template write below are the RollingUpdate
	// path.
	restartsByOperator := tenant.RestartsByOperator()
	// expanding: a pool was added to an initialized tenant and its servers
	// wait for the others to restart with the new arguments.
	expanding := false
	anyInitialized := false
	for _, poolStatus := range tenant.Status.Pools {
		if poolStatus.State == miniov2.PoolInitialized {
			anyInitialized = true
		}
	}

	var initializedPool miniov2.Pool
	// validate each pool if it's initialized, and mark it if it is.
	for _, pool := range tenant.Spec.Pools {
		// the pool's status entry by its StatefulSet's name: a pool added to the spec
		// gets its entry appended at the end, wherever it is in the spec (fork note 20)
		ssName := tenant.PoolStatefulsetName(&pool)
		poolStatus := poolStatusOf(tenant, ssName)
		if poolStatus == nil {
			return stopWith(Result{}, fmt.Errorf("pool %s has no status entry", pool.Name))
		}
		// get a pod for the established statefulset
		if poolStatus.State == miniov2.PoolInitialized {
			initializedPool = pool
			continue
		}

		if restartsByOperator && anyInitialized {
			// The servers' arguments are in the rendered configuration, so the
			// expansion is a change of the pod templates of the class Servers:
			// syncRestarts restarts the initialized pools, once, with the new
			// arguments. An in-process restart here would only restart them
			// with the arguments they have (fork note 28). The pool stays
			// uninitialized until that restart is done.
			expanding = true
			continue
		}

		var restarted bool
		// Only restart if there is an existing initialized pool, if there are no initialized
		// pools no need to restart.
		if initializedPool.Name != "" && addingNewPool {
			// Restart services to get new args since we are expanding the deployment here.
			if err := c.restartInitializedPool(ctx, tenant, initializedPool, tenantConfiguration); err != nil {
				klog.Infof("'%s' restart call failed", key)
				return stopWith(Result{}, err)
			}
			metaNowTime := metav1.Now()
			tenant.Status.WaitingOnReady = &metaNowTime
			tenant.Status.CurrentState = StatusRestartingMinIO
			if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
				klog.Infof("'%s' Can't update tenant status: %v", key, err)
				return stopWith(Result{}, err)
			}
			klog.Infof("'%s' was restarted", key)
			restarted = true
		}

		// Report the pool is initialized (tenant may have been replaced by a status update).
		if poolStatus = poolStatusOf(tenant, ssName); poolStatus == nil {
			return stopWith(Result{}, fmt.Errorf("pool %s has no status entry", pool.Name))
		}
		poolStatus.State = miniov2.PoolInitialized
		// push updates to status
		if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
			return stopWith(Result{}, err)
		}

		if restarted {
			return stopWith(Result{}, ErrMinIORestarting)
		}
	}

	s.expanding = expanding
	return nil, nil
}

// waitForPools holds the sync until every pool is initialized, and while
// MinIO restarts after an in-process restart (WaitingOnReady).
func (c *Controller) waitForPools(ctx context.Context, s *tenantSync) (*Result, error) {
	tenant, key, poolsRemoved, expanding := s.tenant, s.key, s.poolsRemoved, s.expanding
	defer func() { s.tenant = tenant }()
	var err error

	// wait here until all pools are initialized, so we can continue with updating versions and the existingSS resources.
	// A pool taken out of the spec before it was initialized does not hold the
	// sync: syncRestarts brings the remaining pools to the template without it,
	// then removePools deletes it (fork note 38). Waiting for it would hold the
	// tenant for good.
	removed := make(map[string]bool, len(poolsRemoved))
	for _, name := range poolsRemoved {
		removed[name] = true
	}
	for _, poolStatus := range tenant.Status.Pools {
		if poolStatus.State != miniov2.PoolInitialized && !expanding && !removed[poolStatus.SSName] {
			// at least 1 is not initialized, stop here until they all are.
			return stopWith(Result{}, errors.New("Waiting for all pools to initialize"))
		}
	}

	// wait here if `waitOnReady` is set to a given time
	if tenant.Status.WaitingOnReady != nil {
		// if it's been longer than the default time 5 minutes, unset the field and continue
		someTimeAgo := time.Now().Add(-5 * time.Minute)
		if tenant.Status.WaitingOnReady.Time.Before(someTimeAgo) {
			tenant.Status.WaitingOnReady = nil
			if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
				klog.Infof("'%s' Can't update tenant status: %v", key, err)
			}
		} else {
			// check if MinIO is already online after the previous restart
			if tenant.MinIOHealthCheck(c.getTransport()) {
				tenant.Status.WaitingOnReady = nil
				if _, err = c.updatePoolStatus(ctx, tenant); err != nil {
					klog.Infof("'%s' Can't update tenant status: %v", key, err)
				}
				return stopWith(Result{}, ErrMinIORestarting)
			}
		}
	}

	return nil, nil
}

// updatePools brings each pool's StatefulSet to the Tenant, and keeps the
// pools for the restart.
func (c *Controller) updatePools(ctx context.Context, s *tenantSync) (*Result, error) {
	tenant, tenantConfig := s.tenant, s.config
	defer func() { s.tenant = tenant }()
	uOpts := metav1.UpdateOptions{}
	restartsByOperator := tenant.RestartsByOperator()
	var err error

	// This loop will take care of updating the statefulset for each pool
	recreating := false
	var restartPools []restartPool
	for _, pool := range tenant.Spec.Pools {
		// Get the StatefulSet with the name specified in Tenant.status.pools[i].SSName
		// if this index is in the status of pools use it, else capture the desired name in the status and store it
		ssName := tenant.PoolStatefulsetName(&pool)

		poolInStatus := false
		for _, poolStatus := range tenant.Status.Pools {
			if poolStatus.SSName == ssName {
				poolInStatus = true
				break
			}
		}

		if !poolInStatus {
			ssName = tenant.PoolStatefulsetName(&pool)
			tenant.Status.Pools = append(tenant.Status.Pools, miniov2.PoolStatus{
				SSName: ssName,
				State:  miniov2.PoolNotCreated,
			})
			// push updates to status
			if tenant, err = c.updatePoolStatus(ctx, tenant); err != nil {
				return stopWith(Result{}, err)
			}
		}
		existingStatefulSet, err := c.statefulSetLister.StatefulSets(tenant.Namespace).Get(ssName)
		// at this point the existingStatefulSet should already exist, error out
		if k8serrors.IsNotFound(err) {
			klog.Errorf("%s's pool %s doesn't exist: %v", tenant.Name, ssName, err)
			return stopWith(Result{}, err)
		}
		if pool.Servers != *existingStatefulSet.Spec.Replicas {
			// warn the user that replica count of an existing pool can't be changed
			if tenant, err = c.updateTenantStatus(ctx, tenant, fmt.Sprintf("Can't modify server count for pool %s", pool.Name), 0); err != nil {
				return stopWith(Result{}, err)
			}
		}
		// generated the expected StatefulSet based on the new tenant configuration
		expectedStatefulSet := statefulsets.NewPool(&statefulsets.NewPoolArgs{
			Tenant:              tenant,
			SkipEnvVars:         tenantConfig.seeded,
			ConfigurationSecret: tenantConfig.secret,
			Pool:                &pool,
			PoolStatus:          poolStatusOf(tenant, ssName),
			ServiceName:         tenant.MinIOHLServiceName(),
			HostsTemplate:       c.hostsTemplate,
			OperatorVersion:     c.operatorVersion,
		})
		// the generation before the update below: unchanged after it means the spec was
		// already as the Tenant wants it (fork note 20)
		generationBefore := existingStatefulSet.Generation
		// Verify if this pool matches the spec on the tenant (resources, affinity, sidecars, etc)
		poolMatchesSS, err := poolSSMatchesSpec(expectedStatefulSet, existingStatefulSet)
		if err != nil {
			return stopWith(Result{}, err)
		}
		// if the pool doesn't match the spec (with Operator-driven restarts the
		// template is written by syncRestarts, after validation)
		if !poolMatchesSS && !restartsByOperator {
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
				return stopWith(Result{RequeueAfter: time.Second * 5}, nil)
			}
		}

		// If the StatefulSet is not controlled by this Tenant resource, we should log
		// a warning to the event recorder and ret
		if !metav1.IsControlledBy(existingStatefulSet, tenant) {
			if tenant, err = c.updateTenantStatus(ctx, tenant, StatusNotOwned, existingStatefulSet.Status.Replicas); err != nil {
				return stopWith(Result{}, err)
			}
			msg := fmt.Sprintf(MessageResourceExists, existingStatefulSet.Name)
			c.recorder.Event(tenant, corev1.EventTypeWarning, ErrResourceExists, msg)
			// return nil so we don't re-queue this work item, this error won't get fixed by reprocessing
			return stopWith(Result{}, nil)
		}

		// A podManagementPolicy the StatefulSet cannot take in place: re-create it, the
		// pods stay; the next sync creates it again from the Tenant (fork note 20).
		poolRecreating, err := recreateStatefulSetForPolicy(ctx, c.kubeClientSet, c.recorder, tenant, existingStatefulSet,
			expectedStatefulSet.Spec.PodManagementPolicy, existingStatefulSet.Generation == generationBefore,
			statefulSetRecreateBlocker(existingStatefulSet, expectedStatefulSet))
		if err != nil {
			return stopWith(Result{}, err)
		}
		if poolRecreating {
			recreating = true
			continue
		}
		restartPools = append(restartPools, restartPool{pool: &pool, expected: expectedStatefulSet, live: existingStatefulSet})

		// check if the system config has changed
		// if changed, minio request the systemCfg must be the same to restart.
		// Only the RollingUpdate path uses it; with Operator-driven restarts
		// it was read from the API and thrown away in every sync (fork note 44).
		if restartsByOperator {
			continue
		}
		expectedSystemCfg, err := c.getSystemCfgFromStatefulSet(ctx, expectedStatefulSet)
		if err != nil {
			return stopWith(Result{}, err)
		}
		existingSystemCfg, err := c.getSystemCfgFromStatefulSet(ctx, existingStatefulSet)
		if err != nil {
			return stopWith(Result{}, err)
		}
		if !maps.Equal(expectedSystemCfg, existingSystemCfg) {
			// find all existing statefulSet pods and delete them
			err = c.DeletePodsByStatefulSet(ctx, existingStatefulSet)
			if err != nil {
				return stopWith(Result{}, err)
			}
		}
	}

	if recreating {
		// the deleted StatefulSets are created again by the next sync
		return stopWith(Result{RequeueAfter: 2 * time.Second}, nil)
	}

	s.pools = restartPools
	return nil, nil
}

// provision collects the configuration Secrets no longer used, expands the
// PVCs, keeps the Prometheus configuration, waits for MinIO to be healthy,
// provisions the users and buckets, and writes the tenant initialized.
func (c *Controller) provision(ctx context.Context, s *tenantSync) (Result, error) {
	tenant, key, tenantConfig, tenantConfiguration := s.tenant, s.key, s.config, s.credentials
	defer func() { s.tenant = tenant }()
	namespace := tenant.Namespace
	totalAvailableReplicas := s.availableReplicas
	var err error

	// Configuration Secrets no pod and no revision uses any more (fork note 27)
	if err := c.gcRenderedConfigurations(ctx, tenant, tenantConfig.secret); err != nil {
		klog.Warningf("%s: configuration Secrets not collected: %v", key, err)
	}

	// Handle PVC expansion
	err = ExpandPVCs(ctx, c.kubeClientSet, tenant, namespace)
	if err != nil {
		return WrapResult(Result{}, err)
	}

	if tenant.HasPrometheusOperatorEnabled() {
		err := c.checkAndCreatePrometheusAddlConfig(ctx, tenant, string(tenantConfiguration["accesskey"]), string(tenantConfiguration["secretkey"]))
		if err != nil {
			return WrapResult(Result{}, err)
		}
	} else {
		err := c.deletePrometheusAddlConfig(ctx, tenant)
		if err != nil {
			return WrapResult(Result{}, err)
		}
	}

	// Stay in this state until minio is ready
	if tenant.Status.HealthStatus != miniov2.HealthStatusGreen {
		c.updateTenantStatus(ctx, tenant, StatusWaitingMinIOIsHealthy, 0)
		c.recorder.Event(tenant, corev1.EventTypeWarning, WaitingMinIOIsHealthyReason, "Waiting for MinIO to be ready")
		// retry after 5sec
		return WrapResult(Result{RequeueAfter: time.Second * 5}, nil)
	}

	// Ensure we are only provisioning users one time
	if !tenant.Status.ProvisionedUsers && len(tenant.Spec.Users) > 0 {
		if err := c.createUsers(ctx, tenant, tenantConfiguration); err != nil {
			klog.V(2).Infof("Unable to create MinIO users: %v", err)
			c.recorder.Event(tenant, corev1.EventTypeWarning, UsersCreationFailedReason, fmt.Sprintf("Users creation failed: %s", err))
			// retry after 5sec
			return WrapResult(Result{RequeueAfter: time.Second * 5}, nil)
		}
		c.recorder.Event(tenant, corev1.EventTypeNormal, "UsersCreated", "Users created")
	}

	// Ensure we are only creating the bucket
	if len(tenant.Spec.Buckets) > 0 {
		if create, err := c.createBuckets(ctx, tenant, tenantConfiguration); err != nil {
			klog.V(2).Infof("Unable to create MinIO buckets: %v", err)
			c.recorder.Event(tenant, corev1.EventTypeWarning, "BucketsCreatedFailed", fmt.Sprintf("Buckets creation failed: %s", err))
			// retry after 5sec
			return WrapResult(Result{RequeueAfter: time.Second * 5}, err)
		} else if create {
			c.recorder.Event(tenant, corev1.EventTypeNormal, "BucketsCreated", "Buckets created")
		}
	}

	// Finally, we update the status block of the Tenant resource to reflect the
	// current state of the world
	tenant, err = c.updateTenantStatus(ctx, tenant, StatusInitialized, totalAvailableReplicas)

	return WrapResult(Result{}, err)
}
