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
// erasure layout the tenant reports, not from the number of servers alone: a
// pool can lose as many servers at once as its erasure sets can lose drives,
// divided by the drives one server holds in one set. Drives that are already
// offline or healing on servers whose pods count as healthy use up part of that
// allowance: Kubernetes cannot see them, so the budget shrinks by them, down to
// 0 (no eviction) until they are back.

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/minio/madmin-go/v3"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/runtime"
	corev1 "k8s.io/api/core/v1"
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
	// Unavailable is the largest number of drives of one erasure set of the
	// pool that are offline or healing on servers whose pods count as healthy.
	Unavailable int
	// Servers are the pool's servers (pod names), as the drives name them.
	Servers map[string]bool
}

// poolParity is the data and parity of the standard storage class in a pool
// whose sets have setDrives drives. The server reports one parity for all pools
// (pool 0's when no storage class is configured) and data = set size - that
// parity; the parity a pool really writes with is at most half its set.
func poolParity(setDrives, reportedParity int) (data, parity int) {
	parity = min(reportedParity, setDrives/2)
	return setDrives - parity, parity
}

// poolLayouts reads the erasure layout of every pool from a StorageInfo answer.
// Pools are in the server's order, which is the order of tenant.Spec.Pools.
// healthy reports whether a server's pod counts as healthy for a budget (Ready);
// drives of other servers are not counted as unavailable, Kubernetes already
// counts their pods.
func poolLayouts(info madmin.StorageInfo, healthy func(server string) bool) ([]poolLayout, error) {
	data := info.Backend.StandardSCData
	if len(data) == 0 {
		return nil, fmt.Errorf("no erasure layout in the storage info")
	}
	parities := info.Backend.StandardSCParities
	if len(parities) == 0 {
		// servers report one parity for all pools
		parities = make([]int, len(data))
		for i := range parities {
			parities[i] = info.Backend.StandardSCParity
		}
	}
	if len(parities) != len(data) {
		return nil, fmt.Errorf("storage info: %d pools with data drives, %d with parity", len(data), len(parities))
	}

	layouts := make([]poolLayout, len(data))
	for i := range layouts {
		setDrives := data[i] + parities[i]
		if i < len(info.Backend.DrivesPerSet) && info.Backend.DrivesPerSet[i] > 0 {
			setDrives = info.Backend.DrivesPerSet[i]
		}
		layouts[i].Data, layouts[i].Parity = poolParity(setDrives, parities[i])
		if layouts[i].Data <= 0 {
			return nil, fmt.Errorf("storage info: pool %d: sets of %d drives with parity %d", i, setDrives, parities[i])
		}
		layouts[i].Servers = map[string]bool{}
	}

	type set struct{ pool, set int }
	type serverInSet struct {
		set
		server string
	}
	drives := map[serverInSet]int{}
	unavailable := map[set]int{}
	for _, disk := range info.Disks {
		if disk.PoolIndex < 0 || disk.PoolIndex >= len(data) {
			return nil, fmt.Errorf("storage info: drive %q in pool %d of %d", disk.Endpoint, disk.PoolIndex, len(data))
		}
		server := endpointServer(disk.Endpoint)
		s := set{disk.PoolIndex, disk.SetIndex}
		drives[serverInSet{s, server}]++
		layouts[disk.PoolIndex].Servers[server] = true
		if (disk.State != madmin.DriveStateOk || disk.Healing) && (healthy == nil || healthy(server)) {
			unavailable[s]++
		}
	}
	for k, n := range drives {
		layouts[k.pool].DrivesPerServerInSet = max(layouts[k.pool].DrivesPerServerInSet, n)
	}
	for k, n := range unavailable {
		layouts[k.pool].Unavailable = max(layouts[k.pool].Unavailable, n)
	}
	for i, l := range layouts {
		if l.DrivesPerServerInSet == 0 {
			return nil, fmt.Errorf("storage info: no drives of pool %d", i)
		}
	}
	return layouts, nil
}

