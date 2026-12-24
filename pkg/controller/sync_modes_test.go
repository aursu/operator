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
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	appslisters "k8s.io/client-go/listers/apps/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// The sync of a tenant, step by step (fork note 48).
//
// Each scenario runs syncHandler a few times, changes the Tenant and runs it
// again. The trace of every sync (its result, each call to the API, each
// event) and the state after it are compared with a golden file in
// testdata/sync-modes. The traces were taken on the code before syncHandler
// was split by restart mode; the split had to leave them as they were, and so
// had the removal of the StatefulSet restart mode (fork note 73).
//
// A change of behavior changes a golden file: regenerate with
//
//	go test ./pkg/controller/ -run TestSyncModes -update-sync-golden
//
// and read the diff. Every line of it is a change of what the Operator does,
// and the pull request says why.

var updateSyncGolden = flag.Bool("update-sync-golden", false, "rewrite testdata/sync-modes")

// modeBench is a sync bench that also plays the parts of a cluster the
// Operator waits for: the StatefulSet controller (generations, revisions,
// pods) and the pod informer (deletions).
type modeBench struct {
	*syncBench
	// specs is the spec of each StatefulSet as last seen, to raise its
	// generation when it changes.
	specs map[string]string
	// serial makes the UID of each pod created unique.
	serial int
	// checkExit and checkMessage are what a configuration check pod ends
	// with (fork note 54): exit 0, valid, unless a scenario says otherwise.
	checkExit    int32
	checkMessage string
}

