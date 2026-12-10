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
	"time"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/configuration"
	"github.com/minio/operator/pkg/restarts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
)

// errConfigurationNotRendered stops a sync: the tenant has no configuration
// the servers could start with. The reason is in status.configuration and
// an event. A change of the Tenant or of one of its Secrets syncs it again.
var errConfigurationNotRendered = errors.New("no configuration could be rendered")

// errTenantChanged ends a sync: the Tenant's spec changed while it ran. What
// it has rendered and classified belongs to the spec it started with, and
// must not be combined with the new one. The change syncs the tenant again.
var errTenantChanged = errors.New("the Tenant changed during the sync")

// tenantConfiguration is the configuration one sync puts into the pod
// templates (fork note 27).
type tenantConfiguration struct {
	// secret is the rendered Secret the configuration volume refers to.
	secret string
	// seeded is the configuration Secret's config.env that went into it,
	// parsed: the MinIO container leaves out of its env what it sets.
	seeded map[string][]byte
}

// syncConfiguration renders the tenant's configuration, decides which one
// goes into the pod templates, creates its Secret and records the decision
// in status.configuration. It returns errConfigurationNotRendered when not
// even the configuration already applied renders. tenant must have its
// defaults, as the pod templates are made from it.
func (c *Controller) syncConfiguration(ctx context.Context, tenant *miniov2.Tenant) (*tenantConfiguration, error) {
	getSecret := func(name string) (*corev1.Secret, error) {
		return c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).Get(ctx, name, metav1.GetOptions{})
	}
	fresh, err := configuration.CollectSources(tenant, getSecret)
	if err != nil {
		return nil, err
	}

	applied, err := c.appliedSources(ctx, tenant)
	if err != nil {
		return nil, err
	}
	kept := applied

	decision, err := configuration.Decide(tenant, applied, fresh, tenant.Annotations[miniov2.ApplyConfigurationAnnotation])
	if err != nil {
		message := fmt.Sprintf("no configuration could be rendered: %v", err)
		c.recorder.Event(tenant, corev1.EventTypeWarning, "ConfigurationInvalid", message)
		if _, uerr := c.setConfigurationStatus(ctx, tenant, configurationStatusOf(tenant, message)); uerr != nil {
			return nil, uerr
		}
		klog.Infof("%s/%s: %s", tenant.Namespace, tenant.Name, message)
		return nil, errConfigurationNotRendered
	}

	secret, err := configuration.RenderedSecret(tenant, decision)
	if err != nil {
		return nil, err
	}
	// A rendered Secret is named after its content and never changes: once
	// the cache has it, there is nothing to create (fork note 44).
	if !c.cachedSecret(tenant.Namespace, secret.Name) {
		if _, err := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil && !k8serrors.IsAlreadyExists(err) {
			return nil, err
		}
	}
	// The sources of the decision, before the status names its hash. Those
	// of the hash the status still names are kept beside them, so a status
	// write that fails leaves the next sync the applied sources, not the
	// snapshot of the rendered Secret (fork note 43).
	appliedHash := ""
	if tenant.Status.Configuration != nil {
		appliedHash = tenant.Status.Configuration.Applied
	}
	if kept == nil || appliedHash != decision.Rendered.Hash || !equality.Semantic.DeepEqual(*kept, decision.Sources) {
		if err := c.keepSources(ctx, tenant, decision, appliedHash, kept); err != nil {
			return nil, err
		}
	}

	status := &miniov2.ConfigurationStatus{Applied: decision.Rendered.Hash, Pending: decision.Pending}
	old := tenant.Status.Configuration
	if decision.Pending != "" {
		if old != nil && old.Pending == decision.Pending && old.PendingSince != nil {
			status.PendingSince = old.PendingSince
		} else {
			now := metav1.Now()
			status.PendingSince = &now
			c.recorder.Event(tenant, corev1.EventTypeNormal, "ConfigurationPending",
				fmt.Sprintf("The tenant's Secrets give configuration %s; annotate the Tenant %s=%s to apply it",
					decision.Pending, miniov2.ApplyConfigurationAnnotation, decision.Pending))
		}
	}
	if decision.PendingError != nil {
		status.Message = fmt.Sprintf("the tenant's Secrets give no configuration: %v", decision.PendingError)
		if old == nil || old.Message != status.Message {
			c.recorder.Event(tenant, corev1.EventTypeWarning, "ConfigurationInvalid", status.Message)
		}
	}
	if old == nil || old.Applied != status.Applied {
		c.recorder.Event(tenant, corev1.EventTypeNormal, "ConfigurationRendered",
			fmt.Sprintf("Configuration %s goes into the pod templates", status.Applied))
	}
	if _, err := c.setConfigurationStatus(ctx, tenant, status); err != nil {
		return nil, err
	}
	return &tenantConfiguration{
		secret: secret.Name,
		seeded: miniov2.ParseRawConfiguration([]byte(decision.Sources.ConfigEnv)),
	}, nil
}

