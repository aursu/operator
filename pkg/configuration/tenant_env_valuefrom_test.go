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
	"errors"
	"reflect"
	"strings"
	"testing"

	miniov2 "github.com/minio/operator/pkg/apis/minio.min.io/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// errUnreadable stands for any failure to read a Secret other than its absence.
var errUnreadable = errors.New("connection refused")

// fakeSecrets returns a SecretGetter over the given secrets and counts the lookups. An
// absent secret is NotFound, as from the API or a lister; "unreadable" fails otherwise.
func fakeSecrets(calls *int, secrets ...*corev1.Secret) SecretGetter {
	byName := map[string]*corev1.Secret{}
	for _, s := range secrets {
		byName[s.Name] = s
	}
	return func(name string) (*corev1.Secret, error) {
		*calls++
		if s, ok := byName[name]; ok {
			return s, nil
		}
		if name == "unreadable" {
			return nil, errUnreadable
		}
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
	}
}

func secretRef(name, secret, key string, optional bool) corev1.EnvVar {
	ref := &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secret},
		Key:                  key,
	}
	if optional {
		ref.Optional = &optional
	}
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: ref}}
}

func TestResolveEnvVars(t *testing.T) {
	oidc := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "oidc"},
		Data: map[string][]byte{
			"client-secret": []byte("s3cr3t"), "client-id": []byte("minio"),
			"pem": []byte("-----BEGIN KEY-----\nAAAA\n-----END KEY-----"), "crlf": []byte("a\r"),
		},
	}
	tests := []struct {
		name      string
		env       []corev1.EnvVar
		getSecret bool
		want      []corev1.EnvVar
		wantErr   string
		wantCalls int
	}{
		{
			name: "plain values are kept",
			env:  []corev1.EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: ""}},
			want: []corev1.EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: ""}},
		},
		{
			name:      "secretKeyRef resolved, the secret read once",
			env:       []corev1.EnvVar{{Name: "A", Value: "1"}, secretRef("SECRET", "oidc", "client-secret", false), secretRef("ID", "oidc", "client-id", false)},
			getSecret: true,
			want:      []corev1.EnvVar{{Name: "A", Value: "1"}, {Name: "SECRET", Value: "s3cr3t"}, {Name: "ID", Value: "minio"}},
			wantCalls: 1,
		},
		{
			name:      "missing secret is an error",
			env:       []corev1.EnvVar{secretRef("SECRET", "absent", "client-secret", false)},
			getSecret: true,
			wantErr:   `tenant env SECRET: secret "absent": secrets "absent" not found`,
			wantCalls: 1,
		},
		{
			name:      "missing key is an error",
			env:       []corev1.EnvVar{secretRef("SECRET", "oidc", "absent", false)},
			getSecret: true,
			wantErr:   `tenant env SECRET: secret "oidc" has no key "absent"`,
			wantCalls: 1,
		},
		{
			name:      "optional reference to a missing secret leaves the variable out",
			env:       []corev1.EnvVar{{Name: "A", Value: "1"}, secretRef("SECRET", "absent", "k", true)},
			getSecret: true,
			want:      []corev1.EnvVar{{Name: "A", Value: "1"}},
			wantCalls: 1,
		},
		{
			name:      "optional reference to a secret that cannot be read is an error",
			env:       []corev1.EnvVar{secretRef("SECRET", "unreadable", "k", true)},
			getSecret: true,
			wantErr:   `tenant env SECRET: secret "unreadable": connection refused`,
			wantCalls: 1,
		},
		{
			name:      "a secret value with a line feed is an error",
			env:       []corev1.EnvVar{secretRef("KEY", "oidc", "pem", false)},
			getSecret: true,
			wantErr:   `tenant env KEY: secret "oidc" key "pem": the value has a line break, which config.env cannot carry`,
			wantCalls: 1,
		},
		{
			name:      "a secret value with a carriage return is an error",
			env:       []corev1.EnvVar{secretRef("KEY", "oidc", "crlf", false)},
			getSecret: true,
			wantErr:   `tenant env KEY: secret "oidc" key "crlf": the value has a line break, which config.env cannot carry`,
			wantCalls: 1,
		},
		{
			name:    "a plain value with a line break is an error",
			env:     []corev1.EnvVar{{Name: "A", Value: "1\n2"}},
			wantErr: "tenant env A: the value has a line break, which config.env cannot carry",
		},
		{
			name:      "optional reference to a missing key leaves the variable out",
			env:       []corev1.EnvVar{secretRef("SECRET", "oidc", "absent", true)},
			getSecret: true,
			want:      []corev1.EnvVar{},
			wantCalls: 1,
		},
		{
			name: "configMapKeyRef is rejected",
			env: []corev1.EnvVar{{Name: "CM", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "cm"}, Key: "k",
			}}}},
			getSecret: true,
			wantErr:   "tenant env CM: only valueFrom.secretKeyRef is supported",
		},
		{
			name:      "fieldRef is rejected",
			env:       []corev1.EnvVar{{Name: "POD", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}},
			getSecret: true,
			wantErr:   "tenant env POD: only valueFrom.secretKeyRef is supported",
		},
		{
			name:    "a reference without a secret source is an error",
			env:     []corev1.EnvVar{secretRef("SECRET", "oidc", "client-secret", false)},
			wantErr: `tenant env SECRET: no secret source to resolve secret "oidc"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			var getSecret SecretGetter
			if tt.getSecret {
				getSecret = fakeSecrets(&calls, oidc)
			}
			got, err := ResolveEnvVars(tt.env, getSecret)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("ResolveEnvVars() error = %v, want %q", err, tt.wantErr)
				}
				if got != nil {
					t.Errorf("ResolveEnvVars() = %v on error, want nil", got)
				}
			} else {
				if err != nil {
					t.Fatalf("ResolveEnvVars() error = %v", err)
				}
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("ResolveEnvVars() = %v, want %v", got, tt.want)
				}
			}
			if calls != tt.wantCalls {
				t.Errorf("secret lookups = %d, want %d", calls, tt.wantCalls)
			}
		})
	}
}

func TestReferencedSecrets(t *testing.T) {
	tenant := &miniov2.Tenant{Spec: miniov2.TenantSpec{Env: []corev1.EnvVar{
		{Name: "A", Value: "1"},
		secretRef("S1", "oidc", "k", false),
		secretRef("S2", "oidc", "k2", false),
		secretRef("S3", "other", "k", true),
		{Name: "CM", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{Key: "k"}}},
	}}}
	want := map[string]struct{}{"oidc": {}, "other": {}}
	if got := ReferencedSecrets(tenant); !reflect.DeepEqual(got, want) {
		t.Errorf("ReferencedSecrets() = %v, want %v", got, want)
	}
}

func TestGetFullTenantConfigValueFrom(t *testing.T) {
	configSecret := &corev1.Secret{Data: map[string][]byte{"config.env": []byte(`export MINIO_ROOT_USER="minio"
export MINIO_ROOT_PASSWORD="minio123"
export MINIO_IDENTITY_OPENID_CLIENT_ID="from-config"`)}}
	oidc := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "oidc"},
		Data:       map[string][]byte{"client-secret": []byte("s3cr3t"), "client-id": []byte("from-secret")},
	}
	newTenant := func(env ...corev1.EnvVar) *miniov2.Tenant {
		tenant := &miniov2.Tenant{Spec: miniov2.TenantSpec{Env: env}}
		tenant.EnsureDefaults()
		return tenant
	}

	t.Run("resolved value is written, the tenant is not changed", func(t *testing.T) {
		calls := 0
		tenant := newTenant(secretRef("MINIO_IDENTITY_OPENID_CLIENT_SECRET", "oidc", "client-secret", false))
		got, user, pwd, err := GetFullTenantConfig(tenant, configSecret, fakeSecrets(&calls, oidc))
		if err != nil {
			t.Fatalf("GetFullTenantConfig() error = %v", err)
		}
		if !user || !pwd {
			t.Errorf("root credentials found = %v/%v, want true/true", user, pwd)
		}
		if !strings.Contains(got, "export MINIO_IDENTITY_OPENID_CLIENT_SECRET=\"s3cr3t\"\n") {
			t.Errorf("config.env has no resolved secret:\n%s", got)
		}
		if tenant.Spec.Env[0].ValueFrom == nil || tenant.Spec.Env[0].Value != "" {
			t.Errorf("tenant env was modified: %+v", tenant.Spec.Env[0])
		}
	})

	t.Run("config.env of the configuration secret still wins over a resolved value", func(t *testing.T) {
		calls := 0
		tenant := newTenant(secretRef("MINIO_IDENTITY_OPENID_CLIENT_ID", "oidc", "client-id", false))
		got, _, _, err := GetFullTenantConfig(tenant, configSecret, fakeSecrets(&calls, oidc))
		if err != nil {
			t.Fatalf("GetFullTenantConfig() error = %v", err)
		}
		if !strings.Contains(got, "export MINIO_IDENTITY_OPENID_CLIENT_ID=\"from-config\"\n") || strings.Contains(got, "from-secret") {
			t.Errorf("precedence changed:\n%s", got)
		}
	})

	t.Run("unresolvable reference: error and no content", func(t *testing.T) {
		calls := 0
		tenant := newTenant(secretRef("MINIO_IDENTITY_OPENID_CLIENT_SECRET", "absent", "client-secret", false))
		got, _, _, err := GetFullTenantConfig(tenant, configSecret, fakeSecrets(&calls, oidc))
		if err == nil {
			t.Fatal("GetFullTenantConfig() error = nil, want an error")
		}
		if got != "" {
			t.Errorf("GetFullTenantConfig() content = %q on error, want empty", got)
		}
	})
}