// newModeBench is a bench. Every connection goes to a
// local server, whatever the address: the trace does not depend on the
// resolver or the network of the machine. With minioUp it answers 200 to
// everything (the health check passes, an admin call succeeds); without it,
// 500 (the health check fails, an admin call fails; the admin client does not
// retry a 500, so the test does not wait for its backoff).
func newModeBench(t *testing.T, minioUp bool) *modeBench {
	t.Helper()
	t.Setenv("OPERATOR_SIDECAR_IMAGE", "sidecar:v1")
	off := false
	tenant := configTenant()
	tenant.Generation = 1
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

	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	// A dry run writes nothing (the fake clientset would store it).
	dryRun := func(action k8stesting.Action) (bool, runtime.Object, error) {
		switch a := action.(type) {
		case k8stesting.CreateActionImpl:
			if len(a.CreateOptions.DryRun) > 0 {
				return true, a.GetObject(), nil
			}
		case k8stesting.UpdateActionImpl:
			if len(a.UpdateOptions.DryRun) > 0 {
				return true, a.GetObject(), nil
			}
		}
		return false, nil, nil
	}
	kube.PrependReactor("create", "*", dryRun)
	kube.PrependReactor("update", "*", dryRun)
	// The API server deletes the pods a DeleteCollection selects (the pre-pull
	// pods); the fake clientset would keep them.
	deleteCollectionOfPods(kube)
	minio := miniofake.NewSimpleClientset(tenant.DeepCopy())
	// The fake clientset stores what UpdateStatus sends, and the Operator
	// sends the status with an empty spec: keep the spec the Tenant has now.
	tenants := miniov2.SchemeGroupVersion.WithResource("tenants")
	minio.PrependReactor("update", "tenants", func(action k8stesting.Action) (bool, runtime.Object, error) {
		ua, ok := action.(k8stesting.UpdateActionImpl)
		if !ok || ua.GetSubresource() != "status" {
			return false, nil, nil
		}
		update := ua.GetObject().(*miniov2.Tenant)
		if current, err := minio.Tracker().Get(tenants, update.Namespace, update.Name); err == nil {
			update.Spec = *current.(*miniov2.Tenant).Spec.DeepCopy()
			update.Generation = current.(*miniov2.Tenant).Generation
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
	minioServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !minioUp {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(minioServer.Close)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, minioServer.Listener.Addr().String())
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
		transport:           &http.Transport{DialContext: dial},
	}
	return &modeBench{syncBench: b, specs: map[string]string{}}
}

// change changes the stored Tenant as kubectl would: a new generation when
// the spec changed.
func (b *modeBench) change(change func(*miniov2.Tenant)) {
	b.t.Helper()
	tenant := b.tenant()
	before, err := json.Marshal(tenant.Spec)
	if err != nil {
		b.t.Fatal(err)
	}
	change(tenant)
	after, err := json.Marshal(tenant.Spec)
	if err != nil {
		b.t.Fatal(err)
	}
	if string(before) != string(after) {
		tenant.Generation++
	}
	if _, err := b.minio.MinioV2().Tenants("ns").Update(context.Background(), tenant, metav1.UpdateOptions{}); err != nil {
		b.t.Fatal(err)
	}
}

// syncs runs syncHandler n times and writes the trace of each run; between
// runs the cluster catches up.
func (b *modeBench) syncs(trace *strings.Builder, n int) {
	b.t.Helper()
	for i := 0; i < n; i++ {
		b.kube.ClearActions()
		b.minio.ClearActions()
		result, err := b.c.syncHandler("ns/t1")
		fmt.Fprintf(trace, "-- sync: %s\n", resultLine(result, err))
		for _, a := range b.minio.Actions() {
			fmt.Fprintf(trace, "   minio %s\n", actionLine(a))
		}
		for _, line := range kubeActionLines(b.kube.Actions()) {
			fmt.Fprintf(trace, "   kube  %s\n", line)
		}
		for _, e := range drain(b.recorder) {
			fmt.Fprintf(trace, "   event %s\n", e)
		}
		b.catchUp()
	}
	b.state(trace)
}

// kubeActionLines are the trace lines of the actions, with every run of pod
// deletes in name order: the pods of a restart are deleted concurrently
// (fork note 62), in no fixed order.
func kubeActionLines(actions []k8stesting.Action) []string {
	lines := make([]string, len(actions))
	for i, a := range actions {
		lines[i] = actionLine(a)
	}
	podDelete := func(i int) bool {
		return actions[i].GetVerb() == "delete" && actions[i].GetResource().Resource == "pods"
	}
	for start := 0; start < len(actions); start++ {
		if !podDelete(start) {
			continue
		}
		end := start
		for end < len(actions) && podDelete(end) {
			end++
		}
		sort.Strings(lines[start:end])
		start = end
	}
	return lines
}

// catchUp plays the API server, the StatefulSet controller and the informers.
// For each StatefulSet: a UID; a new generation when its spec changed,
// observed at once; a
// ControllerRevision of its template, which becomes its update revision; its
// pods, running and ready, the missing ones made from the template on the
// update revision. Then the kubelets (kubelet), the caches filled from the
// API, and the pod informer's report of the pods that are gone. None of this
// is in the trace.
func (b *modeBench) catchUp() {
	b.t.Helper()
	ctx := context.Background()
	sets, err := b.kube.AppsV1().StatefulSets("ns").List(ctx, metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	for i := range sets.Items {
		ss := &sets.Items[i]
		spec, err := json.Marshal(ss.Spec)
		if err != nil {
			b.t.Fatal(err)
		}
		if b.specs[ss.Name] != string(spec) || ss.UID == "" {
			b.specs[ss.Name] = string(spec)
			ss.Generation++
			// the API server gives every object a UID; owner references
			// (IsControlledBy) compare it
			ss.UID = types.UID("uid-" + ss.Name)
			if ss, err = b.kube.AppsV1().StatefulSets("ns").Update(ctx, ss, metav1.UpdateOptions{}); err != nil {
				b.t.Fatal(err)
			}
		}
		revision := b.revision(ss)
		if ss.Status.ObservedGeneration != ss.Generation || ss.Status.UpdateRevision != revision {
			ss.Status.ObservedGeneration = ss.Generation
			ss.Status.UpdateRevision = revision
			if _, err = b.kube.AppsV1().StatefulSets("ns").UpdateStatus(ctx, ss, metav1.UpdateOptions{}); err != nil {
				b.t.Fatal(err)
			}
		}
		b.pods(ss, revision)
	}
	b.feed()
	b.kubelet()

	pods, err := b.kube.CoreV1().Pods("ns").List(ctx, metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	indexer := b.c.podInformer.GetIndexer()
	live := map[types.UID]bool{}
	for _, pod := range pods.Items {
		live[pod.UID] = true
	}
	for _, obj := range indexer.List() {
		if pod := obj.(*corev1.Pod); !live[pod.UID] {
			b.c.observePodDeletion(pod)
		}
	}
	if err := indexer.Replace(nil, ""); err != nil {
		b.t.Fatal(err)
	}
	for i := range pods.Items {
		if err := indexer.Add(&pods.Items[i]); err != nil {
			b.t.Fatal(err)
		}
	}
	b.kube.ClearActions()
	b.minio.ClearActions()
}

// kubelet plays the kubelets: a configuration check pod ends with the result
// the scenario gives; a pre-pull pod pulls its images and ends; a
// container whose image was changed in place is restarted on the new image
// (a new container ID).
func (b *modeBench) kubelet() {
	b.t.Helper()
	ctx := context.Background()
	pods, err := b.kube.CoreV1().Pods("ns").List(ctx, metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		changed := false
		if pod.Labels[configCheckLabel] != "" {
			if pod.Status.Phase == "" || pod.Status.Phase == corev1.PodPending {
				endConfigCheck(pod, b.checkExit, b.checkMessage)
				changed = true
			}
		} else if _, ok := pod.Labels[prePullLabel]; ok {
			if pod.Status.Phase != corev1.PodSucceeded {
				pod.Status.Phase = corev1.PodSucceeded
				pod.Status.ContainerStatuses = nil
				for _, c := range pod.Spec.Containers {
					pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
						Name: c.Name, Image: c.Image, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}},
					})
				}
				changed = true
			}
		} else {
			for j, c := range pod.Spec.Containers {
				if j < len(pod.Status.ContainerStatuses) && pod.Status.ContainerStatuses[j].Image != c.Image {
					b.serial++
					pod.Status.ContainerStatuses[j].Image = c.Image
					pod.Status.ContainerStatuses[j].ContainerID = fmt.Sprintf("containerd://%s-%d", c.Name, b.serial)
					changed = true
				}
			}
		}
		if changed {
			if _, err := b.kube.CoreV1().Pods("ns").UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
				b.t.Fatal(err)
			}
		}
	}
}

