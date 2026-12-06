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

// Pod disruption budgets of the tenant's pools (fork note 19).
//
// A PodDisruptionBudget limits voluntary evictions (`kubectl drain`, node
// upgrades, the cluster autoscaler) of a pool's pods. Its size comes from the
// erasure layout the tenant reports, not from the number of servers alone:
// a pool can lose as many servers at once as its erasure sets can lose drives,
// divided by the drives one server holds in one set.

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/minio/madmin-go/v3"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/runtime"
	policyv1 "k8s.io/api/policy/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// PDBAnnotation on a Tenant: "disabled" turns the pool disruption budgets
	// off; the Operator then deletes the budgets it owns for the tenant.
	PDBAnnotation = "v1.min.io/pdb"
	// PDBMaxUnavailableAnnotation on a Tenant: the number of servers of a pool
	// that may be evicted at once. Capped by what the erasure layout allows.
	PDBMaxUnavailableAnnotation = "v1.min.io/pdb-max-unavailable"
	// pdbDisabled is the value of PDBAnnotation that turns the budgets off.
	pdbDisabled = "disabled"
	// defaultPDBMaxUnavailable is one server per pool at a time.
	defaultPDBMaxUnavailable = 1
)

// poolLayout is the erasure layout of one pool, as the tenant reports it.
type poolLayout struct {
	// Data and Parity drives per erasure set of the standard storage class.
	Data, Parity int
	// DrivesPerServerInSet is the largest number of drives one server holds
	// in one erasure set of the pool.
	DrivesPerServerInSet int
}

// poolLayouts reads the erasure layout of every pool from a StorageInfo
// answer. Pools are in the server's order, which is the order of
// tenant.Spec.Pools.
func poolLayouts(info madmin.StorageInfo) ([]poolLayout, error) {
	data := info.Backend.StandardSCData
	if len(data) == 0 {
		return nil, fmt.Errorf("no erasure layout in the storage info")
	}
	parities := info.Backend.StandardSCParities
	if len(parities) == 0 {
		// older servers report one parity for all pools
		parities = make([]int, len(data))
		for i := range parities {
			parities[i] = info.Backend.StandardSCParity
		}
	}
	if len(parities) != len(data) {
		return nil, fmt.Errorf("storage info: %d pools with data drives, %d with parity", len(data), len(parities))
	}

	// drives per (pool, set, server)
	type key struct {
		pool, set int
		server    string
	}
	counts := map[key]int{}
	for _, disk := range info.Disks {
		if disk.PoolIndex < 0 || disk.PoolIndex >= len(data) {
			return nil, fmt.Errorf("storage info: drive %q in pool %d of %d", disk.Endpoint, disk.PoolIndex, len(data))
		}
		counts[key{disk.PoolIndex, disk.SetIndex, endpointServer(disk.Endpoint)}]++
	}

	layouts := make([]poolLayout, len(data))
	for i := range layouts {
		layouts[i] = poolLayout{Data: data[i], Parity: parities[i]}
	}
	for k, n := range counts {
		layouts[k.pool].DrivesPerServerInSet = max(layouts[k.pool].DrivesPerServerInSet, n)
	}
	for i, l := range layouts {
		if l.DrivesPerServerInSet == 0 {
			return nil, fmt.Errorf("storage info: no drives of pool %d", i)
		}
	}
	return layouts, nil
}

// endpointServer is the server part of a drive endpoint
// ("https://host:9000/export0" -> "host:9000"). A local path stands for the
// one server of a single-server setup.
func endpointServer(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host
	}
	return ""
}

// serversPoolCanLose is the number of servers of a pool that may be down at
// once with every object of the standard storage class still readable and
// writable. Reads and writes need the data drives of each erasure set; when
// data equals parity a write needs one drive more.
func serversPoolCanLose(l poolLayout) int {
	if l.DrivesPerServerInSet <= 0 {
		return 0
	}
	drives := l.Parity
	if l.Data == l.Parity {
		drives--
	}
	if drives <= 0 {
		return 0
	}
	return drives / l.DrivesPerServerInSet
}

// wantedPDBMaxUnavailable is the tenant's choice: (0, false) when the budgets
// are off, else the requested servers per pool (default one).
func wantedPDBMaxUnavailable(tenant *miniov2.Tenant) (int, bool) {
	annotations := tenant.GetAnnotations()
	if strings.EqualFold(strings.TrimSpace(annotations[PDBAnnotation]), pdbDisabled) {
		return 0, false
	}
	if v, ok := annotations[PDBMaxUnavailableAnnotation]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil && n >= 1 {
			return n, true
		}
		klog.Infof("'%s/%s' annotation %s=%q is not a number >= 1, using %d",
			tenant.Namespace, tenant.Name, PDBMaxUnavailableAnnotation, v, defaultPDBMaxUnavailable)
	}
	return defaultPDBMaxUnavailable, true
}

// poolPDBName is the budget's name, the same as the upstream Operator v6 gave
// it, so the budgets it left behind are taken over.
func poolPDBName(tenant *miniov2.Tenant, pool *miniov2.Pool) string {
	return tenant.Name + "-" + pool.Name
}

