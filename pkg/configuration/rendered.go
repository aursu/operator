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

package configuration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The keys of a rendered configuration Secret.
const (
	// RenderedConfigKey holds the config.env the servers read.
	RenderedConfigKey = "config.env"
	// RenderedSourcesKey holds the Sources it was rendered from, as JSON.
	RenderedSourcesKey = "sources.json"
)

// Sources are the values the Operator reads from the tenant's Secrets to
// render config.env (fork note 26). A rendered configuration keeps the
// Sources it was made from, so that a later render can hold them while a
// change of a Secret waits for confirmation.
type Sources struct {
	// Configuration is the name of the configuration Secret, "" for none.
	Configuration string `json:"configuration,omitempty"`
	// ConfigEnv is the config.env key of that Secret.
	ConfigEnv string `json:"configEnv,omitempty"`
	// ConfigurationMissing says that the configuration Secret does not
	// exist. Such sources render nothing; an applied configuration is held
	// while it lasts, as for a referenced Secret that is gone.
	ConfigurationMissing bool `json:"configurationMissing,omitempty"`
	// Values are the Secret keys that spec.env refers to through valueFrom,
	// by "<secret>/<key>": the value, or nil when the Secret or the key does
	// not exist. Only the keys referred to are kept, not whole Secrets.
	Values map[string]*string `json:"values,omitempty"`
}

// sourceKey names a Secret key in Sources.Values. Neither a Secret name nor
// a key can contain a slash.
func sourceKey(secret, key string) string {
	return secret + "/" + key
}

// CollectSources reads the tenant's configuration Secret and the Secret keys
// its env refers to. A referenced Secret or key that does not exist is
// recorded as absent: whether that is an error is the render's decision
// (an optional reference is left out). So is a configuration Secret that
// does not exist: it renders nothing, and an applied configuration is held
// meanwhile. Any failure to read a Secret other than its absence is an
// error.
func CollectSources(tenant *miniov2.Tenant, getSecret SecretGetter) (Sources, error) {
	sources := Sources{}
	if tenant.HasConfigurationSecret() {
		name := tenant.Spec.Configuration.Name
		secret, err := getSecret(name)
		switch {
		case apierrors.IsNotFound(err):
			sources.ConfigurationMissing = true
		case err != nil:
			return Sources{}, fmt.Errorf("configuration secret %q: %w", name, err)
		default:
			sources.ConfigEnv = string(secret.Data["config.env"])
		}
		sources.Configuration = name
	}
	secrets := map[string]*corev1.Secret{}
	for _, e := range tenant.GetEnvVars() {
		if e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
			continue
		}
		ref := e.ValueFrom.SecretKeyRef
		if sources.Values == nil {
			sources.Values = map[string]*string{}
		}
		secret, seen := secrets[ref.Name]
		if !seen {
			var err error
			secret, err = getSecret(ref.Name)
			if err != nil && !apierrors.IsNotFound(err) {
				return Sources{}, fmt.Errorf("secret %q: %w", ref.Name, err)
			}
			secrets[ref.Name] = secret
		}
		var value *string
		if secret != nil {
			if raw, ok := secret.Data[ref.Key]; ok {
				v := string(raw)
				value = &v
			}
		}
		sources.Values[sourceKey(ref.Name, ref.Key)] = value
	}
	return sources, nil
}

// Hold returns the sources to render the current configuration from while a
// change of a Secret is not confirmed: what applied already used is held,
// what it did not use comes from fresh. A new reference in the Tenant, or
// another configuration Secret, is a change of the Tenant and is not held.
//
// required are the Secret keys the Tenant's env now refers to without
// optional (requiredReferences). A key applied had no value for, and that is
// required now, is not held either: an optional reference made required is a
// change of the Tenant, and its held absence could only fail the render with
// a "not found" for a key that may well exist by now.
func Hold(applied *Sources, fresh Sources, required map[string]bool) Sources {
	held := Sources{Configuration: fresh.Configuration, ConfigEnv: fresh.ConfigEnv, ConfigurationMissing: fresh.ConfigurationMissing}
	if applied != nil && applied.Configuration == fresh.Configuration {
		held.ConfigEnv = applied.ConfigEnv
		held.ConfigurationMissing = applied.ConfigurationMissing
	}
	if fresh.Values != nil {
		held.Values = make(map[string]*string, len(fresh.Values))
	}
	for key, value := range fresh.Values {
		if applied != nil {
			if old, ok := applied.Values[key]; ok && (old != nil || !required[key]) {
				value = old
			}
		}
		held.Values[key] = value
	}
	return held
}