// revision makes sure the ControllerRevision of the StatefulSet's template
// exists, and returns its name.
func (b *modeBench) revision(ss *appsv1.StatefulSet) string {
	b.t.Helper()
	raw, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"template": ss.Spec.Template}})
	if err != nil {
		b.t.Fatal(err)
	}
	h := fnv.New32a()
	_, _ = h.Write(raw)
	name := fmt.Sprintf("%s-%08x", ss.Name, h.Sum32())
	revision := &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "ns", Labels: ss.Spec.Selector.MatchLabels,
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
		},
		Data: runtime.RawExtension{Raw: raw},
	}
	// numbered as the StatefulSet controller does: a new revision, or an
	// older one taken again, gets the highest number (recreatedTemplate
	// reads the newest)
	revisions, err := b.kube.AppsV1().ControllerRevisions("ns").List(context.Background(), metav1.ListOptions{
		LabelSelector: metav1.FormatLabelSelector(ss.Spec.Selector),
	})
	if err != nil {
		b.t.Fatal(err)
	}
	var newest int64
	var own *appsv1.ControllerRevision
	for i := range revisions.Items {
		newest = max(newest, revisions.Items[i].Revision)
		if revisions.Items[i].Name == name {
			own = &revisions.Items[i]
		}
	}
	switch {
	case own == nil:
		revision.Revision = newest + 1
		if _, err := b.kube.AppsV1().ControllerRevisions("ns").Create(context.Background(), revision, metav1.CreateOptions{}); err != nil {
			b.t.Fatal(err)
		}
	case own.Revision < newest:
		own.Revision = newest + 1
		if _, err := b.kube.AppsV1().ControllerRevisions("ns").Update(context.Background(), own, metav1.UpdateOptions{}); err != nil {
			b.t.Fatal(err)
		}
	}
	return name
}

// pods creates the missing pods of the StatefulSet.
func (b *modeBench) pods(ss *appsv1.StatefulSet, revision string) {
	b.t.Helper()
	ctx := context.Background()
	for i := int32(0); i < *ss.Spec.Replicas; i++ {
		name := fmt.Sprintf("%s-%d", ss.Name, i)
		if _, err := b.kube.CoreV1().Pods("ns").Get(ctx, name, metav1.GetOptions{}); err == nil {
			continue
		}
		b.serial++
		labels := map[string]string{appsv1.ControllerRevisionHashLabelKey: revision}
		for k, v := range ss.Spec.Template.Labels {
			labels[k] = v
		}
		var statuses []corev1.ContainerStatus
		for _, c := range ss.Spec.Template.Spec.Containers {
			statuses = append(statuses, corev1.ContainerStatus{
				Name: c.Name, Image: c.Image, Ready: true, ContainerID: fmt.Sprintf("containerd://%s-%d", c.Name, b.serial),
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}},
			})
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "ns", UID: types.UID(fmt.Sprintf("uid-%s-%d", name, b.serial)),
				Labels: labels, Annotations: ss.Spec.Template.Annotations, CreationTimestamp: metav1.Now(),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
			},
			Spec: *ss.Spec.Template.Spec.DeepCopy(),
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
				ContainerStatuses: statuses,
			},
		}
		pod.Spec.NodeName = fmt.Sprintf("node-%d", i)
		if _, err := b.kube.CoreV1().Pods("ns").Create(ctx, pod, metav1.CreateOptions{}); err != nil {
			b.t.Fatal(err)
		}
	}
}

