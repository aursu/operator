// Copyright (C) 2021, MinIO, Inc.
//
// This code is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License, version 3,
// as published by the Free Software Foundation.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License, version 3,
// along with this program.  If not, see <http://www.gnu.org/licenses/>

package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/minio/madmin-go/v3"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/klog/v2"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
)

const (
	// HealthUnavailableMessage means MinIO is down
	HealthUnavailableMessage = "Service Unavailable"
	// HealthHealingMessage means MinIO is healing one of more drives
	HealthHealingMessage = "Healing"
	// HealthReduceAvailabilityMessage some drives are offline
	HealthReduceAvailabilityMessage = "Reduced Availability"
	// HealthCheckFailedMessage means the Operator could not get the tenant's cluster health
	HealthCheckFailedMessage = "Health check failed"
)

// healthSeverity orders the health statuses: green < yellow < red. A status not set
// yet counts as green.
func healthSeverity(status miniov2.HealthStatus) int {
	switch status {
	case miniov2.HealthStatusRed:
		return 2
	case miniov2.HealthStatusYellow:
		return 1
	default:
		return 0
	}
}

// degradeHealth makes the tenant's health status worse, never better: the cluster
// health check sets the baseline, and the checks after it (pods, drives) may only
// lower it. A status at the same level gets the message if it has none.
func degradeHealth(tenant *miniov2.Tenant, status miniov2.HealthStatus, message string) {
	current := tenant.Status.HealthStatus
	switch {
	case healthSeverity(status) > healthSeverity(current):
		tenant.Status.HealthStatus = status
		tenant.Status.HealthMessage = message
	case healthSeverity(status) == healthSeverity(current) && tenant.Status.HealthMessage == "":
		tenant.Status.HealthMessage = message
	}
}

// applyClusterHealth sets the baseline health status from the cluster health check:
// green when the tenant's servers report write quorum, red when they do not, and red
// when the check itself failed - an Operator that cannot reach the tenant does not
// know it is healthy, and keeping the previous status would show green while the
// Service does not answer. The healing drive count is not set here: the check reports
// it only for maintenance calls (0 otherwise), so it is set with the drive counts of
// StorageInfo, and until then the stored count stays.
func applyClusterHealth(tenant *miniov2.Tenant, result madmin.HealthResult, err error) {
	if err != nil {
		tenant.Status.HealthStatus = miniov2.HealthStatusRed
		tenant.Status.HealthMessage = HealthCheckFailedMessage
		return
	}
	tenant.Status.WriteQuorum = int32(result.WriteQuorum)
	if result.Healthy {
		tenant.Status.HealthStatus = miniov2.HealthStatusGreen
		tenant.Status.HealthMessage = ""
	} else {
		tenant.Status.HealthStatus = miniov2.HealthStatusRed
		tenant.Status.HealthMessage = HealthUnavailableMessage
	}
}

// countDrives counts the drives of StorageInfo: online (state "ok", healing ones
// included), offline (any other state) and healing (the drive's healing flag). The
// cluster health check reports healing drives only for maintenance calls, so the
// count from StorageInfo is the one the status can use.
func countDrives(disks []madmin.Disk) (online, offline, healing int32) {
	for _, disk := range disks {
		if disk.State == madmin.DriveStateOk {
			online++
		} else {
			offline++
		}
		if disk.Healing {
			healing++
		}
	}
	return online, offline, healing
}

// copyHealthFields copies what the health check computes from one status to another.
func copyHealthFields(dst, src *miniov2.TenantStatus) {
	dst.HealthStatus = src.HealthStatus
	dst.HealthMessage = src.HealthMessage
	dst.WriteQuorum = src.WriteQuorum
	dst.DrivesOnline = src.DrivesOnline
	dst.DrivesOffline = src.DrivesOffline
	dst.DrivesHealing = src.DrivesHealing
	dst.Usage = *src.Usage.DeepCopy()
}

// healthWriter writes the status of one health check. A write that would not change
// the status last read or written is skipped: a tenant that is not green is checked
// every second, and each check writes up to three times.
type healthWriter struct {
	c    *Controller
	last *miniov2.TenantStatus
}

func newHealthWriter(c *Controller, tenant *miniov2.Tenant) *healthWriter {
	return &healthWriter{c: c, last: tenant.Status.DeepCopy()}
}

func (w *healthWriter) write(ctx context.Context, tenant *miniov2.Tenant) (*miniov2.Tenant, error) {
	if equality.Semantic.DeepEqual(&tenant.Status, w.last) {
		return tenant, nil
	}
	updated, err := w.c.updateHealthStatus(ctx, tenant)
	if err == nil {
		w.last = updated.Status.DeepCopy()
	}
	return updated, err
}