// appliedSources returns the sources of the configuration in the pod
// templates, nil when there is none: a new tenant, an upgrade from an
// Operator that did not render it, or its Secret was deleted. They are
// those the sources Secret keeps for the applied hash, else those its
// rendered Secret was first rendered from.
func (c *Controller) appliedSources(ctx context.Context, tenant *miniov2.Tenant) (*configuration.Sources, error) {
	status := tenant.Status.Configuration
	if status == nil || status.Applied == "" {
		return nil, nil
	}
	kept, err := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).Get(ctx, configuration.SourcesSecretName(tenant), metav1.GetOptions{})
	switch {
	case err == nil && metav1.IsControlledBy(kept, tenant):
		if sources, err := configuration.SourcesFor(kept, status.Applied); err == nil && sources != nil {
			return sources, nil
		}
	case err != nil && !k8serrors.IsNotFound(err):
		return nil, err
	}
	name := configuration.RenderedSecretName(tenant, status.Applied)
	secret, err := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).Get(ctx, name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		c.recorder.Event(tenant, corev1.EventTypeWarning, "ConfigurationLost",
			fmt.Sprintf("Secret %s of the applied configuration is gone: the configuration is rendered from the Secrets as they are", name))
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return configuration.SourcesFromSecret(secret)
}

// keepSources writes the sources of the decision into the tenant's sources
// Secret, beside those of the applied hash (appliedSources returned them as
// applied); the sources of any other hash go.
func (c *Controller) keepSources(ctx context.Context, tenant *miniov2.Tenant, decision configuration.Decision, appliedHash string, applied *configuration.Sources) error {
	others := map[string]configuration.Sources{}
	if appliedHash != "" && applied != nil {
		others[appliedHash] = *applied
	}
	secret, err := configuration.SourcesSecret(tenant, decision.Rendered.Hash, decision.Sources, others)
	if err != nil {
		return err
	}
	secrets := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace)
	current, err := secrets.Get(ctx, secret.Name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, secret, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if !metav1.IsControlledBy(current, tenant) {
		return fmt.Errorf("secret %s/%s exists and is not the tenant's", current.Namespace, current.Name)
	}
	current.Labels, current.Annotations, current.Data = secret.Labels, secret.Annotations, secret.Data
	_, err = secrets.Update(ctx, current, metav1.UpdateOptions{})
	return err
}

// configurationStatusOf returns the tenant's configuration status with
// message, the rest kept.
func configurationStatusOf(tenant *miniov2.Tenant, message string) *miniov2.ConfigurationStatus {
	status := &miniov2.ConfigurationStatus{}
	if tenant.Status.Configuration != nil {
		status = tenant.Status.Configuration.DeepCopy()
	}
	status.Message = message
	return status
}

