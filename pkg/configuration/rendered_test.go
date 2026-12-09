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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const rootEnv = "export MINIO_ROOT_USER=\"minio\"\nexport MINIO_ROOT_PASSWORD=\"one\"\n"

func str(s string) *string { return &s }

// renderTenant is a tenant with the configuration Secret t1-env and env.
func renderTenant(env ...corev1.EnvVar) *miniov2.Tenant {
	tenant := &miniov2.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "t1", Namespace: "ns", UID: "uid-t1"},
		Spec: miniov2.TenantSpec{
			Configuration: &corev1.LocalObjectReference{Name: "t1-env"},
			Env:           env,
		},
	}
	tenant.EnsureDefaults()
	return tenant
}

func configSecret(name, configEnv string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Data:       map[string][]byte{"config.env": []byte(configEnv)},
	}
}

func TestCollectSources(t *testing.T) {
	oidc := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "oidc"},
		Data:       map[string][]byte{"client-secret": []byte("s3cr3t")},
	}
	tenant := renderTenant(
		corev1.EnvVar{Name: "MINIO_BROWSER", Value: "off"},
		secretRef("MINIO_IDENTITY_OPENID_CLIENT_SECRET", "oidc", "client-secret", false),
		secretRef("MINIO_IDENTITY_OPENID_CLIENT_ID", "oidc", "client-id", true),
		secretRef("MINIO_X", "absent", "x", true),
	)
	calls := 0
	got, err := CollectSources(tenant, fakeSecrets(&calls, configSecret("t1-env", rootEnv), oidc))
	if err != nil {
		t.Fatal(err)
	}
	want := Sources{
		Configuration: "t1-env",
		ConfigEnv:     rootEnv,
		Values: map[string]*string{
			"oidc/client-secret": str("s3cr3t"),
			"oidc/client-id":     nil,
			"absent/x":           nil,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CollectSources() = %+v, want %+v", got, want)
	}
	if calls != 3 {
		t.Errorf("%d Secret reads, want 3 (each Secret once)", calls)
	}

	// a configuration Secret that does not exist is recorded, not an error
	missing, err := CollectSources(tenant, fakeSecrets(&calls, oidc))
	if err != nil {
		t.Fatal(err)
	}
	if !missing.ConfigurationMissing || missing.Configuration != "t1-env" || missing.ConfigEnv != "" {
		t.Errorf("CollectSources() without the configuration Secret = %+v", missing)
	}
	if _, err := Render(tenant, missing); err == nil || !strings.Contains(err.Error(), "t1-env") {
		t.Errorf("Render() without the configuration Secret: error %v, want one that names it", err)
	}
	unreadable := renderTenant(secretRef("MINIO_Y", "unreadable", "y", true))
	if _, err := CollectSources(unreadable, fakeSecrets(&calls, configSecret("t1-env", rootEnv))); !errors.Is(err, errUnreadable) {
		t.Errorf("CollectSources() error = %v, want the read error", err)
	}
}

func TestHold(t *testing.T) {
	applied := &Sources{
		Configuration: "t1-env",
		ConfigEnv:     "old",
		Values:        map[string]*string{"oidc/secret": str("old"), "opt/key": nil, "gone/key": str("x")},
	}
	fresh := Sources{
		Configuration: "t1-env",
		ConfigEnv:     "new",
		Values:        map[string]*string{"oidc/secret": str("new"), "opt/key": str("created"), "added/key": str("v")},
	}
	want := Sources{
		Configuration: "t1-env",
		ConfigEnv:     "old",
		Values:        map[string]*string{"oidc/secret": str("old"), "opt/key": nil, "added/key": str("v")},
	}
	if got := Hold(applied, fresh, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("Hold() = %+v, want %+v", got, want)
	}

	other := fresh
	other.Configuration = "t1-env-2"
	if got := Hold(applied, other, nil); got.ConfigEnv != "new" {
		t.Errorf("another configuration Secret held its old content: %q", got.ConfigEnv)
	}
	if got := Hold(nil, fresh, nil); !reflect.DeepEqual(got, fresh) {
		t.Errorf("Hold(nil) = %+v, want fresh", got)
	}

	// the configuration Secret is gone: its applied content is held
	gone := Sources{Configuration: "t1-env", ConfigurationMissing: true, Values: fresh.Values}
	if got := Hold(applied, gone, nil); got.ConfigurationMissing || got.ConfigEnv != "old" {
		t.Errorf("Hold() with the configuration Secret gone = %+v, want the applied content", got)
	}
	if got := Hold(nil, gone, nil); !got.ConfigurationMissing {
		t.Errorf("Hold(nil) with the configuration Secret gone = %+v, want it missing", got)
	}
}