func resultLine(result Result, err error) string {
	line := "ok"
	if result.RequeueAfter > 0 {
		line = "requeue after " + result.RequeueAfter.String()
	} else if result.Requeue {
		line = "requeue"
	}
	if err != nil {
		line += ", error: " + err.Error()
	}
	return line
}

func actionLine(a k8stesting.Action) string {
	line := a.GetVerb() + " " + a.GetResource().Resource
	if sub := a.GetSubresource(); sub != "" {
		line += "/" + sub
	}
	name := func(obj runtime.Object) string {
		m, err := meta.Accessor(obj)
		if err != nil {
			return "?"
		}
		return m.GetName() + m.GetGenerateName()
	}
	switch a := a.(type) {
	case k8stesting.GetActionImpl:
		line += " " + a.GetName()
	case k8stesting.DeleteActionImpl:
		line += " " + a.GetName()
	case k8stesting.PatchActionImpl:
		line += " " + a.GetName()
	case k8stesting.CreateActionImpl:
		line += " " + name(a.GetObject())
		if len(a.CreateOptions.DryRun) > 0 {
			line += " (dry run)"
		}
	case k8stesting.UpdateActionImpl:
		line += " " + name(a.GetObject())
		if len(a.UpdateOptions.DryRun) > 0 {
			line += " (dry run)"
		}
	case k8stesting.ListActionImpl:
		if s := a.GetListRestrictions().Labels.String(); s != "" {
			line += " " + s
		}
	case k8stesting.DeleteCollectionActionImpl:
		if s := a.GetListRestrictions().Labels.String(); s != "" {
			line += " " + s
		}
	}
	return line
}

