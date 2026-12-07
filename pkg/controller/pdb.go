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
// offline or healing use up part of that allowance: Kubernetes counts pods, not
// drives, so the budget shrinks by them, down to 0 (no eviction) until they are
// back.

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/minio/madmin-go/v3"
	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/runtime"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// PDBEnv turns the pool disruption budgets on for every tenant ("on");
	// off by default.
	PDBEnv = "OPERATOR_POOL_DISRUPTION_BUDGETS"
	// PDBAnnotation on a Tenant overrides PDBEnv: "enabled" turns the pool
	// disruption budgets on for the tenant, "disabled" turns them off and the
	// Operator deletes the budgets it owns for the tenant.
	PDBAnnotation = "v1.min.io/pdb"
	// PDBMaxUnavailableAnnotation on a Tenant: the number of servers of a pool
	// that may be evicted at once. Capped by what the erasure layout allows.
	PDBMaxUnavailableAnnotation = "v1.min.io/pdb-max-unavailable"
	// pdbDisabled and pdbEnabled are the values of PDBAnnotation.
	pdbDisabled = "disabled"
	pdbEnabled  = "enabled"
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
	// pool that are offline or healing.
	Unavailable int
	// Servers are the pool's servers: the drives' host (host:port) -> the first
	// label of the host, the pod name when the Operator names the servers.
	Servers map[string]string
}

// poolParity is the data and parity of the standard storage class in a pool
// whose sets have setDrives drives. The server applies one parity to all pools
// (the configured one, or the default for pool 0's set size) and refuses to
// start when it is more than half of a pool's set; the cap here only guards
// against a report that breaks that rule.
func poolParity(setDrives, reportedParity int) (data, parity int) {
	parity = min(reportedParity, setDrives/2)
	return setDrives - parity, parity
}

// poolLayouts reads the erasure layout of every pool from a StorageInfo answer.
// Pools are in the server's order, which is the order of tenant.Spec.Pools.
func poolLayouts(info madmin.StorageInfo) ([]poolLayout, error) {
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
		layouts[i].Servers = map[string]string{}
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
		server := endpointHost(disk.Endpoint)
		s := set{disk.PoolIndex, disk.SetIndex}
		drives[serverInSet{s, server}]++
		layouts[disk.PoolIndex].Servers[server] = endpointServer(disk.Endpoint)
		// counted whatever the state of the server's pod: a pod that is Ready
		// again has its drives back only when the tenant reports them "ok"
		if disk.State != madmin.DriveStateOk || disk.Healing {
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

// endpointHost is the server of a drive endpoint as the drives name it: its
// host and port; "" for a local path (the one server of a single-server setup).
func endpointHost(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil {
		return u.Host
	}
	return ""
}

// endpointServer is the server of a drive endpoint: the first label of the host
// ("https://t-pool-0-3.t-hl.ns.svc.cluster.local:9000/export0" -> "t-pool-0-3",
// the pod name); an IP address as it is. A local path stands for the one server
// of a single-server setup.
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

// pdbMode is what the Operator does with a tenant's pool disruption budgets.
type pdbMode int

const (
	// pdbOff: nothing - no budget created, changed or deleted, including the
	// ones the upstream Operator v6 left (the default).
	pdbOff pdbMode = iota
	// pdbDelete: the tenant's own budgets are deleted (annotation "disabled").
	pdbDelete
	// pdbOn: one budget per pool, kept to the layout.
	pdbOn
)

// pdbModeOf is the tenant's mode: its PDBAnnotation, else PDBEnv.
func pdbModeOf(tenant *miniov2.Tenant) pdbMode {
	v := strings.TrimSpace(tenant.GetAnnotations()[PDBAnnotation])
	switch {
	case strings.EqualFold(v, pdbDisabled):
		logPDBOnChange(tenant, pdbLogMode, "")
		return pdbDelete
	case strings.EqualFold(v, pdbEnabled):
		logPDBOnChange(tenant, pdbLogMode, "")
		return pdbOn
	case v != "":
		logPDBOnChange(tenant, pdbLogMode, fmt.Sprintf("annotation %s=%q is neither %q nor %q, using the Operator's %s",
			PDBAnnotation, v, pdbEnabled, pdbDisabled, PDBEnv))
	default:
		logPDBOnChange(tenant, pdbLogMode, "")
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(PDBEnv))) {
	case "on", "true", "yes", "1", "enabled":
		return pdbOn
	}
	return pdbOff
}

// wantedPDBMaxUnavailable is the requested servers per pool (default one).
func wantedPDBMaxUnavailable(tenant *miniov2.Tenant) int {
	annotations := tenant.GetAnnotations()
	if v, ok := annotations[PDBMaxUnavailableAnnotation]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err == nil && n >= 1 {
			logPDBOnChange(tenant, pdbLogAnnotation, "")
			return n
		}
		logPDBOnChange(tenant, pdbLogAnnotation, fmt.Sprintf("annotation %s=%q is not a number >= 1, using %d",
			PDBMaxUnavailableAnnotation, v, defaultPDBMaxUnavailable))
		return defaultPDBMaxUnavailable
	}
	logPDBOnChange(tenant, pdbLogAnnotation, "")
	return defaultPDBMaxUnavailable
}