func TestRender(t *testing.T) {
	tenant := renderTenant(
		secretRef("MINIO_IDENTITY_OPENID_CLIENT_SECRET", "oidc", "client-secret", false),
		secretRef("MINIO_OPTIONAL", "opt", "key", true),
	)
	sources := Sources{
		Configuration: "t1-env",
		ConfigEnv:     rootEnv,
		Values:        map[string]*string{"oidc/client-secret": str("s3cr3t"), "opt/key": nil},
	}
	got, err := Render(tenant, sources)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.ConfigEnv, "export MINIO_IDENTITY_OPENID_CLIENT_SECRET=\"s3cr3t\"\n") ||
		!strings.Contains(got.ConfigEnv, "export MINIO_ROOT_PASSWORD=\"one\"\n") ||
		strings.Contains(got.ConfigEnv, "MINIO_OPTIONAL") {
		t.Errorf("config.env:\n%s", got.ConfigEnv)
	}
	if len(got.Hash) != 16 {
		t.Errorf("hash %q, want 16 hex digits", got.Hash)
	}
	again, _ := Render(tenant, sources)
	if again != got {
		t.Error("the same sources render differently")
	}

	rotated := sources
	rotated.Values = map[string]*string{"oidc/client-secret": str("rotated"), "opt/key": nil}
	if r, _ := Render(tenant, rotated); r.Hash == got.Hash {
		t.Error("a rotated value keeps the hash")
	}

	missing := sources
	missing.Values = map[string]*string{"oidc/client-secret": nil}
	if _, err := Render(tenant, missing); err == nil {
		t.Error("no error for a required reference without a value")
	}

	noRoot := sources
	noRoot.ConfigEnv = "export MINIO_ROOT_USER=\"minio\"\n"
	if _, err := Render(tenant, noRoot); !errors.Is(err, ErrNoRootCredentials) {
		t.Errorf("Render() error = %v, want ErrNoRootCredentials", err)
	}

	// an empty root user or password is no credential: MinIO does not start
	for _, env := range []string{
		"export MINIO_ROOT_USER=\"minio\"\nexport MINIO_ROOT_PASSWORD=\"\"\n",
		"export MINIO_ROOT_USER=\"\"\nexport MINIO_ROOT_PASSWORD=\"one\"\n",
		"export MINIO_ACCESS_KEY=\"minio\"\nexport MINIO_SECRET_KEY=\"\"\n",
	} {
		empty := sources
		empty.ConfigEnv = env
		if _, err := Render(tenant, empty); !errors.Is(err, ErrNoRootCredentials) {
			t.Errorf("Render(%q) error = %v, want ErrNoRootCredentials", env, err)
		}
	}
}

func TestSourcesSecret(t *testing.T) {
	tenant := renderTenant()
	sources := Sources{Configuration: "t1-env", ConfigEnv: rootEnv, Values: map[string]*string{"opt/key": nil}}
	secret, err := SourcesSecret(tenant, "0123456789abcdef", sources, nil)
	if err != nil {
		t.Fatal(err)
	}
	if secret.Name != "t1-config-sources" || secret.Immutable != nil || !metav1.IsControlledBy(secret, tenant) {
		t.Errorf("secret %s, immutable %v, owner %v", secret.Name, secret.Immutable, secret.OwnerReferences)
	}
	if secret.Annotations[miniov2.RenderedConfigurationLabel] != "0123456789abcdef" ||
		secret.Labels[miniov2.ConfigurationSourcesLabel] != tenant.Name {
		t.Errorf("labels %v, annotations %v", secret.Labels, secret.Annotations)
	}
	if _, ok := secret.Labels[miniov2.RenderedConfigurationLabel]; ok {
		t.Error("it carries the rendered configuration label: the garbage collection would take it")
	}
	back, err := SourcesFromSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*back, sources) {
		t.Errorf("read back %+v, want %+v", *back, sources)
	}
}