// endpointServer is the server of a drive endpoint: its pod name, the first
// label of the host ("https://t-pool-0-3.t-hl.ns.svc.cluster.local:9000/export0"
// -> "t-pool-0-3"); an IP address as it is. A local path stands for the one
// server of a single-server setup.
func endpointServer(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return ""
	}
	host := u.Hostname()
	if net.ParseIP(host) != nil {
		return host
	}
	if name, _, found := strings.Cut(host, "."); found && name != "" {
		return name
	}
	return host
}

// serversPoolCanLose is the number of servers of a pool that may be down at
// once with every object of the standard storage class still readable and
// writable, given the drives already unavailable. Reads need the data drives of
// each erasure set; when data equals parity a write needs one drive more.
func serversPoolCanLose(l poolLayout) int {
	if l.DrivesPerServerInSet <= 0 {
		return 0
	}
	drives := l.Parity
	if l.Data == l.Parity {
		drives--
	}
	drives -= l.Unavailable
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
		logPDBOnChange(tenant, "", fmt.Sprintf("annotation %s=%q is not a number >= 1, using %d",
			PDBMaxUnavailableAnnotation, v, defaultPDBMaxUnavailable))
		return defaultPDBMaxUnavailable, true
	}
	logPDBOnChange(tenant, "", "")
	return defaultPDBMaxUnavailable, true
}

// pdbLogged holds the last message logged per tenant pool ("" key: the tenant),
// so that a state that lasts is logged once, not on every health check.
var pdbLogged sync.Map

// logPDBOnChange logs msg for a tenant's pool when it differs from the last one
// logged; an empty msg only clears it.
func logPDBOnChange(tenant *miniov2.Tenant, pool, msg string) {
	key := tenant.Namespace + "/" + tenant.Name + "/" + pool
	if prev, ok := pdbLogged.Load(key); ok && prev.(string) == msg {
		return
	}
	pdbLogged.Store(key, msg)
	if msg == "" {
		return
	}
	if pool != "" {
		msg = "pool " + pool + ": " + msg
	}
	klog.Warningf("'%s/%s' disruption budget: %s", tenant.Namespace, tenant.Name, msg)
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

// podHealthy is a pod a PodDisruptionBudget counts as healthy: Ready and not
// being deleted.
func podHealthy(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// foreignBudget is the name of a budget the tenant does not control whose
// selector matches one of the pods, or "".
func foreignBudget(tenant *miniov2.Tenant, budgets []policyv1.PodDisruptionBudget, pods []*corev1.Pod) string {
	for i := range budgets {
		pdb := &budgets[i]
		if metav1.IsControlledBy(pdb, tenant) || pdb.Spec.Selector == nil {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
		if err != nil || selector.Empty() {
			continue
		}
		for _, pod := range pods {
			if selector.Matches(labels.Set(pod.Labels)) {
				return pdb.Name
			}
		}
	}
	return ""
}

// syncPoolDisruptionBudgets keeps one budget per pool, sized from the erasure
// layout in info. It changes nothing while the layout and the spec disagree (a
// pool being added or decommissioned), never touches a budget the tenant does
// not own, and gives a pool no budget of its own while another budget covers its
// pods (two budgets over one pod make every eviction of it fail).
func (c *Controller) syncPoolDisruptionBudgets(ctx context.Context, tenant *miniov2.Tenant, info madmin.StorageInfo) error {
	wanted, enabled := wantedPDBMaxUnavailable(tenant)
	if !enabled {
		return c.deletePoolDisruptionBudgets(ctx, tenant, nil)
	}

	podList := &corev1.PodList{}
	if err := c.k8sClient.List(ctx, podList, client.InNamespace(tenant.Namespace),
		client.MatchingLabels{miniov2.TenantLabel: tenant.Name}); err != nil {
		return err
	}
	healthy := map[string]bool{}
	poolPods := map[string][]*corev1.Pod{}
	for i := range podList.Items {
		pod := &podList.Items[i]
		healthy[pod.Name] = podHealthy(pod)
		poolPods[pod.Labels[miniov2.PoolLabel]] = append(poolPods[pod.Labels[miniov2.PoolLabel]], pod)
	}

	layouts, err := poolLayouts(info, func(server string) bool { return healthy[server] })
	if err != nil {
		return err
	}
	if msg := layoutMismatch(tenant, layouts); msg != "" {
		logPDBOnChange(tenant, "", msg+": budgets unchanged")
		return nil
	}
	logPDBOnChange(tenant, "", "")

	budgets := &policyv1.PodDisruptionBudgetList{}
	if err := c.k8sClient.List(ctx, budgets, client.InNamespace(tenant.Namespace)); err != nil {
		return err
	}

	keep := map[string]bool{}
	for i := range tenant.Spec.Pools {
		pool := &tenant.Spec.Pools[i]
		layout := layouts[i]
		static := layout
		static.Unavailable = 0
		if serversPoolCanLose(static) < 1 {
			// a budget of 0 for good would block every drain of these nodes
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("one server holds %d drives of an erasure set with %d data and %d parity drives;"+
				" evicting one server takes objects below quorum, so the pool has no disruption budget",
				layout.DrivesPerServerInSet, layout.Data, layout.Parity))
			continue
		}
		if name := foreignBudget(tenant, budgets.Items, poolPods[pool.Name]); name != "" {
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("PodDisruptionBudget %s, not the tenant's, covers its pods;"+
				" a second budget would make every eviction fail, so the Operator keeps none", name))
			continue
		}
		canLose := serversPoolCanLose(layout)
		maxUnavailable := min(wanted, canLose, int(pool.Servers)-1)
		switch {
		case maxUnavailable < 1:
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("%d drives of an erasure set are offline or healing on running servers:"+
				" no eviction until they are back (maxUnavailable 0)", layout.Unavailable))
			maxUnavailable = 0
		case wanted > canLose:
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("%s=%d capped to %d by the erasure layout", PDBMaxUnavailableAnnotation, wanted, maxUnavailable))
		default:
			logPDBOnChange(tenant, pool.Name, "")
		}
		keep[pool.Name] = true
		if err := c.syncPoolDisruptionBudget(ctx, tenant, pool, maxUnavailable); err != nil {
			return err
		}
	}
	return c.deletePoolDisruptionBudgets(ctx, tenant, keep)
}

