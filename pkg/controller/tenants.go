// This file is part of MinIO Operator
// Copyright (c) 2021 MinIO, Inc.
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
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	"github.com/minio/operator/pkg/configuration"
)

// ErrEmptyRootCredentials is the error returned when we detect missing root credentials
var ErrEmptyRootCredentials = errors.New("empty tenant credentials")

func (c *Controller) getTenantConfiguration(ctx context.Context, tenant *miniov2.Tenant) (map[string][]byte, error) {
	tenantConfiguration := map[string][]byte{}
	// Load tenant configuration from file
	if tenant.HasConfigurationSecret() {
		minioConfigurationSecretName := tenant.Spec.Configuration.Name
		minioConfigurationSecret, err := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).Get(ctx, minioConfigurationSecretName, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		configFromFile := miniov2.ParseRawConfiguration(minioConfigurationSecret.Data["config.env"])
		for key, val := range configFromFile {
			tenantConfiguration[key] = val
		}
	}
	return tenantConfiguration, nil
}

// getTenantCredentials returns the configuration with the root credentials
// of the tenant's running servers (fork note 27): the rendered configuration
// most of the tenant's pods run, else the one in the pod templates. A
// rotation the servers have not loaded yet does not lock the Operator out.
// Pods from an Operator that did not render the configuration, or no
// rendered configuration at all, fall back to the tenant's Secrets.
func (c *Controller) getTenantCredentials(ctx context.Context, tenant *miniov2.Tenant) (map[string][]byte, error) {
	names := []string{c.runningConfiguration(tenant)}
	if status := tenant.Status.Configuration; status != nil && status.Applied != "" {
		names = append(names, configuration.RenderedSecretName(tenant, status.Applied))
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		key := tenant.Namespace + "/" + name
		if cached, ok := c.renderedCredentials.get(key); ok {
			return credentialsOf(cached)
		}
		secret, err := c.kubeClientSet.CoreV1().Secrets(tenant.Namespace).Get(ctx, name, metav1.GetOptions{})
		if k8serrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if _, ok := secret.Labels[miniov2.RenderedConfigurationLabel]; !ok {
			continue
		}
		parsed := miniov2.ParseRawConfiguration(secret.Data[configuration.RenderedConfigKey])
		c.renderedCredentials.put(key, parsed)
		return credentialsOf(parsed)
	}
	return c.sourceCredentials(ctx, tenant)
}

// renderedCredentialsLimit bounds the cache of parsed rendered
// configurations: a few per tenant are in use at a time.
const renderedCredentialsLimit = 512

// credentialsCache keeps the parsed configuration of rendered Secrets by
// namespace/name. A rendered Secret is immutable and named after the hash of
// its content, so the same name always holds the same configuration; the
// health check (every second while a tenant is not green) and the sync no
// longer read it from the API each time (fork note 46). The zero value is
// ready to use; a nil cache caches nothing.
type credentialsCache struct {
	mu      sync.Mutex
	entries map[string]map[string][]byte
}

func (c *credentialsCache) get(key string) (map[string][]byte, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	out := make(map[string][]byte, len(v))
	for k, b := range v {
		out[k] = append([]byte(nil), b...)
	}
	return out, true
}

func (c *credentialsCache) put(key string, value map[string][]byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= renderedCredentialsLimit {
		// a few entries per tenant are live; dropping all is cheaper than
		// tracking their use
		c.entries = map[string]map[string][]byte{}
	}
	stored := make(map[string][]byte, len(value))
	for k, b := range value {
		stored[k] = append([]byte(nil), b...)
	}
	c.entries[key] = stored
}

// runningConfiguration returns the rendered configuration Secret most of
// the tenant's pods run, the applied one on a tie, "" when no pod runs one.
func (c *Controller) runningConfiguration(tenant *miniov2.Tenant) string {
	pods, err := c.tenantPods(tenant)
	if err != nil {
		return ""
	}
	applied := ""
	if status := tenant.Status.Configuration; status != nil && status.Applied != "" {
		applied = configuration.RenderedSecretName(tenant, status.Applied)
	}
	prefix := configuration.RenderedSecretName(tenant, "")
	counts := map[string]int{}
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil {
			continue
		}
		if name := configurationSecretOf(&pod.Spec); strings.HasPrefix(name, prefix) {
			counts[name]++
		}
	}
	best := ""
	for name, n := range counts {
		switch {
		case best == "" || n > counts[best]:
			best = name
		case n == counts[best] && (name == applied || (best != applied && name < best)):
			best = name
		}
	}
	return best
}

// tenantPods returns the tenant's pods from the pod informer.
func (c *Controller) tenantPods(tenant *miniov2.Tenant) ([]*corev1.Pod, error) {
	objs, err := c.podInformer.GetIndexer().ByIndex(cache.NamespaceIndex, tenant.Namespace)
	if err != nil {
		return nil, err
	}
	var pods []*corev1.Pod
	for _, obj := range objs {
		if pod, ok := obj.(*corev1.Pod); ok && pod.Labels[miniov2.TenantLabel] == tenant.Name {
			pods = append(pods, pod)
		}
	}
	return pods, nil
}

// configurationSecretOf returns the Secret behind the configuration volume
// of a pod spec (statefulsets.NewPool), "" for none.
func configurationSecretOf(spec *corev1.PodSpec) string {
	for _, v := range spec.Volumes {
		if v.Name != "configuration" || v.Projected == nil {
			continue
		}
		for _, src := range v.Projected.Sources {
			if src.Secret != nil {
				return src.Secret.Name
			}
		}
	}
	return ""
}

// sourceCredentials returns a combination of env and Configuration tenant
// credentials, read from the tenant's Secrets as they are now.
func (c *Controller) sourceCredentials(ctx context.Context, tenant *miniov2.Tenant) (map[string][]byte, error) {
	// Configuration for tenant can be passed using 2 different sources, tenant.spec.env and config.env secret
	// If the user provides duplicated configuration the override order will be:
	// tenant.Spec.Env < config.env file (k8s secret)
	tenantConfiguration := map[string][]byte{}

	for _, config := range tenant.GetEnvVars() {
		tenantConfiguration[config.Name] = []byte(config.Value)
	}

	// Load tenant configuration from file. Without the Secret there are no
	// credentials; the configuration step reports that it is missing.
	config, err := c.getTenantConfiguration(ctx, tenant)
	if err != nil && !k8serrors.IsNotFound(err) {
		return nil, err
	}
	for key, val := range config {
		tenantConfiguration[key] = val
	}
	return credentialsOf(tenantConfiguration)
}

// credentialsOf returns tenantConfiguration, and ErrEmptyRootCredentials when
// it has no root user or no root password.
func credentialsOf(tenantConfiguration map[string][]byte) (map[string][]byte, error) {
	if len(tenantConfiguration["accesskey"]) == 0 || len(tenantConfiguration["secretkey"]) == 0 {
		return tenantConfiguration, ErrEmptyRootCredentials
	}
	return tenantConfiguration, nil
}