// state writes what the syncs left: the tenant status and each StatefulSet.
func (b *modeBench) state(trace *strings.Builder) {
	b.t.Helper()
	tenant := b.tenant()
	s := tenant.Status
	fmt.Fprintf(trace, "== state: %q, replicas %d, waiting on ready %v\n", s.CurrentState, s.AvailableReplicas, s.WaitingOnReady != nil)
	for _, p := range s.Pools {
		fmt.Fprintf(trace, "   pool %s %s\n", p.SSName, p.State)
	}
	if r := s.Restart; r != nil {
		fmt.Fprintf(trace, "   restart %s class %s target %s\n", r.Phase, r.Class, r.Target)
	}
	if cfg := s.Configuration; cfg != nil {
		fmt.Fprintf(trace, "   configuration applied %s pending %q\n", cfg.Applied, cfg.Pending)
	}
	sets, err := b.kube.AppsV1().StatefulSets("ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	sort.Slice(sets.Items, func(i, j int) bool { return sets.Items[i].Name < sets.Items[j].Name })
	for _, ss := range sets.Items {
		var images []string
		for _, c := range ss.Spec.Template.Spec.Containers {
			images = append(images, c.Name+"="+c.Image)
		}
		fmt.Fprintf(trace, "   statefulset %s generation %d replicas %d %s %s target %q\n", ss.Name,
			ss.Generation, *ss.Spec.Replicas, ss.Spec.UpdateStrategy.Type, strings.Join(images, ","),
			ss.Annotations[miniov2.RestartTargetAnnotation])
	}
	pods, err := b.kube.CoreV1().Pods("ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Name < pods.Items[j].Name })
	for _, pod := range pods.Items {
		var images []string
		for _, c := range pod.Spec.Containers {
			images = append(images, c.Name+"="+c.Image)
		}
		fmt.Fprintf(trace, "   pod %s %s %s\n", pod.Name, pod.Labels[appsv1.ControllerRevisionHashLabelKey], strings.Join(images, ","))
	}
}

func TestSyncModes(t *testing.T) {
	image := func(t *miniov2.Tenant) { t.Spec.Image = "minio:v2" }
	addPool := func(t *miniov2.Tenant) {
		added := t.Spec.Pools[0].DeepCopy()
		added.Name = "pool-1"
		t.Spec.Pools = append(t.Spec.Pools, *added)
	}
	environment := func(t *miniov2.Tenant) {
		t.Spec.Env = append(t.Spec.Env, corev1.EnvVar{Name: "MINIO_BROWSER", Value: "off"})
	}
	// a new podManagementPolicy re-creates the StatefulSet (fork note 20)
	policyAndImage := func(t *miniov2.Tenant) {
		if t.Spec.PodManagementPolicy == appsv1.OrderedReadyPodManagement {
			t.Spec.PodManagementPolicy = appsv1.ParallelPodManagement
		} else {
			t.Spec.PodManagementPolicy = appsv1.OrderedReadyPodManagement
		}
		image(t)
	}
	// what a configuration check pod ends with (fork note 54); the zero value
	// is a valid configuration
	type check struct {
		exit    int32
		message string
	}
	scenarios := []struct {
		name      string
		minioDown bool
		change    func(*miniov2.Tenant)
		check     check
	}{
		{"new tenant", false, nil, check{}},
		{"image change", false, image, check{}},
		{"image change minio unhealthy", true, image, check{}},
		{"environment change", false, environment, check{}},
		{"environment change refused by the check", false, environment, check{
			2,
			"Loading the configuration\n" + `{"check":"config","result":"invalid","findings":[{"subsystem":"storage_class","keys":["MINIO_STORAGE_CLASS_STANDARD"],"effect":"fatal"}]}`,
		}},
		{"environment change with an image without the check", false, environment, check{
			1,
			"Incorrect Usage: flag provided but not defined: -check-config",
		}},
		{"environment change when the check fails to run", false, environment, check{
			1,
			"Unable to parse MINIO_DOMAIN: Unknown value `hunter2-SECRET`",
		}},
		{"resources change", false, func(t *miniov2.Tenant) {
			t.Spec.Pools[0].Resources = corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
			}
		}, check{}},
		{"pool added", false, addPool, check{}},
		{"pool added minio unhealthy", true, addPool, check{}},
		{"pool added with a new image", false, func(t *miniov2.Tenant) {
			addPool(t)
			image(t)
		}, check{}},
		// fork note 61: the re-created StatefulSet keeps the pods' template
		// until the pre-pull and the check
		{"policy and image change", false, policyAndImage, check{}},
		{"policy and image change refused by the check", false, policyAndImage, check{
			2,
			"Loading the configuration\n" + `{"check":"config","result":"invalid","findings":[{"subsystem":"storage_class","keys":["MINIO_STORAGE_CLASS_STANDARD"],"effect":"fatal"}]}`,
		}},
		// fork note 73: a tenant the StatefulSet restart mode of an older
		// Operator ran; the annotation no longer has an effect
		{"statefulset annotation from an older Operator", false, func(t *miniov2.Tenant) {
			t.Annotations = map[string]string{miniov2.RestartsAnnotation: miniov2.RestartsStatefulSet}
		}, check{}},
		// fork note 81: the same tenant as the older Operator really leaves
		// it, with the older Operator's sidecar in its pods
		{"statefulset annotation from an older Operator with its sidecar", false, func(t *miniov2.Tenant) {
			t.Annotations = map[string]string{miniov2.RestartsAnnotation: miniov2.RestartsStatefulSet}
		}, check{}},
	}
	// what the cluster looks like with the Tenant's change: an older Operator
	// left the pool StatefulSets of a tenant with the annotation on
	// RollingUpdate and without a restart target
	cluster := map[string]func(*modeBench){
		"statefulset annotation from an older Operator": func(b *modeBench) {
			b.t.Helper()
			ctx := context.Background()
			list, err := b.kube.AppsV1().StatefulSets("ns").List(ctx, metav1.ListOptions{})
			if err != nil {
				b.t.Fatal(err)
			}
			for i := range list.Items {
				ss := &list.Items[i]
				ss.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType}
				delete(ss.Annotations, miniov2.RestartTargetAnnotation)
				if _, err := b.kube.AppsV1().StatefulSets("ns").Update(ctx, ss, metav1.UpdateOptions{}); err != nil {
					b.t.Fatal(err)
				}
			}
			b.catchUp()
		},
		"statefulset annotation from an older Operator with its sidecar": func(b *modeBench) {
			b.t.Helper()
			b.olderOperatorLeft("sidecar:v0")
		},
	}
	const mode = "operator"
	{
		for _, sc := range scenarios {
			name := mode + "-" + strings.ReplaceAll(sc.name, " ", "-")
			t.Run(name, func(t *testing.T) {
				b := newModeBench(t, !sc.minioDown)
				b.checkExit, b.checkMessage = sc.check.exit, sc.check.message
				var trace strings.Builder
				fmt.Fprintf(&trace, "# %s, restarts by %s\n", sc.name, mode)
				b.syncs(&trace, 4)
				if sc.change != nil {
					b.change(sc.change)
					if older := cluster[sc.name]; older != nil {
						older(b)
					}
					fmt.Fprintf(&trace, "# the Tenant changed\n")
					changed := trace.Len()
					b.syncs(&trace, 6)
					if sc.name == "statefulset annotation from an older Operator with its sidecar" {
						olderOperatorChecks(t, trace.String()[changed:])
					}
				}
				golden := filepath.Join("testdata", "sync-modes", name+".golden")
				if *updateSyncGolden {
					if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(golden, []byte(trace.String()), 0o644); err != nil {
						t.Fatal(err)
					}
					return
				}
				want, err := os.ReadFile(golden)
				if err != nil {
					t.Fatalf("%v (run with -update-sync-golden to write it)", err)
				}
				if got := trace.String(); got != string(want) {
					t.Errorf("the sync differs from %s:\n%s", golden, lineDiff(string(want), got))
				}
			})
		}
	}
}