// layoutMismatch says why the reported layout is not the spec's pools, or "":
// the number of pools, or a pool whose servers are not the pods of its
// StatefulSet (a pool replaced by another while the servers still run the old
// arguments).
func layoutMismatch(tenant *miniov2.Tenant, layouts []poolLayout) string {
	if len(layouts) != len(tenant.Spec.Pools) {
		return fmt.Sprintf("%d pools in the spec, %d in the storage info", len(tenant.Spec.Pools), len(layouts))
	}
	for i := range tenant.Spec.Pools {
		pool := &tenant.Spec.Pools[i]
		if pool.Servers <= 1 {
			// one server: its drives are local paths, and it gets no budget anyway
			continue
		}
		prefix := tenant.PoolStatefulsetName(pool) + "-"
		legacy := tenant.LegacyStatefulsetName(pool) + "-"
		for server := range layouts[i].Servers {
			if !strings.HasPrefix(server, prefix) && !strings.HasPrefix(server, legacy) {
				return fmt.Sprintf("pool %d of the storage info has server %q, not one of %s*", i, server, prefix)
			}
		}
		if len(layouts[i].Servers) != int(pool.Servers) {
			return fmt.Sprintf("pool %s: %d servers in the spec, %d in the storage info", pool.Name, pool.Servers, len(layouts[i].Servers))
		}
	}
	return ""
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
			// a budget of this name the tenant does not own covers the pool's pods:
			// foreignBudget has found it already, unless the pool has no pods yet
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("PodDisruptionBudget %s exists and is not the tenant's; left as it is", existing.Name))
			return nil
		}
	case k8serrors.IsNotFound(err):
	default:
		return err
	}

	value := intstr.FromInt32(int32(maxUnavailable))
	alwaysAllow := policyv1.AlwaysAllow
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
		// a pod that is not Ready adds nothing to the erasure sets' quorum: it
		// may always be evicted, or its node could never be drained
		pdb.Spec.UnhealthyPodEvictionPolicy = &alwaysAllow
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