// setConfigurationStatus writes status.configuration when it changed.
func (c *Controller) setConfigurationStatus(ctx context.Context, tenant *miniov2.Tenant, status *miniov2.ConfigurationStatus) (*miniov2.Tenant, error) {
	if equality.Semantic.DeepEqual(tenant.Status.Configuration, status) {
		return tenant, nil
	}
	base := tenant
	for attempt := 0; ; attempt++ {
		update := base.DeepCopy()
		update.Spec = miniov2.TenantSpec{}
		update.Status.Configuration = status
		t, err := c.minioClientSet.MinioV2().Tenants(base.Namespace).UpdateStatus(ctx, update, metav1.UpdateOptions{})
		if err == nil {
			t.EnsureDefaults()
			*tenant = *t
			return tenant, nil
		}
		if !k8serrors.IsConflict(err) || attempt > 0 {
			return tenant, err
		}
		if base, err = c.minioClientSet.MinioV2().Tenants(tenant.Namespace).Get(ctx, tenant.Name, metav1.GetOptions{}); err != nil {
			return tenant, err
		}
		if base.Generation != tenant.Generation {
			return tenant, errTenantChanged
		}
	}
}

// configurationSettle is how long a change of a tenant's Secret waits before
// the tenant is synced: a rotation of several Secrets becomes one candidate,
// and one event (fork note 27).
const configurationSettle = 10 * time.Second

// tenantSecretHandlers are the handlers of the metadata-only informer on all
// Secrets: a change of a Secret a tenant renders its configuration from
// syncs that tenant.
func (c *Controller) tenantSecretHandlers() cache.ResourceEventHandler {
	return cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj interface{}, isInInitialList bool) {
			// every tenant is synced at start-up anyway
			if !isInInitialList {
				c.handleTenantSecret(obj)
			}
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldMeta, err1 := meta.Accessor(oldObj)
			newMeta, err2 := meta.Accessor(newObj)
			if err1 == nil && err2 == nil && oldMeta.GetResourceVersion() == newMeta.GetResourceVersion() {
				// a resync
				return
			}
			c.handleTenantSecret(newObj)
		},
		DeleteFunc: c.handleTenantSecret,
	}
}

// handleTenantSecret syncs, after configurationSettle, every tenant in the
// Secret's namespace that renders its configuration from it.
func (c *Controller) handleTenantSecret(obj interface{}) {
	if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	secret, err := meta.Accessor(obj)
	if err != nil {
		runtime.HandleError(err)
		return
	}
	if _, ok := secret.GetLabels()[miniov2.RenderedConfigurationLabel]; ok {
		// the Operator's own
		return
	}
	if _, ok := secret.GetLabels()[miniov2.ConfigurationSourcesLabel]; ok {
		return
	}
	namespace := secret.GetNamespace()
	if !c.namespacesToWatch.IsEmpty() && !c.namespacesToWatch.Contains(namespace) {
		return
	}
	tenants, err := c.tenantLister.Tenants(namespace).List(labels.Everything())
	if err != nil {
		runtime.HandleError(err)
		return
	}
	for _, tenant := range tenants {
		if !rendersFrom(tenant, secret.GetName()) {
			continue
		}
		klog.V(2).Infof("%s/%s: Secret %s changed", namespace, tenant.Name, secret.GetName())
		c.workqueue.AddAfter(namespace+"/"+tenant.Name, configurationSettle)
	}
}

// rendersFrom reports whether the tenant's configuration is rendered from
// the Secret name: the configuration Secret, or one that spec.env refers to.
func rendersFrom(tenant *miniov2.Tenant, name string) bool {
	if tenant.HasConfigurationSecret() && tenant.Spec.Configuration.Name == name {
		return true
	}
	_, ok := configuration.ReferencedSecrets(tenant)[name]
	return ok
}