// lineDiff shows the first line where two traces part.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return fmt.Sprintf("line %d\n  want: %s\n  got:  %s", i+1, wl, gl)
		}
	}
	return "(same lines)"
}

// olderOperatorLeft makes the cluster what an Operator up to
// v7.1.1-aursu.17 leaves for a tenant in its StatefulSet restart mode: the
// pool StatefulSets on RollingUpdate without a restart target, their template
// with that Operator's sidecar image, every pod running that template, and no
// restart in the tenant's status (fork note 81).
func (b *modeBench) olderOperatorLeft(sidecarImage string) {
	b.t.Helper()
	ctx := context.Background()
	list, err := b.kube.AppsV1().StatefulSets("ns").List(ctx, metav1.ListOptions{})
	if err != nil {
		b.t.Fatal(err)
	}
	for i := range list.Items {
		ss := &list.Items[i]
		ss.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType}
		delete(ss.Annotations, miniov2.RestartTargetAnnotation)
		for j := range ss.Spec.Template.Spec.Containers {
			if ss.Spec.Template.Spec.Containers[j].Name == "sidecar" {
				ss.Spec.Template.Spec.Containers[j].Image = sidecarImage
			}
		}
		for j := range ss.Spec.Template.Spec.InitContainers {
			if ss.Spec.Template.Spec.InitContainers[j].Name == "validate-arguments" {
				ss.Spec.Template.Spec.InitContainers[j].Image = sidecarImage
			}
		}
		if _, err := b.kube.AppsV1().StatefulSets("ns").Update(ctx, ss, metav1.UpdateOptions{}); err != nil {
			b.t.Fatal(err)
		}
		// the older Operator's StatefulSet controller rolled every pod to
		// that template
		pods, err := b.kube.CoreV1().Pods("ns").List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(ss.Spec.Selector)})
		if err != nil {
			b.t.Fatal(err)
		}
		for _, pod := range pods.Items {
			if err := b.kube.CoreV1().Pods("ns").Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil {
				b.t.Fatal(err)
			}
		}
	}
	tenant := b.tenant()
	tenant.Status.Restart = nil
	if _, err := b.minio.MinioV2().Tenants("ns").UpdateStatus(ctx, tenant, metav1.UpdateOptions{}); err != nil {
		b.t.Fatal(err)
	}
	b.catchUp()
}

// olderOperatorChecks states what the golden trace of a tenant an older
// Operator left must show, so that a rewritten golden cannot drop it: one
// write of the pool's StatefulSet (template and OnDelete together), no server
// pod deleted, the new sidecar patched into each of the four pods.
func olderOperatorChecks(t *testing.T, trace string) {
	t.Helper()
	if n := strings.Count(trace, "kube  update statefulsets t1-pool-0\n"); n != 1 {
		t.Errorf("the StatefulSet was written %d times, want 1", n)
	}
	if strings.Contains(trace, "kube  delete pods t1-pool-0-") {
		t.Errorf("a server pod was deleted")
	}
	if n := strings.Count(trace, "event Normal RestartSidecarPatched"); n != 4 {
		t.Errorf("%d sidecars patched, want 4", n)
	}
	if !strings.Contains(trace, "statefulset t1-pool-0 generation 3 replicas 4 OnDelete") {
		t.Errorf("the StatefulSet is not on OnDelete at the end")
	}
}