// getter serves the Secrets of the sources to ResolveEnvVars: a Secret with
// the keys that exist, NotFound for one with none. The sources keep only the
// keys spec.env refers to, so "none" also covers a Secret that exists without
// any of them; the error says so instead of a bare "not found".
func (s Sources) getter() SecretGetter {
	return func(name string) (*corev1.Secret, error) {
		data := map[string][]byte{}
		prefix := name + "/"
		for key, value := range s.Values {
			if value != nil && strings.HasPrefix(key, prefix) {
				data[strings.TrimPrefix(key, prefix)] = []byte(*value)
			}
		}
		if len(data) == 0 {
			err := apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
			err.ErrStatus.Message = fmt.Sprintf("secret %q does not exist or has none of the keys spec.env refers to", name)
			return nil, err
		}
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}, Data: data}, nil
	}
}

// Rendered is a server's config.env and its hash.
type Rendered struct {
	ConfigEnv string
	// Hash names the rendered configuration: the Secret
	// <tenant>-config-<hash> and the confirmation annotation.
	Hash string
}

// ErrNoRootCredentials is returned for a configuration without the root
// user or the root password: MinIO would not start with it.
var ErrNoRootCredentials = errors.New("the configuration has no root user or no root password")

// Render returns the config.env of the tenant's servers from the tenant and
// the sources, as the init container wrote it before (GetFullTenantConfig).
func Render(tenant *miniov2.Tenant, sources Sources) (Rendered, error) {
	if sources.ConfigurationMissing {
		return Rendered{}, fmt.Errorf("configuration secret %q does not exist", sources.Configuration)
	}
	var configSecret *corev1.Secret
	if sources.Configuration != "" {
		configSecret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: sources.Configuration},
			Data:       map[string][]byte{"config.env": []byte(sources.ConfigEnv)},
		}
	}
	content, rootUser, rootPassword, err := GetFullTenantConfig(tenant, configSecret, sources.getter())
	if err != nil {
		return Rendered{}, err
	}
	if !rootUser || !rootPassword {
		return Rendered{}, ErrNoRootCredentials
	}
	sum := sha256.Sum256([]byte(content))
	return Rendered{ConfigEnv: content, Hash: hex.EncodeToString(sum[:])[:16]}, nil
}

// Decision is the configuration to put in the pod templates, and whether a
// newer one waits for confirmation.
type Decision struct {
	// Rendered goes into the pod templates.
	Rendered Rendered
	// Sources are what Rendered was rendered from, kept with it.
	Sources Sources
	// Pending is the hash of the configuration the Secrets now give, when
	// it differs from Rendered and is not confirmed.
	Pending string
	// PendingError says why the Secrets now give no configuration at all.
	// Rendered stays the held one.
	PendingError error
}

// Decide chooses the configuration of the tenant's servers (fork note 26).
// applied is the Sources of the configuration in the pod templates, nil
// when there is none yet; fresh is what the Secrets hold now; confirmed is
// the hash in the Tenant's ApplyConfigurationAnnotation.
//
// A change of the Tenant applies at once. A change of a Secret applies
// only when confirmed carries the hash of the configuration it gives; until
// then the values applied already used are held. A confirmation of any
// other hash applies nothing. An error means that not even the held
// configuration renders: nothing may be written.
func Decide(tenant *miniov2.Tenant, applied *Sources, fresh Sources, confirmed string) (Decision, error) {
	candidate, candidateErr := Render(tenant, fresh)
	if applied == nil {
		if candidateErr != nil {
			return Decision{}, candidateErr
		}
		return Decision{Rendered: candidate, Sources: fresh}, nil
	}
	if candidateErr == nil && confirmed != "" && confirmed == candidate.Hash {
		return Decision{Rendered: candidate, Sources: fresh}, nil
	}
	held := Hold(applied, fresh, requiredReferences(tenant))
	current, err := Render(tenant, held)
	if err != nil {
		return Decision{}, err
	}
	if candidateErr != nil {
		return Decision{Rendered: current, Sources: held, PendingError: candidateErr}, nil
	}
	if candidate.Hash == current.Hash {
		return Decision{Rendered: candidate, Sources: fresh}, nil
	}
	return Decision{Rendered: current, Sources: held, Pending: candidate.Hash}, nil
}

// requiredReferences returns the Secret keys the Tenant's env refers to
// through valueFrom without optional, by sourceKey.
func requiredReferences(tenant *miniov2.Tenant) map[string]bool {
	required := map[string]bool{}
	for _, e := range tenant.GetEnvVars() {
		if e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
			continue
		}
		ref := e.ValueFrom.SecretKeyRef
		if ref.Optional == nil || !*ref.Optional {
			required[sourceKey(ref.Name, ref.Key)] = true
		}
	}
	return required
}

// RenderedSecretName is the name of the Secret that carries a rendered
// configuration of the tenant.
func RenderedSecretName(tenant *miniov2.Tenant, hash string) string {
	return fmt.Sprintf("%s-config-%s", tenant.Name, hash)
}

