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
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	miniofake "github.com/minio/operator/pkg/client/clientset/versioned/fake"
	listers "github.com/minio/operator/pkg/client/listers/minio.min.io/v2"
	"github.com/minio/operator/pkg/configuration"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	appslisters "k8s.io/client-go/listers/apps/v1"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	queue "k8s.io/client-go/util/workqueue"
)

// configTenant is a tenant with a configuration Secret and one env variable
// from another Secret.
func configTenant() *miniov2.Tenant {
	tenant := &miniov2.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "uid-t1"},
		Spec: miniov2.TenantSpec{
			Image:         "minio:v1",
			Configuration: &corev1.LocalObjectReference{Name: "t1-env-configuration"},
			Env: []corev1.EnvVar{{
				Name: "MINIO_IDENTITY_OPENID_CLIENT_SECRET",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "oidc"}, Key: "secret",
				}},
			}},
			Pools: []miniov2.Pool{{Name: "pool-0", Servers: 4, VolumesPerServer: 2}},
		},
	}
	tenant.EnsureDefaults()
	return tenant
}

func secret(name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func configEnv(password string) string {
	env := "export MINIO_ROOT_USER=\"minio\"\n"
	if password != "" {
		env += "export MINIO_ROOT_PASSWORD=\"" + password + "\"\n"
	}
	return env
}

func newPodIndexer() cache.SharedIndexInformer {
	return cache.NewSharedIndexInformer(&cache.ListWatch{}, &corev1.Pod{}, 0,
		cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
}

func configController(kube *fake.Clientset, tenant *miniov2.Tenant) (*Controller, *record.FakeRecorder) {
	recorder := record.NewFakeRecorder(100)
	return &Controller{
		kubeClientSet:  kube,
		minioClientSet: miniofake.NewSimpleClientset(tenant.DeepCopy()),
		recorder:       recorder,
		podInformer:    newPodIndexer(),
	}, recorder
}

func drain(recorder *record.FakeRecorder) []string {
	var events []string
	for {
		select {
		case e := <-recorder.Events:
			events = append(events, e)
		default:
			return events
		}
	}
}

func hasEvent(events []string, reason string) bool {
	for _, e := range events {
		if strings.Contains(e, " "+reason+" ") {
			return true
		}
	}
	return false
}

// syncAt runs syncConfiguration for the tenant as the base spec, with the
// status of the last sync and the annotations given. The fake clientset
// does not keep the spec apart from the status, so the spec is not taken
// back from it.
func syncAt(t *testing.T, c *Controller, base *miniov2.Tenant, status *miniov2.ConfigurationStatus, annotations map[string]string) (*tenantConfiguration, *miniov2.ConfigurationStatus, error) {
	t.Helper()
	tenant := base.DeepCopy()
	tenant.Status.Configuration = status.DeepCopy()
	tenant.Annotations = annotations
	cfg, err := c.syncConfiguration(context.Background(), tenant)
	return cfg, tenant.Status.Configuration, err
}

// A change of the Tenant applies at once; a change of a Secret waits for
// confirmation by its hash (fork note 27).
func TestSyncConfiguration(t *testing.T) {
	ctx := context.Background()
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, recorder := configController(kube, base)

	// first render: no configuration applied yet
	cfg, status, err := syncAt(t, c, base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status == nil || status.Applied == "" || status.Pending != "" {
		t.Fatalf("status %+v, want applied and nothing pending", status)
	}
	first := status.Applied
	if cfg.secret != configuration.RenderedSecretName(base, first) {
		t.Errorf("secret %q, want %q", cfg.secret, configuration.RenderedSecretName(base, first))
	}
	if _, ok := cfg.seeded["MINIO_ROOT_PASSWORD"]; !ok {
		t.Errorf("seeded %v: the configuration Secret's variables are missing", cfg.seeded)
	}
	rendered, err := kube.CoreV1().Secrets("ns").Get(ctx, cfg.secret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rendered.Immutable == nil || !*rendered.Immutable || !metav1.IsControlledBy(rendered, base) {
		t.Errorf("rendered Secret not immutable or not owned by the tenant: %+v", rendered.ObjectMeta)
	}
	if !strings.Contains(string(rendered.Data["config.env"]), "MINIO_IDENTITY_OPENID_CLIENT_SECRET=\"s1\"") {
		t.Errorf("config.env %q: the env value from the Secret is missing", rendered.Data["config.env"])
	}
	if !hasEvent(drain(recorder), "ConfigurationRendered") {
		t.Error("no ConfigurationRendered event")
	}

	// a rotation of the referenced Secret waits
	if _, err := kube.CoreV1().Secrets("ns").Update(ctx, secret("oidc", map[string]string{"secret": "s2"}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg, status, err = syncAt(t, c, base, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != first || cfg.secret != configuration.RenderedSecretName(base, first) {
		t.Errorf("applied %s (%s), want %s held", status.Applied, cfg.secret, first)
	}
	if status.Pending == "" || status.Pending == first || status.PendingSince == nil {
		t.Fatalf("status %+v, want a pending hash and since", status)
	}
	pending, since := status.Pending, status.PendingSince
	if !hasEvent(drain(recorder), "ConfigurationPending") {
		t.Error("no ConfigurationPending event")
	}

	// the next sync keeps the time and sends no new event
	_, status, err = syncAt(t, c, base, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Pending != pending || !status.PendingSince.Equal(since) {
		t.Errorf("status %+v, want pending %s since %v", status, pending, since)
	}
	if events := drain(recorder); len(events) != 0 {
		t.Errorf("events %v, want none", events)
	}

	// a Tenant change applies at once, with the rotation still held
	changed := base.DeepCopy()
	changed.Spec.Env = append(changed.Spec.Env, corev1.EnvVar{Name: "MINIO_BROWSER", Value: "off"})
	cfg, status, err = syncAt(t, c, changed, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied == first || status.Pending == "" {
		t.Fatalf("status %+v, want a new applied hash and the rotation pending", status)
	}
	held, err := kube.CoreV1().Secrets("ns").Get(ctx, cfg.secret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if body := string(held.Data["config.env"]); !strings.Contains(body, "MINIO_BROWSER=\"off\"") || !strings.Contains(body, "CLIENT_SECRET=\"s1\"") {
		t.Errorf("config.env %q, want the Tenant change with the old Secret value", body)
	}

	// a confirmation of another hash applies nothing
	_, status, err = syncAt(t, c, base, &miniov2.ConfigurationStatus{Applied: first, Pending: pending, PendingSince: since},
		map[string]string{miniov2.ApplyConfigurationAnnotation: "0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != first || status.Pending != pending {
		t.Errorf("status %+v, want %s held and %s pending", status, first, pending)
	}

	// the confirmation of the pending hash applies it
	cfg, status, err = syncAt(t, c, base, status, map[string]string{miniov2.ApplyConfigurationAnnotation: pending})
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != pending || status.Pending != "" || status.PendingSince != nil || cfg.secret != configuration.RenderedSecretName(base, pending) {
		t.Errorf("status %+v (%s), want %s applied, nothing pending", status, cfg.secret, pending)
	}

	// a Secret change that leaves the root password out is reported, the
	// applied configuration stays
	if _, err := kube.CoreV1().Secrets("ns").Update(ctx, secret("t1-env-configuration", map[string]string{"config.env": configEnv("")}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	drain(recorder)
	_, status, err = syncAt(t, c, base, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != pending || status.Pending != "" || !strings.Contains(status.Message, "root") {
		t.Errorf("status %+v, want %s applied and a message", status, pending)
	}
	if !hasEvent(drain(recorder), "ConfigurationInvalid") {
		t.Error("no ConfigurationInvalid event")
	}
}

// The Tenant's spec changed while the sync ran: the status write ends the
// sync instead of taking the new spec into it. A change of the status or the
// metadata only is retried.
func TestSetConfigurationStatusTenantChanged(t *testing.T) {
	for _, tt := range []struct {
		name       string
		generation int64
		wantErr    error
	}{
		{"spec changed", 2, errTenantChanged},
		{"status changed only", 1, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tenant := configTenant()
			tenant.Generation = 1
			latest := tenant.DeepCopy()
			latest.Generation = tt.generation
			client := miniofake.NewSimpleClientset(latest)
			conflicts := 0
			client.PrependReactor("update", "tenants", func(k8stesting.Action) (bool, runtime.Object, error) {
				if conflicts == 0 {
					conflicts++
					return true, nil, k8serrors.NewConflict(schema.GroupResource{Resource: "tenants"}, "t1", errors.New("changed"))
				}
				return false, nil, nil
			})
			c := &Controller{minioClientSet: client}
			_, err := c.setConfigurationStatus(context.Background(), tenant, &miniov2.ConfigurationStatus{Applied: "0123456789abcdef"})
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Errorf("error %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// A change of the sources that leaves config.env as it is still reaches the
// snapshot the next decision holds (fork note 30): the rendered Secret keeps
// the sources of its first render, the sources Secret those of the latest
// decision.
func TestSyncConfigurationSourcesKept(t *testing.T) {
	ctx := context.Background()
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, _ := configController(kube, base)
	_, status, err := syncAt(t, c, base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied := status.Applied

	// an optional reference to a Secret that does not exist yet: config.env
	// is the same, so is the hash
	optional := true
	withOptional := base.DeepCopy()
	withOptional.Spec.Env = append(withOptional.Spec.Env, corev1.EnvVar{
		Name: "MINIO_OPTIONAL",
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "opt"}, Key: "key", Optional: &optional,
		}},
	})
	_, status, err = syncAt(t, c, withOptional, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != applied || status.Pending != "" {
		t.Fatalf("status %+v, want %s and nothing pending", status, applied)
	}
	// the Secret created later is a change of a Secret: it waits
	if _, err := kube.CoreV1().Secrets("ns").Create(ctx, secret("opt", map[string]string{"key": "v"}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, status, err = syncAt(t, c, withOptional, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != applied || status.Pending == "" {
		t.Errorf("status %+v, want %s held and the new value pending", status, applied)
	}
}

// Another configuration Secret with the same content: the next change in it
// waits for confirmation like any other.
func TestSyncConfigurationSecretRenamed(t *testing.T) {
	ctx := context.Background()
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("t1-env-2", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, _ := configController(kube, base)
	_, status, err := syncAt(t, c, base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied := status.Applied
	renamed := base.DeepCopy()
	renamed.Spec.Configuration = &corev1.LocalObjectReference{Name: "t1-env-2"}
	_, status, err = syncAt(t, c, renamed, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != applied || status.Pending != "" {
		t.Fatalf("status %+v, want %s: the same content", status, applied)
	}
	if _, err := kube.CoreV1().Secrets("ns").Update(ctx, secret("t1-env-2", map[string]string{"config.env": configEnv("p2")}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, status, err = syncAt(t, c, renamed, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != applied || status.Pending == "" {
		t.Errorf("status %+v, want the rotation pending", status)
	}
}

// An empty root password in a Secret change is reported, not pending: it
// could be confirmed, and MinIO would not start with it.
func TestSyncConfigurationEmptyRootPassword(t *testing.T) {
	ctx := context.Background()
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, _ := configController(kube, base)
	_, status, err := syncAt(t, c, base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	empty := "export MINIO_ROOT_USER=\"minio\"\nexport MINIO_ROOT_PASSWORD=\"\"\n"
	if _, err := kube.CoreV1().Secrets("ns").Update(ctx, secret("t1-env-configuration", map[string]string{"config.env": empty}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, status, err = syncAt(t, c, base, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Pending != "" || !strings.Contains(status.Message, "root") {
		t.Errorf("status %+v, want no pending hash and the reason", status)
	}

	// a new tenant whose password is empty renders nothing
	kube = fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": empty}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, _ = configController(kube, base)
	if _, _, err := syncAt(t, c, base, nil, nil); !errors.Is(err, errConfigurationNotRendered) {
		t.Errorf("error %v, want errConfigurationNotRendered", err)
	}
}

// No configuration at all: nothing is written, the reason is in the status.
func TestSyncConfigurationNotRendered(t *testing.T) {
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, recorder := configController(kube, base)
	_, status, err := syncAt(t, c, base, nil, nil)
	if !errors.Is(err, errConfigurationNotRendered) {
		t.Fatalf("error %v, want errConfigurationNotRendered", err)
	}
	if status == nil || status.Applied != "" || status.Message == "" {
		t.Errorf("status %+v, want only a message", status)
	}
	if !hasEvent(drain(recorder), "ConfigurationInvalid") {
		t.Error("no ConfigurationInvalid event")
	}
	list, err := kube.CoreV1().Secrets("ns").List(context.Background(), metav1.ListOptions{LabelSelector: miniov2.RenderedConfigurationLabel})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Errorf("%d rendered Secrets, want none", len(list.Items))
	}

	// so is a tenant whose configuration Secret does not exist
	kube = fake.NewSimpleClientset()
	c, _ = configController(kube, base)
	_, status, err = syncAt(t, c, base, nil, nil)
	if !errors.Is(err, errConfigurationNotRendered) || status == nil || !strings.Contains(status.Message, "t1-env-configuration") {
		t.Errorf("error %v, status %+v: want errConfigurationNotRendered and the Secret named", err, status)
	}
}

// The configuration Secret of a running tenant is deleted: the applied
// configuration stays in the pod templates, the status says what is missing,
// and the Secret coming back clears it.
func TestSyncConfigurationSecretDeleted(t *testing.T) {
	ctx := context.Background()
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, recorder := configController(kube, base)
	first, status, err := syncAt(t, c, base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	applied := status.Applied

	if err := kube.CoreV1().Secrets("ns").Delete(ctx, "t1-env-configuration", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	drain(recorder)
	cfg, status, err := syncAt(t, c, base, status, nil)
	if err != nil {
		t.Fatalf("the sync stopped: %v", err)
	}
	if cfg.secret != first.secret || status.Applied != applied || status.Pending != "" || !strings.Contains(status.Message, "t1-env-configuration") {
		t.Errorf("secret %s, status %+v: want %s held and the Secret named", cfg.secret, status, applied)
	}
	if _, ok := cfg.seeded["MINIO_ROOT_PASSWORD"]; !ok {
		t.Errorf("seeded %v: the held configuration Secret's variables are missing", cfg.seeded)
	}
	if !hasEvent(drain(recorder), "ConfigurationInvalid") {
		t.Error("no ConfigurationInvalid event")
	}

	if _, err := kube.CoreV1().Secrets("ns").Create(ctx, secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, status, err = syncAt(t, c, base, status, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied != applied || status.Pending != "" || status.Message != "" {
		t.Errorf("status %+v, want %s applied and nothing else", status, applied)
	}
}

// The applied configuration's Secret is gone: render from the Secrets as
// they are, and say so.
func TestSyncConfigurationLost(t *testing.T) {
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, recorder := configController(kube, base)
	_, status, err := syncAt(t, c, base, &miniov2.ConfigurationStatus{Applied: "0123456789abcdef"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status.Applied == "0123456789abcdef" || status.Pending != "" {
		t.Errorf("status %+v, want a new applied hash", status)
	}
	if !hasEvent(drain(recorder), "ConfigurationLost") {
		t.Error("no ConfigurationLost event")
	}
}

func renderedSecret(tenant *miniov2.Tenant, hash, password string) *corev1.Secret {
	s := secret(configuration.RenderedSecretName(tenant, hash), map[string]string{"config.env": configEnv(password)})
	s.Labels = map[string]string{miniov2.TenantLabel: tenant.Name, miniov2.RenderedConfigurationLabel: hash}
	s.OwnerReferences = tenant.OwnerRef()
	return s
}

func configPod(name, tenant, configSecret string, deleting bool) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: map[string]string{miniov2.TenantLabel: tenant}},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{{
			Name: "configuration",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
				{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: configSecret}}},
			}}},
		}}},
	}
	if deleting {
		now := metav1.Now()
		pod.DeletionTimestamp = &now
	}
	return pod
}

// The Operator uses the root credentials the running servers have: the
// rendered configuration most pods run, else the applied one, else the
// tenant's Secrets (fork note 27).
func TestGetTenantCredentials(t *testing.T) {
	tenant := configTenant()
	running := renderedSecret(tenant, "aaaaaaaaaaaaaaaa", "running")
	applied := renderedSecret(tenant, "bbbbbbbbbbbbbbbb", "applied")
	for _, tt := range []struct {
		name    string
		pods    []*corev1.Pod
		applied string
		want    string
	}{
		{"pods run a rendered configuration", []*corev1.Pod{
			configPod("t1-pool-0-0", "t1", running.Name, false),
			configPod("t1-pool-0-1", "t1", running.Name, false),
			configPod("t1-pool-0-2", "t1", applied.Name, false),
			configPod("t1-pool-0-3", "t1", applied.Name, true),
			configPod("t2-pool-0-0", "t2", applied.Name, false),
		}, "bbbbbbbbbbbbbbbb", "running"},
		{"a tie goes to the applied one", []*corev1.Pod{
			configPod("t1-pool-0-0", "t1", running.Name, false),
			configPod("t1-pool-0-1", "t1", applied.Name, false),
		}, "bbbbbbbbbbbbbbbb", "applied"},
		{"no pods: the applied one", nil, "bbbbbbbbbbbbbbbb", "applied"},
		{"pods of an earlier Operator, nothing applied: the Secrets", []*corev1.Pod{
			configPod("t1-pool-0-0", "t1", "t1-env-configuration", false),
		}, "", "source"},
		{"the applied Secret is gone: the Secrets", nil, "cccccccccccccccc", "source"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kube := fake.NewSimpleClientset(running, applied,
				secret("t1-env-configuration", map[string]string{"config.env": configEnv("source")}))
			c, _ := configController(kube, tenant)
			for _, pod := range tt.pods {
				if err := c.podInformer.GetIndexer().Add(pod); err != nil {
					t.Fatal(err)
				}
			}
			tn := tenant.DeepCopy()
			if tt.applied != "" {
				tn.Status.Configuration = &miniov2.ConfigurationStatus{Applied: tt.applied}
			}
			creds, err := c.getTenantCredentials(context.Background(), tn)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(creds["secretkey"]); got != tt.want {
				t.Errorf("root password %q, want %q", got, tt.want)
			}
		})
	}
}

// revisionOf returns a ControllerRevision of ss whose template mounts the
// Secret configSecret, as the StatefulSet controller stores it.
func revisionOf(t *testing.T, ss *appsv1.StatefulSet, name, configSecret string) *appsv1.ControllerRevision {
	t.Helper()
	template := corev1.PodTemplateSpec{Spec: configPod("", "t1", configSecret, false).Spec}
	raw, err := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"template": template}})
	if err != nil {
		t.Fatal(err)
	}
	return &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "ns", Labels: map[string]string{miniov2.TenantLabel: "t1"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(ss, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
		},
		Data: runtime.RawExtension{Raw: raw},
	}
}

// Unused rendered Secrets are deleted; one the templates, the update
// revision or a pod still uses stays, and so does one the tenant does not
// own. The current revision counts only under RollingUpdate.
func TestGCRenderedConfigurations(t *testing.T) {
	for _, tc := range []struct {
		strategy appsv1.StatefulSetUpdateStrategyType
		cached   bool
	}{
		{appsv1.RollingUpdateStatefulSetStrategyType, false},
		{appsv1.OnDeleteStatefulSetStrategyType, false},
		{appsv1.OnDeleteStatefulSetStrategyType, true},
	} {
		strategy := tc.strategy
		name := string(strategy)
		if tc.cached {
			name += " from the Secret cache"
		}
		t.Run(name, func(t *testing.T) {
			tenant := configTenant()
			applied := renderedSecret(tenant, "aaaaaaaaaaaaaaaa", "p")
			podUses := renderedSecret(tenant, "bbbbbbbbbbbbbbbb", "p")
			templateUses := renderedSecret(tenant, "cccccccccccccccc", "p")
			currentUses := renderedSecret(tenant, "dddddddddddddddd", "p")
			updateUses := renderedSecret(tenant, "1111111111111111", "p")
			unused := renderedSecret(tenant, "eeeeeeeeeeeeeeee", "p")
			notOwned := renderedSecret(tenant, "ffffffffffffffff", "p")
			notOwned.OwnerReferences = nil
			user := secret("t1-env-configuration", map[string]string{"config.env": configEnv("p")})

			ss := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "t1-pool-0", Namespace: "ns", UID: "uid-ss"},
				Spec: appsv1.StatefulSetSpec{
					Selector:       &metav1.LabelSelector{MatchLabels: map[string]string{miniov2.TenantLabel: "t1"}},
					Template:       corev1.PodTemplateSpec{Spec: configPod("", "t1", templateUses.Name, false).Spec},
					UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: strategy},
				},
				Status: appsv1.StatefulSetStatus{CurrentRevision: "t1-pool-0-1", UpdateRevision: "t1-pool-0-2"},
			}
			kube := fake.NewSimpleClientset(applied, podUses, templateUses, currentUses, updateUses, unused, notOwned, user,
				revisionOf(t, ss, "t1-pool-0-1", currentUses.Name), revisionOf(t, ss, "t1-pool-0-2", updateUses.Name))
			c, _ := configController(kube, tenant)
			if err := c.podInformer.GetIndexer().Add(configPod("t1-pool-0-0", "t1", podUses.Name, true)); err != nil {
				t.Fatal(err)
			}
			ssIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
			if err := ssIndexer.Add(ss); err != nil {
				t.Fatal(err)
			}
			c.statefulSetLister = appslisters.NewStatefulSetLister(ssIndexer)
			if tc.cached {
				c.tenantSecrets = secretCache(t, applied, podUses, templateUses, currentUses, updateUses, unused, notOwned, user)
			}
			kube.ClearActions()

			if err := c.gcRenderedConfigurations(context.Background(), tenant, applied.Name); err != nil {
				t.Fatal(err)
			}
			if tc.cached && hasAction(kube, "list", "secrets") {
				t.Error("the Secrets were listed from the API, not from the cache (fork note 44)")
			}
			kept := []*corev1.Secret{applied, podUses, templateUses, updateUses, notOwned, user}
			deleted := []*corev1.Secret{unused}
			if strategy == appsv1.OnDeleteStatefulSetStrategyType {
				deleted = append(deleted, currentUses)
			} else {
				kept = append(kept, currentUses)
			}
			for _, s := range kept {
				if _, err := kube.CoreV1().Secrets("ns").Get(context.Background(), s.Name, metav1.GetOptions{}); err != nil {
					t.Errorf("%s: %v, want kept", s.Name, err)
				}
			}
			for _, s := range deleted {
				if _, err := kube.CoreV1().Secrets("ns").Get(context.Background(), s.Name, metav1.GetOptions{}); !k8serrors.IsNotFound(err) {
					t.Errorf("%s: %v, want deleted", s.Name, err)
				}
			}
		})
	}
}

// addAfterQueue records AddAfter.
type addAfterQueue struct {
	queue.RateLimitingInterface
	added map[string]time.Duration
}

func (q *addAfterQueue) AddAfter(item interface{}, d time.Duration) {
	q.added[item.(string)] = d
}

// A change of a Secret syncs, after the settle time, the tenants that
// render from it, and no other.
func TestHandleTenantSecret(t *testing.T) {
	t1 := configTenant()
	t2 := configTenant()
	t2.Name = "t2"
	t2.Spec.Configuration = &corev1.LocalObjectReference{Name: "t2-env-configuration"}
	t2.Spec.Env = nil
	other := configTenant()
	other.Namespace = "other"
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, tn := range []*miniov2.Tenant{t1, t2, other} {
		if err := indexer.Add(tn); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name   string
		secret *metav1.PartialObjectMetadata
		want   []string
	}{
		{"configuration Secret", partial("ns", "t2-env-configuration", nil), []string{"ns/t2"}},
		{"env reference", partial("ns", "oidc", nil), []string{"ns/t1"}},
		{"unrelated", partial("ns", "something", nil), nil},
		{"rendered by the Operator", partial("ns", "oidc", map[string]string{miniov2.RenderedConfigurationLabel: "x"}), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := &addAfterQueue{added: map[string]time.Duration{}}
			c := &Controller{tenantLister: listers.NewTenantLister(indexer), workqueue: q}
			c.handleTenantSecret(tt.secret)
			if len(q.added) != len(tt.want) {
				t.Fatalf("enqueued %v, want %v", q.added, tt.want)
			}
			for _, key := range tt.want {
				if d, ok := q.added[key]; !ok || d != configurationSettle {
					t.Errorf("%s enqueued after %v (%v), want %v", key, d, ok, configurationSettle)
				}
			}
		})
	}
}

func partial(namespace, name string, labels map[string]string) *metav1.PartialObjectMetadata {
	return &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels}}
}

// The credentials of a rendered Secret are read from the API once: the
// Secret is immutable and named after its content (fork note 46).
func TestRenderedCredentialsCached(t *testing.T) {
	tenant := configTenant()
	rendered := renderedSecret(tenant, "aaaaaaaaaaaaaaaa", "p1")
	kube := fake.NewSimpleClientset(rendered)
	c, _ := configController(kube, tenant)
	c.renderedCredentials = &credentialsCache{}
	tenant.Status.Configuration = &miniov2.ConfigurationStatus{Applied: "aaaaaaaaaaaaaaaa"}
	for i := 0; i < 3; i++ {
		creds, err := c.getTenantCredentials(context.Background(), tenant)
		if err != nil || string(creds["secretkey"]) != "p1" {
			t.Fatalf("credentials %v, %v", creds, err)
		}
		creds["secretkey"] = []byte("changed by the caller")
	}
	if n := countGets(kube, rendered.Name); n != 1 {
		t.Errorf("%d GETs of the rendered Secret for three calls, want 1", n)
	}
}

func countGets(kube *fake.Clientset, name string) int {
	n := 0
	for _, a := range kube.Actions() {
		if ga, ok := a.(k8stesting.GetActionImpl); ok && a.GetResource().Resource == "secrets" && ga.GetName() == name {
			n++
		}
	}
	return n
}

// secretCache is the tenant Secret metadata cache with the metadata of the
// Secrets given.
func secretCache(t *testing.T, secrets ...*corev1.Secret) cache.Indexer {
	t.Helper()
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, s := range secrets {
		meta := &metav1.PartialObjectMetadata{ObjectMeta: *s.ObjectMeta.DeepCopy()}
		if err := indexer.Add(meta); err != nil {
			t.Fatal(err)
		}
	}
	return indexer
}

func hasAction(kube *fake.Clientset, verb, resource string) bool {
	for _, a := range kube.Actions() {
		if a.GetVerb() == verb && a.GetResource().Resource == resource {
			return true
		}
	}
	return false
}

// A rendered Secret the Secret cache already has is not created again in
// every sync (fork note 44).
func TestRenderedSecretNotCreatedWhenCached(t *testing.T) {
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, _ := configController(kube, base)
	_, status, err := syncAt(t, c, base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := kube.CoreV1().Secrets("ns").Get(context.Background(), configuration.RenderedSecretName(base, status.Applied), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c.tenantSecrets = secretCache(t, rendered)
	kube.ClearActions()
	if _, _, err := syncAt(t, c, base, status, nil); err != nil {
		t.Fatal(err)
	}
	if hasAction(kube, "create", "secrets") {
		t.Error("the rendered Secret was created again although the cache has it")
	}
}

// A change of the Tenant while a Secret value waits for confirmation, and
// the status write of that sync fails: the next sync still holds the value
// (fork note 43). The sources of the applied hash were overwritten by those
// of the decision before; the fallback, the rendered Secret's first
// snapshot, did not know the reference added later, so the value was applied
// unconfirmed (review 03, 2.7).
func TestSourcesKeptAcrossAFailedStatusWrite(t *testing.T) {
	for _, failStatusWrite := range []bool{false, true} {
		name := "status write succeeds (control)"
		if failStatusWrite {
			name = "status write fails once"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			base := configTenant()
			kube := fake.NewSimpleClientset(
				secret("t1-env-configuration", map[string]string{"config.env": configEnv("p1")}),
				secret("oidc", map[string]string{"secret": "s1"}),
			)
			c, _ := configController(kube, base)
			_, status, err := syncAt(t, c, base, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			optional := true
			withOptional := base.DeepCopy()
			withOptional.Spec.Env = append(withOptional.Spec.Env, corev1.EnvVar{
				Name: "MINIO_OPTIONAL",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "opt"}, Key: "key", Optional: &optional,
				}},
			})
			if _, status, err = syncAt(t, c, withOptional, status, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := kube.CoreV1().Secrets("ns").Create(ctx, secret("opt", map[string]string{"key": "unconfirmed"}), metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, status, err = syncAt(t, c, withOptional, status, nil); err != nil {
				t.Fatal(err)
			}
			if status.Pending == "" {
				t.Fatalf("status %+v: the new Secret value should wait", status)
			}

			// a change of the Tenant: applies at once, the Secret value stays held
			changed := withOptional.DeepCopy()
			changed.Spec.Env = append(changed.Spec.Env, corev1.EnvVar{Name: "MINIO_BROWSER", Value: "off"})
			if failStatusWrite {
				failed := false
				c.minioClientSet.(*miniofake.Clientset).PrependReactor("update", "tenants", func(k8stesting.Action) (bool, runtime.Object, error) {
					if !failed {
						failed = true
						return true, nil, errors.New("the API server is away")
					}
					return false, nil, nil
				})
				if _, _, err := syncAt(t, c, changed, status, nil); err == nil {
					t.Fatal("the status write did not fail")
				}
				// status is still that of the sync before
			}
			_, status, err = syncAt(t, c, changed, status, nil)
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := kube.CoreV1().Secrets("ns").Get(ctx, configuration.RenderedSecretName(changed, status.Applied), metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			env := string(rendered.Data[configuration.RenderedConfigKey])
			if !strings.Contains(env, "MINIO_BROWSER") {
				t.Errorf("the Tenant's change is not applied:\n%s", env)
			}
			if strings.Contains(env, "unconfirmed") || status.Pending == "" {
				t.Errorf("the Secret value that waited for confirmation is applied (pending %q):\n%s", status.Pending, env)
			}
		})
	}
}

// A confirmed rotation of a Secret value: once the status names the new
// configuration, the sources Secret keeps only its sources. Before, it kept
// those of the configuration replaced, with the old value, until the next
// configuration change (fork note 50, review 08 1.4).
func TestSourcesOfAReplacedConfigurationGo(t *testing.T) {
	ctx := context.Background()
	base := configTenant()
	kube := fake.NewSimpleClientset(
		secret("t1-env-configuration", map[string]string{"config.env": configEnv("OLDPASSWORD")}),
		secret("oidc", map[string]string{"secret": "s1"}),
	)
	c, _ := configController(kube, base)
	_, status, err := syncAt(t, c, base, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h1 := status.Applied
	if _, err := kube.CoreV1().Secrets("ns").Update(ctx, secret("t1-env-configuration", map[string]string{"config.env": configEnv("NEWPASSWORD")}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, status, err = syncAt(t, c, base, status, nil); err != nil {
		t.Fatal(err)
	}
	if status.Pending == "" {
		t.Fatalf("status %+v: want the new value pending", status)
	}
	confirm := map[string]string{miniov2.ApplyConfigurationAnnotation: status.Pending}
	if _, status, err = syncAt(t, c, base, status, confirm); err != nil {
		t.Fatal(err)
	}
	h2 := status.Applied
	if h2 == h1 || status.Pending != "" {
		t.Fatalf("status %+v: the rotation is not applied", status)
	}
	sources := func() *corev1.Secret {
		s, err := kube.CoreV1().Secrets("ns").Get(ctx, configuration.SourcesSecretName(base), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// The sync that confirmed wrote the decision beside the applied sources,
	// before the status named it (note 43): both are there.
	if _, ok := sources().Data[configuration.SourcesKey(h1)]; !ok {
		t.Fatalf("the sources of %s are gone before the status named %s", h1, h2)
	}
	if _, status, err = syncAt(t, c, base, status, confirm); err != nil {
		t.Fatal(err)
	}
	s := sources()
	for key, value := range s.Data {
		if strings.Contains(string(value), "OLDPASSWORD") {
			t.Errorf("%s still holds the rotated value", key)
		}
	}
	if _, ok := s.Data[configuration.SourcesKey(h2)]; !ok || len(s.Data) != 2 {
		t.Errorf("keys %v: want the sources of %s and the key of the old format", sortedKeys(s.Data), h2)
	}
	// and then nothing more is written
	kube.ClearActions()
	if _, _, err = syncAt(t, c, base, status, confirm); err != nil {
		t.Fatal(err)
	}
	for _, a := range kube.Actions() {
		if a.GetVerb() == "update" && a.GetResource().Resource == "secrets" {
			t.Errorf("the sources Secret written again in a sync with nothing to change")
		}
	}
}

func sortedKeys(data map[string][]byte) []string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