// The sources Secret keeps the decision's sources and those of the applied
// hash, one key each; SourcesFor reads either, and the format before note 43.
func TestSourcesFor(t *testing.T) {
	tenant := renderTenant()
	decision := Sources{Configuration: "t1-env", ConfigEnv: rootEnv, Values: map[string]*string{"opt/key": nil}}
	v := "x"
	applied := Sources{Configuration: "t1-env", ConfigEnv: rootEnv, Values: map[string]*string{"opt/key": &v}}
	secret, err := SourcesSecret(tenant, "bbbbbbbbbbbbbbbb", decision, map[string]Sources{"aaaaaaaaaaaaaaaa": applied})
	if err != nil {
		t.Fatal(err)
	}
	for hash, want := range map[string]Sources{"bbbbbbbbbbbbbbbb": decision, "aaaaaaaaaaaaaaaa": applied} {
		got, err := SourcesFor(secret, hash)
		if err != nil || got == nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("SourcesFor(%s) = %+v, %v; want %+v", hash, got, err, want)
		}
	}
	if got, err := SourcesFor(secret, "cccccccccccccccc"); err != nil || got != nil {
		t.Errorf("SourcesFor of a hash it does not keep = %+v, %v; want nil", got, err)
	}
	// written by an Operator before note 43: one entry, its hash in the annotation
	legacy := secret.DeepCopy()
	legacy.Data = map[string][]byte{RenderedSourcesKey: secret.Data[RenderedSourcesKey]}
	if got, err := SourcesFor(legacy, "bbbbbbbbbbbbbbbb"); err != nil || got == nil || !reflect.DeepEqual(*got, decision) {
		t.Errorf("SourcesFor of the old format = %+v, %v", got, err)
	}
	if got, _ := SourcesFor(legacy, "aaaaaaaaaaaaaaaa"); got != nil {
		t.Errorf("the old format gave sources for another hash: %+v", got)
	}
}