// RenderedSecret returns the immutable Secret that carries the decision's
// configuration and its sources, owned by the tenant.
func RenderedSecret(tenant *miniov2.Tenant, decision Decision) (*corev1.Secret, error) {
	sources, err := json.Marshal(decision.Sources)
	if err != nil {
		return nil, err
	}
	immutable := true
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      RenderedSecretName(tenant, decision.Rendered.Hash),
			Namespace: tenant.Namespace,
			Labels: map[string]string{
				miniov2.TenantLabel:                tenant.Name,
				miniov2.RenderedConfigurationLabel: decision.Rendered.Hash,
			},
			OwnerReferences: tenant.OwnerRef(),
		},
		Immutable: &immutable,
		Type:      corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			RenderedConfigKey:  []byte(decision.Rendered.ConfigEnv),
			RenderedSourcesKey: sources,
		},
	}, nil
}

// SourcesSecretName is the name of the Secret that keeps the sources of the
// tenant's applied configuration.
func SourcesSecretName(tenant *miniov2.Tenant) string {
	return tenant.Name + "-config-sources"
}

// SourcesKey is the key of a sources Secret that keeps the sources of the
// configuration hash.
func SourcesKey(hash string) string {
	return "sources-" + hash + ".json"
}

// SourcesSecret returns the Secret that keeps the sources of the applied
// configuration hash (fork note 30). A rendered Secret is named after its
// config.env only and cannot change, so the sources it was first rendered
// from go stale when a change of the sources leaves config.env as it is (an
// optional reference to a Secret that does not exist yet, another
// configuration Secret with the same content). This one is written with
// every decision. It is never mounted into a pod.
//
// It keeps the sources of the decision (hash) and of the configuration the
// status still names as applied (others, by hash), one key each
// (SourcesKey): the decision is written before the status, and a status
// write that fails must not leave the applied hash without its sources
// (fork note 43). The decision is also under RenderedSourcesKey with its
// hash in the annotation, the format an Operator before note 43 reads.
func SourcesSecret(tenant *miniov2.Tenant, hash string, sources Sources, others map[string]Sources) (*corev1.Secret, error) {
	raw, err := json.Marshal(sources)
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{RenderedSourcesKey: raw, SourcesKey(hash): raw}
	for h, other := range others {
		if h == hash {
			continue
		}
		r, err := json.Marshal(other)
		if err != nil {
			return nil, err
		}
		data[SourcesKey(h)] = r
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      SourcesSecretName(tenant),
			Namespace: tenant.Namespace,
			Labels: map[string]string{
				miniov2.TenantLabel:               tenant.Name,
				miniov2.ConfigurationSourcesLabel: tenant.Name,
			},
			Annotations:     map[string]string{miniov2.RenderedConfigurationLabel: hash},
			OwnerReferences: tenant.OwnerRef(),
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}, nil
}

// SourcesFor returns the sources a sources Secret keeps for hash: under its
// key, or in the format before note 43 (RenderedSourcesKey with hash in the
// annotation). nil when it keeps none for hash.
func SourcesFor(secret *corev1.Secret, hash string) (*Sources, error) {
	raw, ok := secret.Data[SourcesKey(hash)]
	if !ok {
		if secret.Annotations[miniov2.RenderedConfigurationLabel] != hash {
			return nil, nil
		}
		if raw, ok = secret.Data[RenderedSourcesKey]; !ok {
			return nil, nil
		}
	}
	sources := &Sources{}
	if err := json.Unmarshal(raw, sources); err != nil {
		return nil, fmt.Errorf("secret %s/%s, sources of %s: %w", secret.Namespace, secret.Name, hash, err)
	}
	return sources, nil
}

// SourcesFromSecret returns the sources a rendered configuration Secret was
// made from, or those a sources Secret keeps.
func SourcesFromSecret(secret *corev1.Secret) (*Sources, error) {
	raw, ok := secret.Data[RenderedSourcesKey]
	if !ok {
		return nil, fmt.Errorf("secret %s/%s has no %s", secret.Namespace, secret.Name, RenderedSourcesKey)
	}
	sources := &Sources{}
	if err := json.Unmarshal(raw, sources); err != nil {
		return nil, fmt.Errorf("secret %s/%s %s: %w", secret.Namespace, secret.Name, RenderedSourcesKey, err)
	}
	return sources, nil
}

// KeepsOtherSources reports whether a sources Secret keeps the sources of a
// configuration other than hash, under its own key. The key of the format
// before note 43 (RenderedSourcesKey) does not count: it is rewritten with
// every decision.
func KeepsOtherSources(secret *corev1.Secret, hash string) bool {
	for key := range secret.Data {
		if strings.HasPrefix(key, "sources-") && key != SourcesKey(hash) {
			return true
		}
	}
	return false
}