// Keys of the tenant-wide messages of logPDBOnChange (pool keys are pool names).
const (
	pdbLogAnnotation = " annotation"
	pdbLogLayout     = " layout"
	pdbLogMode       = " mode"
)

// pdbLogged holds the last message logged per tenant and key (a pool name, or
// one of the pdbLog keys), so that a state that lasts is logged once, not on
// every health check.
var pdbLogged sync.Map

// logPDBOnChange logs msg for a tenant and key when it differs from the last
// one logged; an empty msg only clears it.
func logPDBOnChange(tenant *miniov2.Tenant, key, msg string) {
	k := tenant.Namespace + "/" + tenant.Name + "/" + key
	if prev, ok := pdbLogged.Load(k); ok && prev.(string) == msg {
		return
	}
	pdbLogged.Store(k, msg)
	if msg == "" {
		return
	}
	if !strings.HasPrefix(key, " ") {
		msg = "pool " + key + ": " + msg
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

// foreignBudget is the name of a budget the tenant does not control whose
// selector matches one of the pods, or "". An empty selector matches every pod
// of the namespace; only a missing one matches none.
func foreignBudget(tenant *miniov2.Tenant, budgets []policyv1.PodDisruptionBudget, pods []corev1.Pod) string {
	for i := range budgets {
		pdb := &budgets[i]
		if metav1.IsControlledBy(pdb, tenant) || pdb.Spec.Selector == nil {
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
		if err != nil {
			continue
		}
		for j := range pods {
			if selector.Matches(labels.Set(pods[j].Labels)) {
				return pdb.Name
			}
		}
	}
	return ""
}

// syncPoolDisruptionBudgets keeps one budget per pool, sized from the erasure
// layout in info; pods are the tenant's pods. It changes nothing while the
// layout and the spec disagree (a pool being added or decommissioned), never
// touches a budget the tenant does not own, and gives a pool no budget of its
// own while another budget covers its pods (two budgets over one pod make every
// eviction of it fail). Only in pdbOn mode; with "disabled" the health check
// deletes the tenant's budgets before it calls the tenant.
func (c *Controller) syncPoolDisruptionBudgets(ctx context.Context, tenant *miniov2.Tenant, info madmin.StorageInfo, pods []corev1.Pod) error {
	if pdbModeOf(tenant) != pdbOn {
		return nil
	}
	wanted := wantedPDBMaxUnavailable(tenant)

	layouts, err := poolLayouts(info)
	if err != nil {
		return err
	}
	if msg := layoutMismatch(tenant, layouts, c.hostsTemplate == ""); msg != "" {
		logPDBOnChange(tenant, pdbLogLayout, msg+": budgets unchanged")
		return nil
	}
	logPDBOnChange(tenant, pdbLogLayout, "")

	budgets := &policyv1.PodDisruptionBudgetList{}
	if err := c.k8sClient.List(ctx, budgets, client.InNamespace(tenant.Namespace)); err != nil {
		return err
	}
	poolPods := map[string][]corev1.Pod{}
	for i := range pods {
		pool := pods[i].Labels[miniov2.PoolLabel]
		poolPods[pool] = append(poolPods[pool], pods[i])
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
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("%d drives of an erasure set are offline or healing:"+
				" no eviction until they are back (maxUnavailable 0)", layout.Unavailable))
			maxUnavailable = 0
		case wanted > maxUnavailable && layout.Unavailable > 0:
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("%d servers wanted, %d allowed: %d drives of an erasure set are offline or healing",
				wanted, maxUnavailable, layout.Unavailable))
		case wanted > maxUnavailable:
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("%s=%d capped to %d by the erasure layout", PDBMaxUnavailableAnnotation, wanted, maxUnavailable))
		default:
			logPDBOnChange(tenant, pool.Name, "")
		}
		keep[pool.Name] = true
		if err := c.syncPoolDisruptionBudget(ctx, tenant, pool, maxUnavailable, budgets.Items); err != nil {
			return err
		}
	}
	return c.deleteListedPoolDisruptionBudgets(ctx, tenant, keep, budgets.Items)
}