// updateHealthStatus writes the tenant's status with the health just computed. On a
// conflict (the main reconcile wrote the status meanwhile) it reads the latest
// version, puts the health fields on it and writes once more. updatePoolStatus alone
// would write the latest version's own status on a conflict and drop the health.
func (c *Controller) updateHealthStatus(ctx context.Context, tenant *miniov2.Tenant) (*miniov2.Tenant, error) {
	updated, err := c.updatePoolStatusWithRetry(ctx, tenant, false)
	if err == nil || !k8serrors.IsConflict(err) {
		return updated, err
	}
	latest, err := c.minioClientSet.MinioV2().Tenants(tenant.Namespace).Get(ctx, tenant.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	copyHealthFields(&latest.Status, &tenant.Status)
	return c.updatePoolStatusWithRetry(ctx, latest, false)
}

// applyDriveHealth lowers the health status from the drive counts of StorageInfo:
// yellow when drives are offline or healing, red when fewer drives are online than
// the write quorum. It never raises the status: all drives online does not make a
// tenant green whose cluster health check failed.
func applyDriveHealth(tenant *miniov2.Tenant) {
	if tenant.Status.DrivesOffline > 0 || tenant.Status.DrivesHealing > 0 {
		message := HealthReduceAvailabilityMessage
		if tenant.Status.DrivesHealing > 0 {
			message = HealthHealingMessage
		}
		degradeHealth(tenant, miniov2.HealthStatusYellow, message)
	}
	if tenant.Status.DrivesOnline < tenant.Status.WriteQuorum {
		degradeHealth(tenant, miniov2.HealthStatusRed, HealthUnavailableMessage)
	}
}

// recurrentTenantStatusMonitor loop that checks every N minutes for tenants health
func (c *Controller) recurrentTenantStatusMonitor(ctx context.Context) {
	// How often will this function run
	interval := miniov2.GetMonitoringInterval()
	ticker := time.NewTicker(time.Duration(interval) * time.Minute)
	defer func() {
		klog.Info("recurrent pod status monitor closed")
	}()
	for {
		select {
		case <-ticker.C:
			if err := c.tenantsHealthMonitor(); err != nil {
				klog.Infof("%v", err)
			}
		case <-ctx.Done():
			ticker.Stop()
			return
		}
	}
}

func (c *Controller) tenantsHealthMonitor() error {
	// list all tenants and get their cluster health
	tenants, err := c.minioClientSet.MinioV2().Tenants("").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, t := range tenants.Items {
		tenant, err := c.updateHealthStatusForTenant(&t)
		if err != nil {
			klog.Errorf("%v", err)
			return err
		}
		// Add tenant to the health check queue until is green again
		if tenant != nil && tenant.Status.HealthStatus != miniov2.HealthStatusGreen {
			key := fmt.Sprintf("%s/%s", tenant.GetNamespace(), tenant.GetName())
			c.healthCheckQueue.Add(key)
		}
	}
	return nil
}

func (c *Controller) updateHealthStatusForTenant(tenant *miniov2.Tenant) (*miniov2.Tenant, error) {
	// don't get the tenant cluster health if it doesn't have at least 1 pool initialized
	// budgets turned off are deleted before any call to the tenant, which may not
	// answer: the annotation is the way out of a drain that a budget blocks
	// (fork note 19)
	if _, enabled := wantedPDBMaxUnavailable(tenant); !enabled {
		pdbCtx, pdbCancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := c.deletePoolDisruptionBudgets(pdbCtx, tenant); err != nil {
			klog.Infof("'%s/%s' Can't delete the pool disruption budgets: %v", tenant.Namespace, tenant.Name, err)
		}
		pdbCancel()
	}

	oneInitialized := false
	for _, pool := range tenant.Status.Pools {
		if pool.State == miniov2.PoolInitialized {
			oneInitialized = true
		}
	}
	if !oneInitialized {
		klog.Infof("'%s/%s' no pool is initialized", tenant.Namespace, tenant.Name)
		return tenant, nil
	}

	// The status the tenant carries now. Until the drives are checked, a write shows
	// no better status than this one.
	storedStatus, storedMessage := tenant.Status.HealthStatus, tenant.Status.HealthMessage
	writer := newHealthWriter(c, tenant)

	tenantConfiguration, err := c.getTenantCredentials(context.Background(), tenant)
	if err != nil {
		return nil, err
	}

	adminClnt, err := tenant.NewMinIOAdmin(tenantConfiguration, c.getTransport())
	if err != nil {
		klog.Errorf("Error instantiating adminClnt '%s/%s': %v", tenant.Namespace, tenant.Name, err)
		return nil, err
	}

	aClnt, err := madmin.NewAnonymousClient(tenant.MinIOServerHostAddress(), tenant.TLS())
	if err != nil {
		// show the error and continue
		klog.Infof("'%s/%s': %v", tenant.Namespace, tenant.Name, err)
		return tenant, nil
	}
	aClnt.SetCustomTransport(c.getTransport())

	hctx, hcancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer hcancel()

	// get cluster health for tenant
	healthResult, err := aClnt.Healthy(hctx, madmin.HealthOpts{})
	applyClusterHealth(tenant, healthResult, err)
	if err != nil {
		// record the failed check (red) and stop: without the cluster health the rest
		// of the checks cannot make the status better
		klog.Infof("'%s/%s' Failed to get cluster health: %v", tenant.Namespace, tenant.Name, err)
		if tenantUpdate, err := writer.write(context.Background(), tenant); err != nil {
			klog.Infof("'%s/%s' Can't update tenant status: %v", tenant.Namespace, tenant.Name, err)
		} else {
			tenant = tenantUpdate
		}
		return tenant, nil
	}

	// check all the tenant pods, if at least 1 is not running, we go yellow
	tenantPods, err := c.kubeClientSet.CoreV1().Pods(tenant.Namespace).List(context.Background(), metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s", miniov2.TenantLabel, tenant.Name),
	})
	if err != nil {
		return nil, err
	}

	allPodsRunning := true
	for _, pod := range tenantPods.Items {
		if pod.Status.Phase != corev1.PodRunning {
			allPodsRunning = false
		}
	}
	if !allPodsRunning {
		degradeHealth(tenant, miniov2.HealthStatusYellow, "")
	}

	// partial status update, since the storage info might take a while: a worse status
	// shows at once, a better one only after the drives are checked (no green written
	// before a slow StorageInfo that ends yellow)
	partial := tenant.DeepCopy()
	degradeHealth(partial, storedStatus, storedMessage)
	if tenantUpdate, err := writer.write(context.Background(), partial); err != nil {
		klog.Infof("'%s/%s' Can't update tenant status: %v", tenant.Namespace, tenant.Name, err)
	} else {
		// go on from the written object (its resource version), with the status computed
		tenantUpdate.Status.HealthStatus = tenant.Status.HealthStatus
		tenantUpdate.Status.HealthMessage = tenant.Status.HealthMessage
		tenant = tenantUpdate
	}

	srvInfoCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	storageInfo, err := adminClnt.StorageInfo(srvInfoCtx)
	if err != nil {
		// without the drives the status is not raised above the stored one; a status
		// other than green is checked again in a second
		klog.Infof("'%s/%s' Failed to get storage info: %v", tenant.Namespace, tenant.Name, err)
		degradeHealth(tenant, storedStatus, storedMessage)
		if tenantUpdate, err := writer.write(context.Background(), tenant); err != nil {
			klog.Infof("'%s/%s' Can't update tenant status: %v", tenant.Namespace, tenant.Name, err)
		} else {
			tenant = tenantUpdate
		}
		return tenant, nil
	}

	// the pools' disruption budgets follow the erasure layout just reported
	// (fork note 19); a failure here does not stop the health check
	pdbCtx, pdbCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := c.syncPoolDisruptionBudgets(pdbCtx, tenant, storageInfo, tenantPods.Items); err != nil {
		klog.Infof("'%s/%s' Can't sync the pool disruption budgets: %v", tenant.Namespace, tenant.Name, err)
	}
	pdbCancel()

	// Raw capacity: Total amount of physical disk space reserved for MinIO
	// Raw usage: Total amount of physical disk space actually in use by MinIO
	// Capacity: Net capacity that can actually be stored inside MinIO
	// Usage: Net usage actually stored data inside MinIO
	//
	// The net capacity/usage is derived from the raw capacity/usage by
	// subtracting the additional stored parity data from the physical data.
	// Because objects are stored in blocks, the "net usage" reported here
	// may be higher than the sum of all object sizes.
	var rawCapacity, rawUsage, capacity, usage uint64

	standardSCData := storageInfo.Backend.StandardSCData
	if nrOfPools := len(standardSCData); nrOfPools > 0 {
		standardSCParities := storageInfo.Backend.StandardSCParities
		if len(standardSCParities) == 0 {
			// Per-pool parity is not always returned, so it's assumed
			// that each pool uses the standard parity if not
			standardSCParities = make([]int, nrOfPools)
			for pool := range nrOfPools {
				standardSCParities[pool] = storageInfo.Backend.StandardSCParity
			}
		}

		// calculate the raw capacity/usage per pool
		rawPoolCapacities := make([]uint64, nrOfPools)
		rawPoolUsages := make([]uint64, nrOfPools)
		for _, disk := range storageInfo.Disks {
			pi := disk.PoolIndex
			if pi >= nrOfPools {
				// make sure that invalid pool index won't panic the operator
				// the result will be 0 for (raw) capacity/usage.
				goto bailout
			}
			rawPoolCapacities[pi] = rawPoolCapacities[pi] + disk.AvailableSpace
			rawPoolUsages[pi] = rawPoolUsages[pi] + disk.UsedSpace
		}

		// calculate the total capacity/usage for the cluster
		for pool := range len(standardSCData) {
			rawCapacity = rawCapacity + rawPoolCapacities[pool]
			rawUsage = rawUsage + rawPoolUsages[pool]

			poolEfficiency := float64(standardSCData[pool]) / float64(standardSCData[pool]+standardSCParities[pool])
			capacity = capacity + uint64(poolEfficiency*float64(rawPoolCapacities[pool]))
			usage = usage + uint64(poolEfficiency*float64(rawPoolUsages[pool]))
		}
	}

bailout:
	// use safe conversions to signed integer to avoid negative sizes
	tenant.Status.Usage.RawCapacity = safeToInt64(rawCapacity)
	tenant.Status.Usage.RawUsage = safeToInt64(rawUsage)
	tenant.Status.Usage.Capacity = safeToInt64(capacity)
	tenant.Status.Usage.Usage = safeToInt64(usage)

	onlineDisks, offlineDisks, healingDisks := countDrives(storageInfo.Disks)
	tenant.Status.DrivesOnline = onlineDisks
	tenant.Status.DrivesOffline = offlineDisks
	// the larger of the two reports of this check, not the stored count: once the
	// drives have healed the count goes back to 0
	tenant.Status.DrivesHealing = max(int32(healthResult.HealingDrives), healingDisks)

	applyDriveHealth(tenant)

	if tenantUpdate, err := writer.write(context.Background(), tenant); err != nil {
		klog.Infof("'%s/%s' Can't update tenant status: %v", tenant.Namespace, tenant.Name, err)
	} else {
		tenant = tenantUpdate
	}

	// Store the usage reported by the tiers
	tiersStatsCtx, cancelTiers := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancelTiers()
	tInfos, err := adminClnt.TierStats(tiersStatsCtx)
	if err != nil {
		klog.Infof("'%s/%s' Can't retrieve tenant tiers: %v", tenant.Namespace, tenant.Name, err)
	}
	if tInfos != nil {
		var tiersUsage []miniov2.TierUsage
		for _, tier := range tInfos {
			tiersUsage = append(tiersUsage, miniov2.TierUsage{
				Name:      tier.Name,
				Type:      tier.Type,
				TotalSize: int64(tier.Stats.TotalSize),
			})
		}
		tenant.Status.Usage.Tiers = tiersUsage
		if tenantUpdate, err := writer.write(context.Background(), tenant); err != nil {
			klog.Infof("'%s/%s' Can't update tenant status with tiers: %v", tenant.Namespace, tenant.Name, err)
		} else {
			tenant = tenantUpdate
		}
	}

	return tenant, nil
}