// gcRenderedConfigurations deletes the tenant's rendered configuration
// Secrets that nothing can start a server with any more. A Secret stays
// while the pod templates refer to it (applied), while a pool StatefulSet's
// template or update revision does, or while a pod of the tenant mounts it.
// The current revision counts only under RollingUpdate: there the
// StatefulSet re-creates a pod not yet updated from it. Under OnDelete it
// creates every pod from the update revision, and never moves the current
// revision on.
func (c *Controller) gcRenderedConfigurations(ctx context.Context, tenant *miniov2.Tenant, applied string) error {
	list, err := c.renderedSecrets(ctx, tenant)
	if err != nil {
		return err
	}
	inUse := map[string]bool{applied: true}
	pods, err := c.tenantPods(tenant)
	if err != nil {
		return err
	}
	for _, pod := range pods {
		inUse[configurationSecretOf(&pod.Spec)] = true
	}
	var unused []metav1.ObjectMeta
	for i := range list {
		if !inUse[list[i].Name] && metav1.IsControlledBy(&list[i], tenant) {
			unused = append(unused, list[i])
		}
	}
	if len(unused) == 0 {
		return nil
	}

	for _, pool := range tenant.Spec.Pools {
		ss, err := c.statefulSetLister.StatefulSets(tenant.Namespace).Get(tenant.PoolStatefulsetName(&pool))
		if k8serrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		inUse[configurationSecretOf(&ss.Spec.Template.Spec)] = true
		names := []string{ss.Status.UpdateRevision}
		if ss.Spec.UpdateStrategy.Type != appsv1.OnDeleteStatefulSetStrategyType {
			names = append(names, ss.Status.CurrentRevision)
		}
		revisions, err := c.poolRevisions(ctx, ss, names)
		if err != nil {
			return err
		}
		for _, name := range names {
			revision, ok := revisions[name]
			if !ok {
				continue
			}
			template, err := restarts.TemplateFromRevision(revision)
			if err != nil {
				return err
			}
			inUse[configurationSecretOf(&template.Spec)] = true
		}
	}

	for _, secret := range unused {
		if inUse[secret.Name] {
			continue
		}
		uid := secret.UID
		err := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).Delete(ctx, secret.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid},
		})
		if err != nil && !k8serrors.IsNotFound(err) {
			return err
		}
		klog.Infof("%s/%s: deleted unused configuration Secret %s", tenant.Namespace, tenant.Name, secret.Name)
	}
	return nil
}

// cachedSecret reports whether the Secret metadata cache has the Secret
// namespace/name. False when there is no cache: the caller then asks the API.
func (c *Controller) cachedSecret(namespace, name string) bool {
	if c.tenantSecrets == nil {
		return false
	}
	_, exists, err := c.tenantSecrets.GetByKey(namespace + "/" + name)
	return err == nil && exists
}

// renderedSecrets returns the metadata of the tenant's rendered configuration
// Secrets: from the Secret metadata cache, or from the API when there is
// none. A Secret the cache does not have yet is collected by a later sync.
func (c *Controller) renderedSecrets(ctx context.Context, tenant *miniov2.Tenant) ([]metav1.ObjectMeta, error) {
	if c.tenantSecrets != nil {
		if items, err := c.tenantSecrets.ByIndex(cache.NamespaceIndex, tenant.Namespace); err == nil {
			var out []metav1.ObjectMeta
			for _, item := range items {
				meta, ok := item.(*metav1.PartialObjectMetadata)
				if !ok || meta.Labels[miniov2.TenantLabel] != tenant.Name {
					continue
				}
				if _, ok := meta.Labels[miniov2.RenderedConfigurationLabel]; ok {
					out = append(out, meta.ObjectMeta)
				}
			}
			return out, nil
		}
	}
	list, err := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s,%s", miniov2.TenantLabel, tenant.Name, miniov2.RenderedConfigurationLabel),
	})
	if err != nil {
		return nil, err
	}
	out := make([]metav1.ObjectMeta, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, list.Items[i].ObjectMeta)
	}
	return out, nil
}
