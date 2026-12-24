PWD := $(shell pwd)
ifeq '${CI}' 'true'
VERSION ?= dev
else
VERSION ?= $(shell git describe --tags)
VERSIONV ?= $(shell git describe --tags | sed 's,v,,g')
endif
TAG ?= "minio/operator:$(VERSION)"
SHA ?= $(shell git rev-parse --short HEAD)
LDFLAGS ?= "-s -w -X github.com/minio/operator/pkg.ReleaseTag=$(VERSIONV) -X github.com/minio/operator/pkg.Version=$(VERSION) -X github.com/minio/operator/pkg.ShortCommitID=$(SHA)"
GOPATH := $(shell go env GOPATH)
GOARCH := $(shell go env GOARCH)
GOOS := $(shell go env GOOS)

HELM_HOME=helm/operator
HELM_TEMPLATES=$(HELM_HOME)/templates

KUSTOMIZE_HOME=resources
KUSTOMIZE_CRDS=$(KUSTOMIZE_HOME)/base/crds/

# The default images the CRD reference names ({minio-image}, {kes-image}) are
# the Operator's: make regen-crd-docs writes them over the placeholders
# DefaultMinIOImage and DefaultKESImage of docs/templates/asciidoctor/gv_list.tpl.
CRD_DOCS_CONSTANTS=pkg/apis/minio.min.io/v2/constants.go
CRD_DOCS_MINIO_IMAGE=$(shell sed -n 's/^const DefaultMinIOImage = "\(.*\)"$$/\1/p' $(CRD_DOCS_CONSTANTS))
CRD_DOCS_KES_IMAGE=$(shell sed -n 's/^const DefaultKESImage = "\(.*\)"$$/\1/p' $(CRD_DOCS_CONSTANTS))

# The CRD reference generator; a new version changes docs/*_crd.adoc, which
# CI checks against the types (.github/crd-check.py, fork note 69).
CRD_REF_DOCS_VERSION=v0.3.0
# The CRD manifest generator; a new version changes the CRDs in
# resources/base/crds and helm/operator/templates, which CI checks against the
# types (.github/crd-check.py, fork note 82).
CONTROLLER_GEN_VERSION=v0.17.2
# The CRD manifests: Kustomize copies in KUSTOMIZE_CRDS, Helm copies in
# HELM_TEMPLATES.
CRDS=minio.min.io_tenants sts.min.io_policybindings


all: build

getdeps:
	@echo "Checking dependencies"
	@mkdir -p ${GOPATH}/bin
	@echo "Installing golangci-lint" && \
		go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 && \
		echo "Installing govulncheck" && \
		go install golang.org/x/vuln/cmd/govulncheck@v1.10.0 &&\
		echo "installing gopls" && \
		go install golang.org/x/tools/gopls@latest

verify: getdeps govet lint

binary:
	@CGO_ENABLED=0 GOOS=linux go build -trimpath --ldflags $(LDFLAGS) -o minio-operator ./cmd/operator

operator: binary

docker: operator
	@docker buildx build --no-cache --load --platform linux/$(GOARCH) -t $(TAG) .

build: regen-crd verify operator docker

install: all

lint: getdeps
	@echo "Running $@ check"
	@GO111MODULE=on ${GOPATH}/bin/golangci-lint run --timeout=5m --config ./.golangci.yml

govet:
	@go vet ./...

gotest:
	@go test -race ./...

vulncheck:
	@${GOPATH}/bin/govulncheck ./...

clean:
	@echo "Cleaning up all the generated files"
	@find . -name '*.test' | xargs rm -fv
	@find . -name '*~' | xargs rm -fv
	@find . -name '*.zip' | xargs rm -fv
	@rm -rf dist/

regen-crd:
	@go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)
	@${GOPATH}/bin/controller-gen crd:maxDescLen=0,generateEmbeddedObjectMeta=true webhook paths="./..." output:crd:artifacts:config=$(KUSTOMIZE_CRDS)
	@# The Helm copy installs only with operator.installCRDs and in the release
	@# namespace.
	@for crd in $(CRDS); do \
		{ \
			echo '{{ if .Values.operator.installCRDs }}'; \
			sed 's#namespace: minio-operator#namespace: {{ .Release.Namespace }}#g' $(KUSTOMIZE_CRDS)$$crd.yaml; \
			echo '{{ end }}'; \
		} > $(HELM_TEMPLATES)/$$crd.yaml; \
	done

regen-crd-docs:
	@test -n "$(CRD_DOCS_MINIO_IMAGE)" && test -n "$(CRD_DOCS_KES_IMAGE)" || { echo "no DefaultMinIOImage or DefaultKESImage in $(CRD_DOCS_CONSTANTS)" >&2; exit 1; }
	@echo "Installing crd-ref-docs" && GO111MODULE=on go install github.com/elastic/crd-ref-docs@$(CRD_REF_DOCS_VERSION)
	@${GOPATH}/bin/crd-ref-docs --source-path=./pkg/apis/minio.min.io/v2  --config=docs/templates/config.yaml --renderer=asciidoctor --output-path=docs/tenant_crd.adoc --templates-dir=docs/templates/asciidoctor/
	@${GOPATH}/bin/crd-ref-docs --source-path=./pkg/apis/sts.min.io/v1beta1  --config=docs/templates/config.yaml --renderer=asciidoctor --output-path=docs/policybinding_crd.adoc --templates-dir=docs/templates/asciidoctor/
	@for adoc in docs/tenant_crd.adoc docs/policybinding_crd.adoc; do \
		sed -e 's#\[DefaultMinIOImage\]$$#[$(CRD_DOCS_MINIO_IMAGE)]#' -e 's#\[DefaultKESImage\]$$#[$(CRD_DOCS_KES_IMAGE)]#' $$adoc > $$adoc.tmp && mv $$adoc.tmp $$adoc; \
	done

generate-code:
	@./k8s/update-codegen.sh

helm-reindex:
	@echo "Re-indexing helm chart release"
	@./helm-reindex.sh

update-versions:
	@./release.sh --release-sidecar=$(RELEASE_SIDECAR)

release: update-versions generate-code regen-crd regen-crd-docs
	@git add .

apply-gofmt:
	@echo "Applying gofmt to all generated an existing files"
	@GO111MODULE=on gofmt -w .