// HealthResult holds the results from cluster/health query into MinIO
type HealthResult struct {
	StatusCode        int
	HealingDrives     int
	WriteQuorumDrives int
}

// syncHealthCheckHandler acts on work items from the healthCheckQueue
func (c *Controller) syncHealthCheckHandler(key string) (Result, error) {
	// Convert the namespace/name string into a distinct namespace and name
	if key == "" {
		runtime.HandleError(fmt.Errorf("Invalid resource key: %s", key))
		return WrapResult(Result{}, nil)
	}

	namespace, tenantName := key2NamespaceName(key)

	// Get the Tenant resource with this namespace/name
	tenant, err := c.minioClientSet.MinioV2().Tenants(namespace).Get(context.Background(), tenantName, metav1.GetOptions{})
	if err != nil {
		// The Tenant resource may no longer exist, in which case we stop processing.
		if k8serrors.IsNotFound(err) {
			runtime.HandleError(fmt.Errorf("Tenant '%s' in work queue no longer exists", key))
			return WrapResult(Result{}, nil)
		}
		return WrapResult(Result{}, err)
	}

	tenant.EnsureDefaults()

	tenant, err = c.updateHealthStatusForTenant(tenant)
	if err != nil {
		klog.Errorf("%v", err)
		return WrapResult(Result{}, err)
	}

	// Add tenant to the health check queue again until is green again
	if tenant != nil && tenant.Status.HealthStatus != miniov2.HealthStatusGreen {
		c.healthCheckQueue.AddAfter(key, 1*time.Second)
	}

	return WrapResult(Result{}, nil)
}

// safeToInt64 converts an unsigned 64-bit integer to a signed int64
// and round to the upper limit of the integer, instead of returning
// a negative value.
func safeToInt64(u uint64) int64 {
	const maxInt64 = ^uint64(0) >> 1
	if u > maxInt64 {
		u = maxInt64
	}
	return int64(u)
}