func poolSelector(tenant *miniov2.Tenant, poolName string) map[string]string {
	return map[string]string{
		miniov2.TenantLabel: tenant.Name,
		miniov2.PoolLabel:   poolName,
	}
}

// syncPoolDisruptionBudgets keeps one budget per pool, sized from the erasure
// layout in info. It changes nothing while the layout and the spec disagree
// (a pool being added or decommissioned), and never touches a budget the
// tenant does not own.
func (c *Controller) syncPoolDisruptionBudgets(ctx context.Context, tenant *miniov2.Tenant, info madmin.StorageInfo) error {
	wanted, enabled := wantedPDBMaxUnavailable(tenant)
	if !enabled {
		return c.deletePoolDisruptionBudgets(ctx, tenant, nil)
	}

	layouts, err := poolLayouts(info)
	if err != nil {
		return err
	}
	if len(layouts) != len(tenant.Spec.Pools) {
		klog.V(2).Infof("'%s/%s' %d pools in the spec, %d in the storage info: budgets unchanged",
			tenant.Namespace, tenant.Name, len(tenant.Spec.Pools), len(layouts))
		return nil
	}

	keep := map[string]bool{}
	for i := range tenant.Spec.Pools {
		pool := &tenant.Spec.Pools[i]
		if strings.TrimSpace(pool.Name) == "" {
			continue
		}
		canLose := serversPoolCanLose(layouts[i])
		maxUnavailable := min(wanted, canLose, int(pool.Servers)-1)
		if maxUnavailable < 1 {
			// a budget of 0 would block every drain of these nodes for good
			klog.Warningf("'%s/%s' pool %s: one server holds %d drives of an erasure set with %d data and %d parity drives;"+
				" evicting one server takes objects below quorum, so the pool has no disruption budget",
				tenant.Namespace, tenant.Name, pool.Name, layouts[i].DrivesPerServerInSet, layouts[i].Data, layouts[i].Parity)
			continue
		}
		if wanted > canLose {
			klog.V(2).Infof("'%s/%s' pool %s: %s=%d capped to %d by the erasure layout",
				tenant.Namespace, tenant.Name, pool.Name, PDBMaxUnavailableAnnotation, wanted, canLose)
		}
		keep[pool.Name] = true
		if err := c.syncPoolDisruptionBudget(ctx, tenant, pool, maxUnavailable); err != nil {
			return err
		}
	}
	return c.deletePoolDisruptionBudgets(ctx, tenant, keep)
}

// syncPoolDisruptionBudget creates or updates the budget of one pool.
func (c *Controller) syncPoolDisruptionBudget(ctx context.Context, tenant *miniov2.Tenant, pool *miniov2.Pool, maxUnavailable int) error {
	pdb := &policyv1.PodDisruptionBudget{}
	pdb.SetName(poolPDBName(tenant, pool))
	pdb.SetNamespace(tenant.Namespace)

	existing := &policyv1.PodDisruptionBudget{}
	err := c.k8sClient.Get(ctx, client.ObjectKeyFromObject(pdb), existing)
	switch {
	case err == nil:
		if !metav1.IsControlledBy(existing, tenant) {
			klog.Infof("'%s/%s' pool %s: PodDisruptionBudget %s exists and is not the tenant's; left as it is",
				tenant.Namespace, tenant.Name, pool.Name, existing.Name)
			return nil
		}
	case k8serrors.IsNotFound(err):
	default:
		return err
	}

	value := intstr.FromInt32(int32(maxUnavailable))
	_, err = runtime.NewObjectSyncer(ctx, c.k8sClient, tenant, func() error {
		if pdb.Labels == nil {
			pdb.Labels = map[string]string{}
		}
		for k, v := range poolSelector(tenant, pool.Name) {
			pdb.Labels[k] = v
		}
		// the v6 budgets carry minAvailable; only one of the two may be set
		pdb.Spec.MinAvailable = nil
		pdb.Spec.MaxUnavailable = &value
		pdb.Spec.Selector = metav1.SetAsLabelSelector(labels.Set(poolSelector(tenant, pool.Name)))
		return nil
	}, pdb, runtime.SyncTypeCreateOrUpdate).Sync(ctx)
	return err
}

// deletePoolDisruptionBudgets deletes the tenant's own budgets of the pools
// not in keep (nil: all of them).
func (c *Controller) deletePoolDisruptionBudgets(ctx context.Context, tenant *miniov2.Tenant, keep map[string]bool) error {
	list := &policyv1.PodDisruptionBudgetList{}
	if err := c.k8sClient.List(ctx, list, client.InNamespace(tenant.Namespace),
		client.MatchingLabels{miniov2.TenantLabel: tenant.Name}); err != nil {
		return err
	}
	for i := range list.Items {
		pdb := &list.Items[i]
		if !metav1.IsControlledBy(pdb, tenant) || keep[pdb.Labels[miniov2.PoolLabel]] {
			continue
		}
		if err := c.k8sClient.Delete(ctx, pdb); client.IgnoreNotFound(err) != nil {
			return err
		}
		klog.Infof("'%s/%s' PodDisruptionBudget %s deleted", tenant.Namespace, tenant.Name, pdb.Name)
	}
	return nil
}