// layoutMismatch says why the reported layout is not the spec's pools, or "":
// the number of pools or of a pool's servers, or (byName: the Operator names the
// servers after their pods, no hosts template) a pool whose servers are not the
// pods of its StatefulSet - a pool replaced by another while the servers still
// run the old arguments.
func layoutMismatch(tenant *miniov2.Tenant, layouts []poolLayout, byName bool) string {
	if len(layouts) != len(tenant.Spec.Pools) {
		return fmt.Sprintf("%d pools in the spec, %d in the storage info", len(tenant.Spec.Pools), len(layouts))
	}
	for i := range tenant.Spec.Pools {
		pool := &tenant.Spec.Pools[i]
		if pool.Servers <= 1 {
			// one server: its drives are local paths, and it gets no budget anyway
			continue
		}
		if len(layouts[i].Servers) != int(pool.Servers) {
			return fmt.Sprintf("pool %s: %d servers in the spec, %d in the storage info", pool.Name, pool.Servers, len(layouts[i].Servers))
		}
		if !byName {
			continue
		}
		for _, server := range layouts[i].Servers {
			if !isPodOf(server, tenant.PoolStatefulsetName(pool)) && !isPodOf(server, tenant.LegacyStatefulsetName(pool)) {
				return fmt.Sprintf("pool %d of the storage info has server %q, not a pod of %s", i, server, tenant.PoolStatefulsetName(pool))
			}
		}
	}
	return ""
}

// isPodOf reports whether name is a pod of the StatefulSet ssName: ssName, a
// dash and an ordinal.
func isPodOf(name, ssName string) bool {
	ordinal, found := strings.CutPrefix(name, ssName+"-")
	if !found || ordinal == "" {
		return false
	}
	for _, r := range ordinal {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// syncPoolDisruptionBudget creates or updates the budget of one pool; budgets
// are the namespace's budgets.
func (c *Controller) syncPoolDisruptionBudget(ctx context.Context, tenant *miniov2.Tenant, pool *miniov2.Pool, maxUnavailable int,
	budgets []policyv1.PodDisruptionBudget,
) error {
	name := poolPDBName(tenant, pool)
	value := intstr.FromInt32(int32(maxUnavailable))
	selector := metav1.SetAsLabelSelector(labels.Set(poolSelector(tenant, pool.Name)))
	for i := range budgets {
		existing := &budgets[i]
		if existing.Name != name {
			continue
		}
		if !metav1.IsControlledBy(existing, tenant) {
			// foreignBudget has found it already, unless the pool has no pods yet
			logPDBOnChange(tenant, pool.Name, fmt.Sprintf("PodDisruptionBudget %s exists and is not the tenant's; left as it is", existing.Name))
			return nil
		}
		if existing.Spec.MinAvailable == nil && existing.Spec.MaxUnavailable != nil && *existing.Spec.MaxUnavailable == value &&
			existing.Spec.UnhealthyPodEvictionPolicy == nil && equality.Semantic.DeepEqual(existing.Spec.Selector, selector) &&
			labels.SelectorFromSet(poolSelector(tenant, pool.Name)).Matches(labels.Set(existing.Labels)) {
			return nil
		}
	}

	pdb := &policyv1.PodDisruptionBudget{}
	pdb.SetName(name)
	pdb.SetNamespace(tenant.Namespace)
	_, err := runtime.NewObjectSyncer(ctx, c.k8sClient, tenant, func() error {
		if pdb.Labels == nil {
			pdb.Labels = map[string]string{}
		}
		for k, v := range poolSelector(tenant, pool.Name) {
			pdb.Labels[k] = v
		}
		// the v6 budgets carry minAvailable; only one of the two may be set
		pdb.Spec.MinAvailable = nil
		pdb.Spec.MaxUnavailable = &value
		pdb.Spec.Selector = selector
		// Kubernetes' default for pods that are not Ready: evicted only while the
		// pool is within its budget. AlwaysAllow would let a drain evict a serving
		// pod in the second its probe fails (period 1 s, one failure), whatever
		// the budget.
		pdb.Spec.UnhealthyPodEvictionPolicy = nil
		return nil
	}, pdb, runtime.SyncTypeCreateOrUpdate).Sync(ctx)
	return err
}

// deletePoolDisruptionBudgets deletes all the tenant's own budgets.
func (c *Controller) deletePoolDisruptionBudgets(ctx context.Context, tenant *miniov2.Tenant) error {
	list := &policyv1.PodDisruptionBudgetList{}
	if err := c.k8sClient.List(ctx, list, client.InNamespace(tenant.Namespace),
		client.MatchingLabels{miniov2.TenantLabel: tenant.Name}); err != nil {
		return err
	}
	return c.deleteListedPoolDisruptionBudgets(ctx, tenant, nil, list.Items)
}

// deleteListedPoolDisruptionBudgets deletes the tenant's own budgets among
// budgets whose pool is not in keep (nil: all of them).
func (c *Controller) deleteListedPoolDisruptionBudgets(ctx context.Context, tenant *miniov2.Tenant, keep map[string]bool,
	budgets []policyv1.PodDisruptionBudget,
) error {
	for i := range budgets {
		pdb := &budgets[i]
		if !metav1.IsControlledBy(pdb, tenant) || pdb.Labels[miniov2.TenantLabel] != tenant.Name || keep[pdb.Labels[miniov2.PoolLabel]] {
			continue
		}
		if err := c.k8sClient.Delete(ctx, pdb); client.IgnoreNotFound(err) != nil {
			return err
		}
		klog.Infof("'%s/%s' PodDisruptionBudget %s deleted", tenant.Namespace, tenant.Name, pdb.Name)
	}
	return nil
}
