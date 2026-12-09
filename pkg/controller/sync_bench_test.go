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

// A bench that drives the whole syncHandler over fake clients, written for
// the verification of an external review of the restarts (fork note 38).

import (
	"context"
	"net/http"
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// syncBench drives syncHandler over fake clients: a tenant t1 with pool-0 in
// the spec and the pool status given.
type syncBench struct {
	t        *testing.T
	c        *Controller
	kube     *fake.Clientset
	minio    *miniofake.Clientset
	recorder *record.FakeRecorder
	ssIdx    cache.Indexer
	svcIdx   cache.Indexer
}

func newSyncBench(t *testing.T, pools []miniov2.PoolStatus) *syncBench {
	t.Helper()
	t.Setenv("OPERATOR_SIDECAR_IMAGE", "sidecar:v1")
	off := false
	tenant := configTenant()
	tenant.Spec.RequestAutoCert = &off
	tenant.Spec.Pools[0].VolumeClaimTemplate = &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "data"},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			},
		},
	}
	tenant.Status.SyncVersion = currentVersion
	tenant.Status.Certificates.AutoCertEnabled = &off
	tenant.Status.HealthStatus = miniov2.HealthStatusGreen
	tenant.Status.Pools = pools

	// the StatefulSet of the pool that is no longer in the spec
	pool1 := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "t1-pool-1", Namespace: "ns"}}
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
		pool1,
	)
	minio := miniofake.NewSimpleClientset(tenant.DeepCopy())
	// The fake clientset stores what UpdateStatus sends, and the Operator
	// sends the status with an empty spec: put the spec back.
	spec := tenant.Spec.DeepCopy()
	minio.PrependReactor("update", "tenants", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if ua, ok := action.(k8stesting.UpdateActionImpl); ok && ua.GetSubresource() == "status" {
			ua.GetObject().(*miniov2.Tenant).Spec = *spec.DeepCopy()
		}
		return false, nil, nil
	})
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := miniov2.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	indexers := cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc}
	b := &syncBench{
		t: t, kube: kube, minio: minio, recorder: record.NewFakeRecorder(1000),
		ssIdx:  cache.NewIndexer(cache.MetaNamespaceKeyFunc, indexers),
		svcIdx: cache.NewIndexer(cache.MetaNamespaceKeyFunc, indexers),
	}
	b.c = &Controller{
		kubeClientSet:       kube,
		minioClientSet:      minio,
		k8sClient:           ctrlfake.NewClientBuilder().WithScheme(scheme).Build(),
		recorder:            b.recorder,
		podInformer:         newPodIndexer(),
		restartExpectations: restarts.NewExpectations(restarts.DefaultExpectationsTTL),
		statefulSetLister:   appslisters.NewStatefulSetLister(b.ssIdx),
		serviceLister:       corelisters.NewServiceLister(b.svcIdx),
		transport:           &http.Transport{},
	}
	return b
}

// feed is the informers: what the API has goes into the listers.
func (b *syncBench) feed() {
	b.t.Helper()
	ctx := context.Background()
	sets, err := b.kube.AppsV1().StatefulSets("ns").List(ctx, metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := b.ssIdx.Replace(nil, ""); err != nil {
		b.t.Fatal(err)
	}
	for i := range sets.Items {
		if err := b.ssIdx.Add(&sets.Items[i]); err != nil {
			b.t.Fatal(err)
		}
	}
	svcs, err := b.kube.CoreV1().Services("ns").List(ctx, metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := b.svcIdx.Replace(nil, ""); err != nil {
		b.t.Fatal(err)
	}
	for i := range svcs.Items {
		if err := b.svcIdx.Add(&svcs.Items[i]); err != nil {
			b.t.Fatal(err)
		}
	}
}

func (b *syncBench) tenant() *miniov2.Tenant {
	b.t.Helper()
	tenant, err := b.minio.MinioV2().Tenants("ns").Get(context.Background(), "t1", metav1.GetOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	return tenant
}

func (b *syncBench) pool1Exists() bool {
	_, err := b.kube.AppsV1().StatefulSets("ns").Get(context.Background(), "t1-pool-1", metav1.GetOptions{})
	return !k8serrors.IsNotFound(err)
}

// A pool added to a running tenant and taken out of the spec again before it
// was initialized is removed: the sync does not wait for it to initialize for
// ever (fork note 38). The control: an initialized pool taken out.
func TestRemoveUninitializedPool(t *testing.T) {
	for _, state := range []miniov2.PoolState{miniov2.PoolCreated, miniov2.PoolNotCreated, miniov2.PoolInitialized} {
		t.Run(string(state), func(t *testing.T) {
			b := newSyncBench(t, []miniov2.PoolStatus{
				{SSName: "t1-pool-0", State: miniov2.PoolInitialized},
				{SSName: "t1-pool-1", State: state},
			})
			var results []string
			for i := 0; i < 5; i++ {
				result, err := b.c.syncHandler("ns/t1")
				b.feed()
				switch {
				case err != nil:
					results = append(results, "error: "+err.Error())
				case result.RequeueAfter > 0:
					results = append(results, "requeue after "+result.RequeueAfter.String())
				default:
					results = append(results, "ok")
				}
			}
			tenant := b.tenant()
			for _, r := range results {
				if strings.Contains(r, "Waiting for all pools to initialize") {
					t.Errorf("syncs: %s", strings.Join(results, " | "))
					break
				}
			}
			if b.pool1Exists() || len(tenant.Status.Pools) != 1 {
				t.Errorf("the pool taken out of the spec is not removed: status.pools %+v, StatefulSet t1-pool-1 exists: %v",
					tenant.Status.Pools, b.pool1Exists())
			}
		})
	}
}