func TestDecide(t *testing.T) {
	ref := secretRef("MINIO_IDENTITY_OPENID_CLIENT_SECRET", "oidc", "client-secret", false)
	optional := secretRef("MINIO_OPTIONAL", "opt", "key", true)
	base := renderTenant(ref, optional)
	sources := func(password, clientSecret string, opt *string) Sources {
		return Sources{
			Configuration: "t1-env",
			ConfigEnv:     "export MINIO_ROOT_USER=\"minio\"\nexport MINIO_ROOT_PASSWORD=\"" + password + "\"\n",
			Values:        map[string]*string{"oidc/client-secret": str(clientSecret), "opt/key": opt},
		}
	}
	render := func(tenant *miniov2.Tenant, s Sources) Rendered {
		r, err := Render(tenant, s)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	applied := sources("one", "a", nil)
	rotated := sources("two", "a", nil)
	withLiteral := renderTenant(ref, optional, corev1.EnvVar{Name: "MINIO_BROWSER", Value: "off"})
	withNewRef := renderTenant(ref, optional, secretRef("MINIO_NEW", "new", "key", false))
	freshNewRef := sources("one", "a", nil)
	freshNewRef.Values["new/key"] = str("n")
	comment := applied
	comment.ConfigEnv = "# a comment\n" + applied.ConfigEnv
	broken := sources("two", "a", nil)
	broken.Values["oidc/client-secret"] = nil
	deleted := Sources{Configuration: "t1-env", ConfigurationMissing: true, Values: applied.Values}
	madeRequired := renderTenant(ref, secretRef("MINIO_OPTIONAL", "opt", "key", false))

	tests := []struct {
		name        string
		tenant      *miniov2.Tenant
		applied     *Sources
		fresh       Sources
		confirmed   string
		want        Sources // the sources of the decision's configuration
		wantPending *Sources
		pendingErr  bool
	}{
		{name: "first render", tenant: base, applied: nil, fresh: applied, want: applied},
		{name: "nothing changed", tenant: base, applied: &applied, fresh: applied, want: applied},
		{name: "Secret rotated: held, pending", tenant: base, applied: &applied, fresh: rotated, want: applied, wantPending: &rotated},
		{name: "Secret rotated, confirmed", tenant: base, applied: &applied, fresh: rotated, confirmed: render(base, rotated).Hash, want: rotated},
		{name: "Secret rotated, another hash confirmed", tenant: base, applied: &applied, fresh: rotated, confirmed: render(base, applied).Hash, want: applied, wantPending: &rotated},
		{name: "valueFrom value rotated: held, pending", tenant: base, applied: &applied, fresh: sources("one", "b", nil), want: applied, wantPending: func() *Sources { s := sources("one", "b", nil); return &s }()},
		{name: "Tenant change while a rotation waits: applied with the held values", tenant: withLiteral, applied: &applied, fresh: rotated, want: applied, wantPending: &rotated},
		{name: "new reference in the Tenant: at once", tenant: withNewRef, applied: &applied, fresh: freshNewRef, want: freshNewRef},
		{name: "optional Secret created later: held, pending", tenant: base, applied: &applied, fresh: sources("one", "a", str("x")), want: applied, wantPending: func() *Sources { s := sources("one", "a", str("x")); return &s }()},
		{name: "a comment only: same configuration, nothing pending", tenant: base, applied: &applied, fresh: comment, want: comment},
		{name: "rotation leaves a required value out: held, reported", tenant: base, applied: &applied, fresh: broken, want: applied, pendingErr: true},
		{name: "configuration Secret deleted: held, reported", tenant: base, applied: &applied, fresh: deleted, want: applied, pendingErr: true},
		{name: "configuration Secret deleted, a Tenant change: applied with the held content", tenant: withLiteral, applied: &applied, fresh: deleted, want: applied, pendingErr: true},
		// the optional reference made required is a change of the Tenant: the
		// held absence of its key is not held against the key that exists now
		{name: "optional reference made required, its key there now: at once", tenant: madeRequired, applied: &applied, fresh: sources("one", "a", str("x")), want: sources("one", "a", str("x"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Decide(tt.tenant, tt.applied, tt.fresh, tt.confirmed)
			if err != nil {
				t.Fatalf("Decide() error = %v", err)
			}
			if want := render(tt.tenant, tt.want); got.Rendered != want {
				t.Errorf("rendered %s, want %s", got.Rendered.Hash, want.Hash)
			}
			if r := render(tt.tenant, got.Sources); r != got.Rendered {
				t.Error("the decision's sources do not render its configuration")
			}
			wantPending := ""
			if tt.wantPending != nil {
				wantPending = render(tt.tenant, *tt.wantPending).Hash
			}
			if got.Pending != wantPending {
				t.Errorf("pending %q, want %q", got.Pending, wantPending)
			}
			if (got.PendingError != nil) != tt.pendingErr {
				t.Errorf("pending error %v, want an error: %v", got.PendingError, tt.pendingErr)
			}
		})
	}

	if _, err := Decide(base, nil, broken, ""); err == nil {
		t.Error("first render of a broken configuration: no error")
	}
	if _, err := Decide(base, nil, deleted, ""); err == nil {
		t.Error("first render without the configuration Secret: no error")
	}
	// made required while its key is still missing: an error that says what
	// is missing, not a bare "not found" of an existing Secret
	_, err := Decide(madeRequired, &applied, applied, "")
	if err == nil || !strings.Contains(err.Error(), `secret "opt" does not exist or has none of the keys spec.env refers to`) {
		t.Errorf("optional reference made required, its key missing: error %v", err)
	}
	noRoot := applied
	noRoot.ConfigEnv = ""
	if _, err := Decide(base, &noRoot, noRoot, ""); err == nil {
		t.Error("held configuration that does not render: no error")
	}
}

func TestRenderedSecret(t *testing.T) {
	tenant := renderTenant()
	decision, err := Decide(tenant, nil, Sources{Configuration: "t1-env", ConfigEnv: rootEnv}, "")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := RenderedSecret(tenant, decision)
	if err != nil {
		t.Fatal(err)
	}
	if secret.Name != "t1-config-"+decision.Rendered.Hash || secret.Namespace != "ns" {
		t.Errorf("secret %s/%s", secret.Namespace, secret.Name)
	}
	if secret.Immutable == nil || !*secret.Immutable {
		t.Error("secret not immutable")
	}
	if secret.Labels[miniov2.TenantLabel] != "t1" || secret.Labels[miniov2.RenderedConfigurationLabel] != decision.Rendered.Hash {
		t.Errorf("labels %v", secret.Labels)
	}
	if len(secret.OwnerReferences) != 1 || secret.OwnerReferences[0].UID != "uid-t1" {
		t.Errorf("owner references %v", secret.OwnerReferences)
	}
	if string(secret.Data[RenderedConfigKey]) != decision.Rendered.ConfigEnv {
		t.Error("config.env differs from the decision")
	}
	sources, err := SourcesFromSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*sources, decision.Sources) {
		t.Errorf("sources %+v, want %+v", *sources, decision.Sources)
	}

	delete(secret.Data, RenderedSourcesKey)
	if _, err := SourcesFromSecret(secret); err == nil {
		t.Error("no error for a Secret without sources")
	}
}
