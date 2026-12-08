#!/usr/bin/env bash
# Copyright (C) 2022, MinIO, Inc.
#
# This code is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License, version 3,
# as published by the Free Software Foundation.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License, version 3,
# along with this program.  If not, see <http://www.gnu.org/licenses/>

source "${GITHUB_WORKSPACE}/shared-functions/shared-code.sh" # This is common.sh for k8s tests across multiple repos.

## this enables :dev tag for minio/operator container image.
CI="true"
export CI
ARCH=`{ case "$(uname -m)" in "x86_64") echo -n "amd64";; "aarch64") echo -n "arm64";; *) echo -n "$(uname -m)";; esac; }`
OS=$(uname | awk '{print tolower($0)}')

DEV_TEST=$OPERATOR_DEV_TEST

# The MinIO server and client the tests run. Upstream no longer publishes
# them: quay.io/minio/minio and quay.io/minio/mc answer 401, docker.io/minio/*
# is denied, dl.min.io answers 410. The tests use the releases of the forks
# this Operator is maintained for, aursu/minio and aursu/mc.
TEST_MINIO_REPOSITORY="${TEST_MINIO_REPOSITORY:-ghcr.io/aursu/minio}"
TEST_MINIO_TAG="${TEST_MINIO_TAG:-RELEASE.2026-12-01T11-12-05Z.aursu.7}"
TEST_MINIO_IMAGE="${TEST_MINIO_REPOSITORY}:${TEST_MINIO_TAG}"
TEST_MC_RELEASE="${TEST_MC_RELEASE:-RELEASE.2026-12-01T13-56-00Z.aursu.4}"
TEST_MC_IMAGE="${TEST_MC_IMAGE:-ghcr.io/aursu/mc:${TEST_MC_RELEASE}}"
# sha256 of mc-linux-amd64 in that release (its mc-linux-amd64.sha256sum).
TEST_MC_LINUX_AMD64_SHA256="f00b4cc4b71570e6054ef498581beeba7572305b6b8ecf5e06a4684498ca676f"
# The upstream Operator release the upgrade test starts from. Upstream is
# archived, so this is its last release for good.
UPSTREAM_OPERATOR_RELEASE="7.1.1"

# Set OPERATOR_DEV_TEST to skip downloading these dependencies
if [[ -z "${DEV_TEST}" ]]; then
  ## Make sure to install things if not present already
  sudo curl -#L "https://dl.k8s.io/release/v1.30.10/bin/$OS/$ARCH/kubectl" -o /usr/local/bin/kubectl

  sudo chmod +x /usr/local/bin/kubectl

  # Only the linux-amd64 checksum is pinned: CI runs there; elsewhere set
  # OPERATOR_DEV_TEST and bring your own mc.
  if [[ "${OS}-${ARCH}" != "linux-amd64" ]]; then
    echo "common.sh: mc is pinned for linux-amd64 only; set OPERATOR_DEV_TEST" >&2
    exit 1
  fi
  sudo curl -fsSL "https://github.com/aursu/mc/releases/download/${TEST_MC_RELEASE}/mc-linux-amd64" -o /usr/local/bin/mc
  echo "${TEST_MC_LINUX_AMD64_SHA256}  /usr/local/bin/mc" | sha256sum -c - || exit 1
  sudo chmod +x /usr/local/bin/mc

  ## Install yq
  sudo wget -qO /usr/local/bin/yq https://github.com/mikefarah/yq/releases/latest/download/yq_${OS}_${ARCH}
  sudo chmod a+x /usr/local/bin/yq
fi

yell() { echo "$0: $*" >&2; }

die() {
  yell "$*"
  (kind delete cluster || true) && exit 111
}

try() { "$@" || die "cannot $*"; }

# usage: print_tenant_diagnostics <namespace> <pod-label-selector>
# Prints why a Tenant's pods are not ready: the scripts' waits only say
# "timed out".
function print_tenant_diagnostics() {
  local pod
  echo "#### Tenant diagnostics: namespace $1, pods $2"
  kubectl -n "$1" get tenants -o wide
  kubectl -n "$1" get pods -o wide
  kubectl -n "$1" describe pods -l "$2"
  kubectl -n "$1" get events --sort-by=.lastTimestamp | tail -60
  for pod in $(kubectl -n "$1" get pods -l "$2" -o name); do
    echo "#### logs of $pod"
    kubectl -n "$1" logs "$pod" --all-containers --prefix --tail=80
    kubectl -n "$1" logs "$pod" --all-containers --prefix --previous --tail=40 2>/dev/null
  done
  echo "#### operator logs"
  kubectl -n minio-operator logs deployment/minio-operator --tail=100
  echo "#### nodes and kube-system"
  kubectl get nodes -o wide
  kubectl -n kube-system get pods -o wide
  kubectl -n kube-system logs -l k8s-app=kube-proxy --prefix --tail=30
}

# usage: apply_with_test_images <kustomization-dir>
# Applies a kustomization with the test images: the Tenant's MinIO image
# and any container that runs mc (minio/mc, quay.io/minio/mc).
function apply_with_test_images() {
  local rendered
  rendered=$(mktemp)
  try kubectl kustomize "$1" -o "$rendered"
  try yq -i e "(select(.kind == \"Tenant\").spec.image) = \"${TEST_MINIO_IMAGE}\"" "$rendered"
  try yq -i e "(.. | select(tag == \"!!map\" and has(\"image\")) | select(.image | test(\"^(quay.io/|docker.io/)?minio/mc(:.*)?$\")) | .image) = \"${TEST_MC_IMAGE}\"" "$rendered"
  try kubectl apply -f "$rendered"
  rm -f "$rendered"
}

# usage: raise_inotify_limits
# kind's known issue: the nodes' kube-proxy, kubelet and containers share the
# host's inotify limits. With five nodes the runner's 128 instances run out
# and a kube-proxy fails ("fsnotify watcher init: too many open files"), which
# leaves its node without routes to the service IPs. Raised to the values
# kind documents; never lowered.
function raise_inotify_limits() {
  local setting name wanted current
  for setting in fs.inotify.max_user_instances=512 fs.inotify.max_user_watches=524288; do
    name=${setting%=*}
    wanted=${setting#*=}
    current=$(sysctl -n "$name")
    if [ "$current" -lt "$wanted" ]; then
      try sudo sysctl -w "$setting"
    fi
  done
}

function setup_kind() {
  echo "setup_kind():"
  # Only on the CI runner: with OPERATOR_DEV_TEST the host is not ours to change.
  if [[ -z "${DEV_TEST}" ]]; then
    raise_inotify_limits
  fi
  sysctl fs.inotify.max_user_instances fs.inotify.max_user_watches
  if [ "$TEST_FLOOR" = "true" ]; then
    try kind create cluster --config "${SCRIPT_DIR}/kind-config-floor.yaml"
  else
    try kind create cluster --config "${SCRIPT_DIR}/kind-config.yaml"
  fi
  # kind returns while the nodes are still NotReady; wait for them and for
  # the system pods (kube-proxy, CNI, DNS) before the tests use the cluster.
  try kubectl wait --for=condition=Ready nodes --all --timeout=180s
  try kubectl -n kube-system wait --for=condition=Ready pods --all --timeout=180s
  echo "Kind is ready"
  try kubectl get nodes
}

# Function Intended to Test cert-manager for Tenant's certificate.
function install_cert_manager() {
    # https://cert-manager.io/docs/installation/
    try kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/v1.13.2/cert-manager.yaml

    echo "Wait until cert-manager pods are running:"
    try kubectl wait -n cert-manager --for=condition=ready pod -l app=cert-manager --timeout=120s
    try kubectl wait -n cert-manager --for=condition=ready pod -l app=cainjector --timeout=120s
    try kubectl wait -n cert-manager --for=condition=ready pod -l app=webhook --timeout=120s
}

# removes the pool from the provided tenant.
# usage: remove_decommissioned_pool <tenant-name> <tenant-ns>
function remove_decommissioned_pool() {

    TENANT_NAME=$1
    NAMESPACE=$2

    # While there is a conflict, let's retry
    RESULT=1
    while [ "$RESULT" == "1" ]; do
        sleep 10 # wait for new tenant spec to be ready
        get_tenant_spec "$TENANT_NAME" "$NAMESPACE"
        # modify it
        yq eval 'del(.spec.pools[0])' ~/tenant.yaml >~/new-tenant.yaml
        # replace it
        RESULT=$(kubectl_replace ~/new-tenant.yaml)
    done

}

# waits for n resources to come up.
# usage: wait_for_n_resources <namespace> <label-selector> <no-of-resources>
function wait_for_n_resources() {
    NUMBER_OF_RESOURCES=$3
    waitdone=0
    totalwait=0
    DEFAULT_WAIT_TIME=300 # 300 SECONDS
    if [ -z "$4" ]; then
        echo "No requested waiting time hence using default value"
    else
        echo "Requested specific waiting time"
        DEFAULT_WAIT_TIME=$4
    fi
    echo "* Waiting for ${NUMBER_OF_RESOURCES} pods to come up; wait_time: ${DEFAULT_WAIT_TIME};"
    command_to_wait="kubectl -n $1 get pods --field-selector=status.phase=Running --no-headers --ignore-not-found=true"
    if [ "$2" ]; then
        command_to_wait="kubectl -n $1 get pods --field-selector=status.phase=Running --no-headers --ignore-not-found=true -l $2"
    fi
    echo "* Waiting on: $command_to_wait"

    while true; do
        # xargs to trim whitespaces from bash variable.
        waitdone=$($command_to_wait | wc -l | xargs)

        echo " "
        echo " "
        echo "##############################"
        echo "To show visibility in all pods"
        echo "##############################"
        kubectl get pods -A
        echo " "
        echo " "
        echo " "

        if [ "$waitdone" -ne 0 ]; then
            if [ "$NUMBER_OF_RESOURCES" == "$waitdone" ]; then
                break
            fi
        fi
        sleep 5
        totalwait=$((totalwait + 10))
        if [ "$totalwait" -gt "$DEFAULT_WAIT_TIME" ]; then
            echo "* Unable to get resource after 10 minutes, exiting."
            try false
        fi
    done
}

# waits for n tenant pods to come up.
# usage: wait_for_n_tenant_pods <no-of-resources> <tenant-ns> <tenant-name>
function wait_for_n_tenant_pods() {
    NUMBER_OF_RESOURCES=$1
    NAMESPACE=$2
    TENANT_NAME=$3
    echo "wait_for_n_tenant_pods(): * Waiting for ${NUMBER_OF_RESOURCES} '${TENANT_NAME}' tenant pods in ${NAMESPACE} namespace"
    wait_for_n_resources "$NAMESPACE" "v1.min.io/tenant=$TENANT_NAME" "$NUMBER_OF_RESOURCES" 600
    echo "Waiting for the tenant pods to be ready (5m timeout)"
    try kubectl wait --namespace "$NAMESPACE" \
        --for=condition=ready pod \
        --selector v1.min.io/tenant="$TENANT_NAME" \
        --timeout=600s
}

# copies the script to the pod.
# usage: copy_script_to_pod <script> <pod-name>
function copy_script_to_pod() {
    SCRIPT=$1   # Example: mirror-script.sh
    POD_NAME=$2 # Example: ubuntu-pod
    echo -e "\n\n"
    echo "Copy script to pod"
    echo "From:"
    echo "${GITHUB_WORKSPACE}/testing/$SCRIPT"
    echo "To:"
    echo "/root/$SCRIPT"
    echo "In pod:"
    echo "$POD_NAME"
    echo -e "\n\n"
    kubectl cp "${GITHUB_WORKSPACE}/testing/$SCRIPT" "$POD_NAME":"/root/$SCRIPT"
}

# executes the provided script inside the pod.
# usage: execute_pod_script <script> <pod-name>
function execute_pod_script() {
    # Objective: Execute a script in a pod.
    POD_NAME=$2
    SCRIPT_NAME=$1
    echo -e "\n\n"
    echo "##############################"
    echo "#                            #"
    echo "# Execute pod's script       #"
    echo "#                            #"
    echo "##############################"
    echo "* File: common.sh"
    echo "* Function: execute_pod_script()"
    echo "* Script: ${SCRIPT_NAME}"
    echo "* Pod: ${POD_NAME}"
    copy_script_to_pod "$SCRIPT_NAME" "$POD_NAME"
    kubectl exec "$POD_NAME" -- /bin/bash -c "chmod 755 /root/$SCRIPT_NAME; export MC_HOT_FIX_REL=${MC_ENTERPRISE_TEST_WITH_HOTFIX_VERSION}; export MC_VER=${MC_VERSION}; source /root/$SCRIPT_NAME"
    echo -e "\n\n"
}

# usage: install_minio
function install_minio() {
    echo -e "\n\n"
    echo "################"
    echo "Installing MinIO"
    echo "################"
    echo ""
    rm -rf /usr/local/bin/minio
    rm -rf ~/minio-installation
    mkdir ~/minio-installation
    cd ~/minio-installation || exit

    DOWNLOAD_NAME="archive/minio.${MINIO_VERSION}"
    MINIO_RELEASE_TYPE="release"
    if [ -n "${MINIO_ENTERPRISE_TEST_WITH_HOTFIX_VERSION}" ] && [ -n "${MINIO_VERSION}" ]; then
        MINIO_RELEASE_TYPE="hotfixes"
    fi

    if [ "${MINIO_VERSION}" == "latest" ] || [ -z "${MINIO_VERSION}" ]; then
        DOWNLOAD_NAME="minio"
    fi

    RESULT=$(uname -a | grep Darwin | grep -c arm64 | awk -F' ' '{print $1}')
    if [ "$RESULT" == "1" ]; then
        curl --progress-bar -o minio https://dl.min.io/server/minio/"${MINIO_RELEASE_TYPE}"/darwin-amd64/"${DOWNLOAD_NAME}"
    fi
    RESULT=$(uname -a | grep Linux | grep -c x86_64 | awk -F' ' '{print $1}')
    if [ "$RESULT" == "1" ]; then
        wget -O minio https://dl.min.io/server/minio/"${MINIO_RELEASE_TYPE}"/linux-amd64/"${DOWNLOAD_NAME}"
    fi
    chmod +x minio
    mv minio /usr/local/bin/minio || sudo mv minio /usr/local/bin/minio
    minio --version
}

# usage: install_mc
function install_mc() {
    rm -rf /usr/local/bin/mc
    rm -rf ~/mc-installation
    mkdir ~/mc-installation
    cd ~/mc-installation || exit

    DOWNLOAD_NAME="archive/mc.${MC_VERSION}"
    MC_RELEASE_TYPE="release"
    if [ -n "${MC_ENTERPRISE_TEST_WITH_HOTFIX_VERSION}" ] && [ -n "${MC_VERSION}" ]; then
        MC_RELEASE_TYPE="hotfixes"
    fi

    if [ "${MC_VERSION}" == "latest" ] || [ -z "${MC_VERSION}" ]; then
        DOWNLOAD_NAME="mc"
    fi

    RESULT=$(uname -a | grep Darwin | grep -c arm64 | awk -F' ' '{print $1}')
    if [ "$RESULT" == "1" ]; then
        curl --progress-bar -o mc https://dl.min.io/client/mc/"${MC_RELEASE_TYPE}"/darwin-amd64/"${DOWNLOAD_NAME}"
    fi
    RESULT=$(uname -a | grep Linux | grep -c x86_64 | awk -F' ' '{print $1}')
    if [ "$RESULT" == "1" ]; then
        wget -O mc https://dl.min.io/client/mc/"${MC_RELEASE_TYPE}"/linux-amd64/"${DOWNLOAD_NAME}"
    fi
    chmod +x mc
    mv mc /usr/local/bin/mc || sudo mv mc /usr/local/bin/mc
    mc --version
}

# usage: get_minio_image_name <version>
function get_minio_image_name() {
  ### NOTE: DON'T PUT ECHO IN BETWEEN BECAUSE THAT IS WHAT WE RETURN AT THE END OF THE FUNCTION
  VERSION=$1
  IMG="quay.io/minio/minio:${VERSION}"
  if [[ "${VERSION}" == *"hotfix"* ]]; then
    IMG="docker.io/minio/minio:${VERSION}"
  fi
  echo "${IMG}"
}

# usage: setup_testbed
function setup_testbed() {
    echo "setup_testbed():"
    DEPLOYMENT_TYPE=$1
    case ${DEPLOYMENT_TYPE} in
    baremetal)
        install_minio
        install_mc
        ;;
    distributed)
        destroy_kind
        setup_kind
        install_operator ""
        load_kind_images
        deploy_debug_pod
        ;;
    *)
        echo "unknown"
        ;;
    esac
}

# usage: get_latest_minio_version
function get_latest_minio_version() {
    version=$(curl -sL https://api.github.com/repos/minio/minio/tags | jq -r '.[1].name')
    echo "$version"
}

# installs the tenant with the provided parameter values.
# usage: install_tenant_with_minio_version <tenant-type> <tenant-name> <tenant-ns> <tenant-storage-class> <tenant-per-volume-size>
function install_tenant_with_minio_version() {
    TENANT_TYPE=$1
    TENANT_NAME=$2
    NS=$3
    TENANT_SC=$4
    echo "TENANT_SC: ${TENANT_SC}"
    TENANT_VOLUME_SIZE=$5
    echo "TENANT_VOLUME_SIZE: ${TENANT_VOLUME_SIZE}"
    TENANT_YAML="${TENANT_NAME}".yaml
    echo "TENANT_YAML: ${TENANT_YAML}"
    VER=$(get_latest_minio_version)
    echo "VER: ${VER}"
    IMG=$(get_minio_image_name "${VER}")
    echo "IMG: ${IMG}"

    echo "================================================================"
    echo "Installing MinIO Tenant"
    echo "================================================================"
    echo
    echo "TYPE: ${TENANT_TYPE}"
    echo "NAME: ${TENANT_NAME}"
    echo "NS:   ${NS}"

    echo "install_tenant_with_minio_version(): kustomize build github..."
    kustomize build github.com/minio/operator/examples/kustomization/"${TENANT_TYPE}" >"${TENANT_YAML}"
    sed -i "s/tenant-lite/${NS}/g" "${TENANT_YAML}"
    sed -i "s/tenant-tiny/${NS}/g" "${TENANT_YAML}"
    sed -i "s/myminio/${TENANT_NAME}/g" "${TENANT_YAML}"
    yq -i e "select(.kind == \"Tenant\").spec.image = \"${IMG}\"" "${TENANT_YAML}"

    echo " "
    echo " "
    echo " "
    echo "######################"
    echo "To display tenant spec"
    echo "######################"
    yq '.spec' "${TENANT_YAML}"
    echo " "
    echo " "
    echo " "

    if [ "${TENANT_SC}" ]; then
        echo "SC:   ${TENANT_SC}"
        yq -i e "select(.kind == \"Tenant\").spec.pools[].volumeClaimTemplate.spec.storageClassName = \"${TENANT_SC}\"" "${TENANT_YAML}"
    fi

    if [ "${TENANT_VOLUME_SIZE}" ]; then
        echo "PER_VOLUME_SIZE: ${TENANT_VOLUME_SIZE}"
        yq -i e "select(.kind == \"Tenant\").spec.pools[].volumeClaimTemplate.spec.resources.requests.storage = \"${TENANT_VOLUME_SIZE}\"" "${TENANT_YAML}"
    fi

    echo "install_tenant_with_minio_version(): kubectl apply -f..."
    kubectl apply -f "${TENANT_YAML}"
    rm -f "${TENANT_NAME}".yaml

    echo "install_tenant_with_minio_version(): sleep 10..."
    sleep 10
}

# checks if the tenant is ready by creating an alias.
# usage: verify_tenant_is_ready
function verify_tenant_is_ready() {
    echo -e "\n\n"
    echo "* Checking if the tenant is ready"
    execute_pod_script create-alias.sh ubuntu-pod
    check_script_result "default" "ubuntu-pod" "create-alias.log"
    echo -e "\n\n"
}

# To get the Tenant Spec from a particular namespace
# usage: get_tenant_spec <tenant-name> <tenant-ns>
function get_tenant_spec() {
    kubectl get tenants.minio.min.io "$1" -n "$2" -o yaml >~/tenant.yaml
}

# To replace an object and return 1 if it failed due to a conflict otherwise returns zero.
# usage: kubectl_replace <file>
function kubectl_replace() {
    # if the object has been modified then
    # please apply your changes to the latest version
    kubectl replace -f "$1" >>~/kubectl-replace.log 2>&1
    # if Conflict in kubectl-replace.log then return error for code to perform change again with new tenant.
    RESULT=$(grep -c Conflict ~/kubectl-replace.log | awk -F' ' '{print $1}')
    echo "$RESULT"
}

# installs the tenant with 2 pools.
# usage: install_decommission_tenant <tenant-type> <tenant-ns> <tenant-name>
function install_decommission_tenant() {
    echo "* Installing tenant to test decommission"
    TENANT_TYPE=$1
    NAMESPACE=$2
    TENANT_NAME=$3
    NUMBER_OF_RESOURCES=4
    echo "install_decommission_tenant(): Calling install_tenant_with_minio_version"
    install_tenant_with_minio_version "$TENANT_TYPE" "$TENANT_NAME" "$NAMESPACE" "" ""

    echo "install_decommission_tenant(): Calling wait_for_n_tenant_pods"
    wait_for_n_tenant_pods $NUMBER_OF_RESOURCES "$NAMESPACE" "$TENANT_NAME"

    echo "install_decommission_tenant(): Calling verify_tenant_is_ready"
    verify_tenant_is_ready

    NAMESPACE=$2 # Re-set NAMESPACE as script execution within debug pod would have set it to default
    echo "* Adding another pool to ${TENANT_NAME} tenant to test decommissioning"
    # While there is a conflict, let's retry
    RESULT=1
    while [ "$RESULT" == "1" ]; do
        sleep 10 # wait for new tenant spec to be ready
        get_tenant_spec "$TENANT_NAME" "${NAMESPACE}"
        # modify it
        yq '.spec.pools += {"name": "pool-1", "servers": 4, "volumesPerServer": 2, "volumeClaimTemplate": { "metadata": { "name": "data"  }, "spec": { "accessModes": ["ReadWriteOnce"], "resources": { "requests": { "storage": "2Gi"  } }  } }}' ~/tenant.yaml >~/new-tenant.yaml
        # replace it
        RESULT=$(kubectl_replace ~/new-tenant.yaml)
    done

    NUMBER_OF_RESOURCES=8
    wait_for_n_tenant_pods $NUMBER_OF_RESOURCES "$NAMESPACE" "$TENANT_NAME"

    verify_tenant_is_ready
}

# usage: read_script_result <namespace> <pod-name> >file>
function read_script_result() {
    NAMESPACE=$1
    POD_NAME=$2
    FILE=$3
    rm -f "$FILE"
    kubectl cp "$NAMESPACE"/"$POD_NAME":"$FILE" "$FILE"
    grep "script passed" <"$FILE"
}

# usage: teardown <deployment-type> <data-dir> <minio-server-pid>
function teardown() {
    echo "Cleanup..."
    DEPLOYMENT_TYPE=$1
    DATA_DIR=$2
    case ${DEPLOYMENT_TYPE} in
    baremetal)
        # Stop minio server instance
        pkill -9 minio
        # Remove data dir (if any)
        rm -fr "${DATA_DIR}"
        ;;
    distributed)
        # Destroy kind cluster
        destroy_kind
        ;;
    *)
        echo "unknown"
        ;;
    esac
}

# usage: check_script_result <namespace> <pod-name> <log-file-name>
function check_script_result() {
    # Manual testing: read_script_result default ubuntu-pod decommission.log
    NAMESPACE=$1 # Example: default
    POD_NAME=$2  # Example: ubuntu-pod
    LOG_NAME=$3  # Example: decommission.log
    echo "NAMESPACE: ${NAMESPACE}"
    echo "POD_NAME: ${POD_NAME}"
    echo "LOG_NAME: ${LOG_NAME}"
    RESULT=$(read_script_result "$NAMESPACE" "$POD_NAME" "$LOG_NAME")
    echo "RESULT: $RESULT"
    if [ "$RESULT" == "script passed" ]; then
        echo "Test Passed"
    else
        echo "#####################################################################"
        echo " "
        echo " "
        echo "Test Failed"
        echo " "
        echo " "
        echo "#####################################################################"
        exit 1
    fi
}

# deploys a debug pod in default namespace.
# usage: deploy_debug_pod
function deploy_debug_pod() {
    # https://downey.io/notes/dev/ubuntu-sleep-pod-yaml/
    echo "* Creating a Simple Kubernetes Debug Pod"
    kubectl apply -f "${GITHUB_WORKSPACE}/testing/configurations/debug-pod.yaml"
    wait_for_resource default ubuntu app
    kubectl -n default get pods -l app=ubuntu --no-headers
    echo "* Waiting for the ubuntu pod"
    sleep 20
    try kubectl wait --namespace default \
        --for=condition=ready pod \
        --selector=app=ubuntu \
        --timeout=60s
    execute_pod_script install-mc.sh ubuntu-pod
    check_script_result default ubuntu-pod install-mc.log
}

# usage: get_latest_operator_version
function get_latest_operator_version() {
  ### NOTE: DON'T PUT ECHO IN BETWEEN BECAUSE THAT IS WHAT WE RETURN AT THE END OF THE FUNCTION
  version=$(curl -sL https://api.github.com/repos/minio/operator/tags | jq -r '.[0].name')
  echo "$version"
}


# usage: load_kind_image <image>
function load_kind_image() {
  echo "load_kind_image():"
  echo "* Loading image ${1}"
  try docker pull "$1"
  try kind load docker-image "$1"
}

# usage: load_kind_images
function load_kind_images() {
    echo "load_kind_images():"
    MINIO_RELEASE=$(get_minio_image_name "latest")
    echo "MINIO_RELEASE: ${MINIO_RELEASE}"
    load_kind_image "$MINIO_RELEASE"
}

function create_restricted_namespace() {
kubectl apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: "$1"
  labels:
    pod-security.kubernetes.io/enforce: restricted
    pod-security.kubernetes.io/enforce-version: latest
    pod-security.kubernetes.io/audit: restricted
    pod-security.kubernetes.io/audit-version: latest
    pod-security.kubernetes.io/warn: restricted
    pod-security.kubernetes.io/warn-version: latest
EOF
}

# usage: build_operator_images
# Builds the Operator and sidecar images of the working tree as a release is
# built (Dockerfile.release, linux/amd64): minio/operator:noop and
# minio/operator-sidecar:noop. The CI's Kind jobs load the images the
# workflow built once instead (TEST_OPERATOR_IMAGES_LOADED=true).
function build_operator_images() {
  echo "build_operator_images():"
  local tree="${SCRIPT_DIR}/.."
  try docker build -f "${tree}/Dockerfile.release" --target operator -t minio/operator:noop "$tree"
  try docker build -f "${tree}/Dockerfile.release" --target sidecar -t minio/operator-sidecar:noop "$tree"
}

function install_operator() {
  echo "install_operator():"
  TAG=minio/operator:noop
  SIDECAR_TAG=minio/operator-sidecar:noop
  if [ "${TEST_OPERATOR_IMAGES_LOADED:-}" = "true" ]; then
    echo "Using ${TAG} and ${SIDECAR_TAG} loaded by the workflow"
  else
    build_operator_images
  fi
  try kind load docker-image "$TAG"
  try kind load docker-image "$SIDECAR_TAG"

  if [ "$1" = "helm" ]; then

    echo "Change the version accordingly for image to be found within the cluster"
    yq -i '.operator.image.repository = "minio/operator"' "${SCRIPT_DIR}/../helm/operator/values.yaml"
    yq -i '.operator.image.tag = "noop"' "${SCRIPT_DIR}/../helm/operator/values.yaml"
    yq -i '.operator.sidecarImage.repository = "minio/operator-sidecar"' "${SCRIPT_DIR}/../helm/operator/values.yaml"
    yq -i '.operator.sidecarImage.tag = "noop"' "${SCRIPT_DIR}/../helm/operator/values.yaml"

    try helm lint "${SCRIPT_DIR}/../helm/operator" --debug
    try helm template operator --namespace minio-operator --create-namespace "${SCRIPT_DIR}/../helm/operator" --debug

    echo "Installing Current Operator via HELM"
    create_restricted_namespace minio-operator
    helm install \
      --namespace minio-operator \
      minio-operator ./helm/operator
  elif [ "$1" = "sts" ]; then
    echo "Installing Current Operator with sts enabled"
    try kubectl apply -k "${SCRIPT_DIR}/../testing/sts/operator"
    try kubectl -n minio-operator set env deployment/minio-operator OPERATOR_SIDECAR_IMAGE="$SIDECAR_TAG"
    try kubectl -n minio-operator rollout status deployment/minio-operator
  elif [ "$1" = "certmanager" ]; then
    echo "Installing Current Operator with certmanager"
    try kubectl apply -k "${SCRIPT_DIR}/../testing/certmanager/operator"
  else
    echo "Installing Current Operator"
    echo "When coming from the upgrade test, the operator is already installed."
    operator_deployment=$(kubectl get deployment minio-operator -n minio-operator | grep -c minio-operator)
    echo "Check whether we should reinstall it or simply change the images."
    if [ "$operator_deployment" != 1 ]; then
        echo "operator is not installed, will be installed"
        try kubectl apply -k "${SCRIPT_DIR}/../resources" # we maintain just one spot, no new overlays
    else
        echo "Operator is not re-installed as is already installed"
    fi

    # and then we change the images, no need to have more overlays in different folders.
    try kubectl -n minio-operator set image deployment/minio-operator minio-operator="$TAG"
    try kubectl -n minio-operator set env deployment/minio-operator OPERATOR_SIDECAR_IMAGE="$SIDECAR_TAG"
    try kubectl -n minio-operator rollout status deployment/minio-operator
  fi

  kubectl get ns

  kubectl -n minio-operator get deployments
  kubectl -n minio-operator get pods

  echo "Waiting for Operator Pods to come online (2m timeout)"
  # Not `kubectl wait pod --selector`: after an image change the old pods
  # still match the selector, and one deleted during the wait fails it
  # (NotFound). The rollout waits for the new replicas and for the old ones
  # to go.
  try kubectl -n minio-operator rollout status deployment/minio-operator --timeout=120s

  echo "start - get data to verify proper image is being used"
  kubectl get pods --namespace minio-operator
  kubectl describe pods -n minio-operator | grep Image
  echo "end - get data to verify proper image is being used"
}

function install_operator_version() {
  # Obtain release
  # No GitHub API lookup of the latest release: unauthenticated runners get
  # rate limited, and the version came back as "null".
  version="${1:-$UPSTREAM_OPERATOR_RELEASE}"
  echo "Target operator release: $version"

  # Initialize the MinIO Kubernetes Operator
  kubectl apply -k github.com/minio/operator/resources/\?ref=v"$version"


  # Reusing the wait for both, Kustomize and Helm
  echo "Waiting for k8s api"
  sleep 10

  kubectl get ns

  kubectl -n minio-operator get deployments
  kubectl -n minio-operator get pods

  echo "Waiting for Operator Pods to come online (2m timeout)"
  # Not `kubectl wait pod --selector`: after an image change the old pods
  # still match the selector, and one deleted during the wait fails it
  # (NotFound). The rollout waits for the new replicas and for the old ones
  # to go.
  try kubectl -n minio-operator rollout status deployment/minio-operator --timeout=120s

  echo "start - get data to verify proper image is being used"
  kubectl get pods --namespace minio-operator
  kubectl describe pods -n minio-operator | grep Image
  echo "end - get data to verify proper image is being used"
}

function destroy_kind() {
  # To allow the execution without killing the cluster at the end of the test
  # Use below statement to automatically test and kill cluster at the end:
  # `unset OPERATOR_DEV_TEST`
  # Use below statement to test and keep cluster alive at the end!:
  # `export OPERATOR_DEV_TEST="ON"`
  echo "destroy_kind():"
  if [[ -z "${DEV_TEST}" ]]; then
    echo "Cluster not destroyed due to manual testing"
  else
    kind delete cluster
  fi
}

# usage: check_informer_bookmarks <tenant-namespace> <tenant-name>
# Fails the test when an informer of the Operator or of the tenant's sidecars
# never syncs: client-go's streaming list then logs "event bookmark expired"
# every 10 s (fork/notes/13-pod-informer-watchlist.md,
# fork/notes/16-ci-release-versions-bookmarks.md). Called once the tenant is
# Initialized, so the Operator has run for well over 10 s.
function check_informer_bookmarks() {
  local found pod
  found=$(
    for pod in $(kubectl -n minio-operator get pods -o name); do
      kubectl -n minio-operator logs "$pod" --all-containers --prefix
    done 2>&1 | grep 'event bookmark expired'
    for pod in $(kubectl -n "$1" get pods -l "v1.min.io/tenant=$2" -o name); do
      kubectl -n "$1" logs "$pod" -c sidecar --prefix
    done 2>&1 | grep 'event bookmark expired'
  ) || true
  if [[ -n $found ]]; then
    echo "$found" | head -n 5
    die "an informer did not sync (event bookmark expired)"
  fi
  echo "check_informer_bookmarks(): no informer waiting for its bookmark"
}

# usage: wait_pool_settled <namespace> <statefulset> <tenant>
# No restart in progress. RollingUpdate: kubectl rollout status. OnDelete
# (the Operator restarts the pods, fork note 25; rollout status refuses that
# strategy): every replica updated and Ready, and the tenant's
# status.restart, when there is one, Done.
function wait_pool_settled() {
  local strategy phase
  strategy=$(kubectl -n "$1" get sts "$2" -o jsonpath='{.spec.updateStrategy.type}')
  if [ "$strategy" != "OnDelete" ]; then
    try kubectl -n "$1" rollout status "sts/$2"
    return
  fi
  for _ in $(seq 1 150); do
    if kubectl -n "$1" get sts "$2" -o json | jq -e '.status.observedGeneration == .metadata.generation and
        (.status.updatedReplicas // 0) == .spec.replicas and (.status.readyReplicas // 0) == .spec.replicas' >/dev/null; then
      phase=$(kubectl -n "$1" get tenants.minio.min.io "$3" -o jsonpath='{.status.restart.phase}')
      if [ -z "$phase" ] || [ "$phase" = "Done" ]; then
        echo "StatefulSet $2: every replica updated and Ready; restart: ${phase:-none}"
        return
      fi
    fi
    sleep 2
  done
  kubectl -n "$1" get sts "$2" -o jsonpath='{.status}{"\n"}'
  kubectl -n "$1" get tenants.minio.min.io "$3" -o jsonpath='{.status.restart}{"\n"}'
  die "StatefulSet $2 did not settle"
}

function check_tenant_status() {
  # Check MinIO is accessible
  # $1 namespace
  # $2 tenant name
  # $3 metadata.app field value (optional)
  # $4 "helm", means it's testing helm tenant (optional)

  key=v1.min.io/tenant
  value=$2
  if [ $# -ge 3 ]; then
    key=app
    value=$3
  fi

  # wait_resource_status exits on a timeout; the subshell keeps the script
  # alive to print why.
  if ! (wait_resource_status $1 Tenant $2 600); then
    print_tenant_diagnostics "$1" "v1.min.io/tenant=$2"
    die "tenant $2 in $1 got no status"
  fi

  wait_for_resource $1 $value $key

  echo "Waiting for tenant to be Initialized"

  condition=jsonpath='{.status.currentState}'=Initialized
  selector="metadata.name=$2"
  if ! wait_for_resource_field_selector "$1" tenant $condition "$selector" 1200s; then
    print_tenant_diagnostics "$1" "v1.min.io/tenant=$2"
    die "tenant $2 in $1 was not initialized"
  fi

  check_informer_bookmarks "$1" "$2"

  if [ $# -ge 4 ]; then
    echo "Fourth argument provided, then get secrets from helm"
    USER=$(kubectl get secret myminio-secret -o jsonpath="{.data.accesskey}" | base64 --decode)
    PASSWORD=$(kubectl get secret myminio-secret -o jsonpath="{.data.secretkey}" | base64 --decode)
  else
    echo "No fourth argument provided, using default USER and PASSWORD"
    TENANT_CONFIG_SECRET=$(kubectl -n $1 get tenants.minio.min.io $2 -o jsonpath="{.spec.configuration.name}")
    USER=$(kubectl -n $1 get secrets "$TENANT_CONFIG_SECRET" -o go-template='{{index .data "config.env"|base64decode }}' | grep 'export MINIO_ROOT_USER="' | sed -e 's/export MINIO_ROOT_USER="//g' | sed -e 's/"//g')
    PASSWORD=$(kubectl -n $1 get secrets "$TENANT_CONFIG_SECRET" -o go-template='{{index .data "config.env"|base64decode }}' | grep 'export MINIO_ROOT_PASSWORD="' | sed -e 's/export MINIO_ROOT_PASSWORD="//g' | sed -e 's/"//g')
  fi

  if [ $# -ge 4 ]; then
    # make sure no rollout is happening
    wait_pool_settled "$1" myminio-pool-0 myminio
  else
    # make sure no rollout is happening
    wait_pool_settled "$1" "$2-pool-0" "$2"
  fi

  echo "Tenant is created successfully, proceeding to validate 'mc admin info minio/'"

  try kubectl get pods --namespace $1

  if [ "$4" = "helm" ]; then
    # File: operator/helm/tenant/values.yaml
    # Content: s3.bucketDNS: false
    echo "In helm values by default bucketDNS.s3 is disabled, skipping mc validation on helm test"
  elif [ "$4" = "certmanager" ]; then
    echo "Running mc admin info pod for tenant-certmanager-ca-tls secret..."
    yq e ".spec.containers[0].image = \"${TEST_MC_IMAGE}\"" "${SCRIPT_DIR}/certmanager/mc-admin-info-pod.yaml" | try kubectl apply -f -
    sleep 10
    echo "Wait to mc admin info minio/"
    try kubectl wait --for=jsonpath="{.status.phase}=Succeeded" --timeout=10m pod/admin-mc --namespace tenant-certmanager

    # Retrieve the logs
    kubectl logs admin-mc -n tenant-certmanager

		echo "removing the admin-mc pod"
	  try kubectl delete pod admin-mc -n tenant-certmanager

  else
    try kubectl run --restart=Never admin-mc --image "${TEST_MC_IMAGE}" \
      --env="MC_HOST_minio=https://${USER}:${PASSWORD}@minio.${1}.svc.cluster.local" \
      --command -- bash -c "until (mc admin info minio/ ); do echo 'waiting... for 5secs' && sleep 5; done"
    sleep 10
    echo "Wait to mc admin info minio/"
    try kubectl wait --for=jsonpath="{.status.phase}=Succeeded" --timeout=10m pod/admin-mc --namespace default

    # Retrieve the logs
    kubectl logs admin-mc

		echo "removing the admin-mc pod"
		try kubectl delete pod admin-mc

  fi

  echo "Done."
}

# To install tenant with cert-manager from our example provided.
function install_cert_manager_tenant() {

    echo "Install cert-manager tenant from our example:"
    apply_with_test_images "${SCRIPT_DIR}/../examples/kustomization/tenant-certmanager"

    echo "Wait until tenant-certmanager-tls secret is generated by cert-manager..."
    while ! kubectl get secret tenant-certmanager-ca-tls --namespace tenant-certmanager
    do
      echo "Waiting for my secret. Current secrets are:"
      kubectl get secrets -n tenant-certmanager
      sleep 1
    done

    # https://github.com/minio/operator/blob/master/docs/cert-manager.md
    echo "# Pass the CA cert to our Operator to trust the tenant:"
    echo "## First get the CA from cert-manager secret..."
    try kubectl get secrets -n tenant-certmanager tenant-certmanager-ca-tls -o=jsonpath='{.data.ca\.crt}' | base64 -d > public.crt
    echo "## Then create the secret in operator's namespace..."
    try kubectl create secret generic operator-ca-tls-tenant-certmanager --from-file=public.crt -n minio-operator
    echo "## Finally restart minio operator pods to catch up and trust tenant..."
    try kubectl rollout restart deployment.apps/minio-operator -n minio-operator

}

# Install tenant function is being used by deploy-tenant and check-prometheus
function install_tenant() {
  # Check if we are going to install helm, latest in this branch or a particular version
  if [ "$1" = "helm" ]; then
    echo "Installing tenant from Helm"
    echo "This test is intended for helm only not for KES, there is another kes test, so let's remove KES here"
    yq -i eval 'del(.tenant.kes)' "${SCRIPT_DIR}/../helm/tenant/values.yaml"

    try helm lint "${SCRIPT_DIR}/../helm/tenant" --debug
    try helm template operator --namespace minio-operator --create-namespace "${SCRIPT_DIR}/../helm/tenant" --debug

    namespace=default
    key=v1.min.io/tenant
    value=myminio
    create_restricted_namespace $namespace
    try helm install --namespace $namespace \
       --set tenant.poolsMetadata.labels.app=minio \
       --set tenant.image.repository="${TEST_MINIO_REPOSITORY}" \
       --set tenant.image.tag="${TEST_MINIO_TAG}" \
      tenant ./helm/tenant
  elif [ "$1" = "logs" ]; then
    namespace="tenant-lite"
    key=v1.min.io/tenant
    value=myminio
    echo "Installing lite tenant from current branch"

    apply_with_test_images "${SCRIPT_DIR}/../testing/tenant-logs"
  elif [ "$1" = "prometheus" ]; then
    namespace="tenant-lite"
    key=v1.min.io/tenant
    value=myminio
    echo "Installing lite tenant from current branch"

    apply_with_test_images "${SCRIPT_DIR}/../testing/tenant-prometheus"
  elif [ "$1" = "policy-binding" ]; then
    namespace="minio-tenant-1"
    key=v1.min.io/tenant
    value=myminio
    echo "Installing policyBinding tenant from current branch"

    apply_with_test_images "${SCRIPT_DIR}/../examples/kustomization/sts-example/tenant"
  elif [ -e $1 ]; then
    namespace="tenant-lite"
    key=v1.min.io/tenant
    value=myminio
    echo "Installing lite tenant from current branch"

    apply_with_test_images "${SCRIPT_DIR}/../testing/tenant"
  else
    namespace="tenant-lite"
    key=v1.min.io/tenant
    value=myminio
    echo "Installing lite tenant for version $1"

    try kubectl apply -k "github.com/minio/operator/testing/tenant\?ref\=$1"
  fi

  echo "Waiting for the tenant statefulset, this indicates the tenant is being fulfilled"
  echo $namespace
  echo $value
  echo $key
  wait_for_resource $namespace $value $key

  echo "Waiting for tenant pods to come online (5m timeout)"
  if ! kubectl wait --namespace $namespace \
    --for=condition=ready pod \
    --selector $key=$value \
    --timeout=300s; then
    print_tenant_diagnostics "$namespace" "$key=$value"
    die "tenant pods in $namespace did not become ready"
  fi

  echo "Build passes basic tenant creation"

}

function setup_sts_bucket() {
  echo "Installing setup bucket job"
  apply_with_test_images "${SCRIPT_DIR}/../examples/kustomization/sts-example/sample-data"
  namespace="minio-tenant-1"
  condition="condition=Complete"
  selector="metadata.name=setup-bucket"
  try wait_for_resource_field_selector $namespace job $condition $selector "600s"
  echo "Installing setup bucket job: DONE"
}

function install_sts_client() {
  echo "Installing sts client job for $1"
  # Definition of the sdk and client to test

  OLDIFS=$IFS
  IFS="-"; declare -a CLIENTARR=($1)
  sdk="${CLIENTARR[0]}-${CLIENTARR[1]}"
  lang="${CLIENTARR[2]}"
  makefiletarget="${CLIENTARR[0]}${CLIENTARR[1]}$lang"
  IFS=$OLDIFS

  # Build and load client images
  echo "Building docker image for miniodev/operator-sts-example:$1"
  try cd "${SCRIPT_DIR}/../examples/kustomization/sts-example/sample-clients" && try make "${makefiletarget}"
  try kind load docker-image "miniodev/operator-sts-example:$1"

  client_namespace="sts-client"
  tenant_namespace="minio-tenant-1"

  if [ $# -ge 2 ]; then
    if [ "$2" = "cm" ]; then
      echo "Setting up certmanager CA secret"
      # When certmanager issues the certificates, we copy the certificate to a secret in the client namespace
      try kubectl get secrets -n $tenant_namespace tenant-certmanager-tls -o=jsonpath='{.data.ca\.crt}' | base64 -d > ca.crt
      try kubectl create secret generic tenant-certmanager-tls --from-file=ca.crt -n $client_namespace
    fi
  fi

  echo "creating client $1"
  try kubectl apply -k "${SCRIPT_DIR}/../examples/kustomization/sts-example/sample-clients/$sdk/$lang"
  condition="condition=Complete"
  selector="metadata.name=sts-client-example-$sdk-$lang-job"
  try wait_for_resource_field_selector $client_namespace job $condition $selector 600s
  echo "Installing sts client job for $1: DONE"
}

# Port forward
function port_forward() {
  namespace=$1
  tenant=$2
  svc=$3
  localport=$4

  totalwait=0
  echo 'Validating tenant pods are ready to serve'
  for pod in `kubectl --namespace $namespace --selector=v1.min.io/tenant=$tenant get pod -o json |  jq '.items[] | select(.metadata.name|contains("'$tenant'"))| .metadata.name' | sed 's/"//g'`; do
    while true; do
      if kubectl --namespace $namespace -c minio logs pod/$pod | grep --quiet 'All MinIO sub-systems initialized successfully'; then
        echo "$pod is ready to serve" && break
      fi
      sleep 5
      totalwait=$((totalwait + 5))
      if [ "$totalwait" -gt 305 ]; then
        echo "Unable to validate pod $pod after 5 minutes, exiting."
        try false
      fi
    done
  done

  echo "Killing any current port-forward"
  for pid in $(lsof -i :$localport | awk '{print $2}' | uniq | grep -o '[0-9]*')
  do
    if [ -n "$pid" ]
    then
      kill -9 $pid
      echo "Killed previous port-forward process using port $localport: $pid"
    fi
  done

  echo "Establishing port-forward"
  kubectl port-forward service/$svc -n $namespace $localport &

  echo 'start - wait for port-forward to be completed'
  sleep 15
  echo 'end - wait for port-forward to be completed'
}

# usage: wait_config_env_value <namespace> <pod> <variable> <value>
# Waits until the pod's config.env exports the variable with the value. The
# file is read with cat (the server image has no grep) and searched here.
function wait_config_env_value() {
  local namespace=$1 pod=$2 variable=$3 value=$4 content="" line=""
  for _ in $(seq 1 60); do
    content=$(kubectl -n "$namespace" exec "$pod" -c minio -- cat /tmp/minio/config.env 2>&1 || true)
    line=$(printf '%s\n' "$content" | grep "^export ${variable}=" || true)
    if [ "$line" = "export ${variable}=\"${value}\"" ]; then
      echo "config.env of $pod: $variable = $value"
      return 0
    fi
    sleep 2
  done
  echo "config.env of $pod: '${line}', expected the value '${value}'"
  echo "last read of config.env (variable names only):"
  printf '%s\n' "$content" | sed -E 's/=.*/=.../'
  die "config.env of $pod does not carry $variable"
}

# usage: point_env_reference <namespace> <tenant> <variable> <secret>
# Points the tenant env variable's secretKeyRef at another Secret.
function point_env_reference() {
  local namespace=$1 tenant=$2 variable=$3 secret=$4 index
  index=$(kubectl -n "$namespace" get tenant "$tenant" -o json | jq --arg v "$variable" '.spec.env | map(.name) | index($v)')
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "[{\"op\":\"replace\",\"path\":\"/spec/env/${index}/valueFrom/secretKeyRef/name\",\"value\":\"${secret}\"}]"
}

# usage: wait_sidecar_refusal <namespace> <pod> <secret>
# Waits until the pod's sidecar has refused to rebuild config.env because
# the Secret is missing.
function wait_sidecar_refusal() {
  local namespace=$1 pod=$2 secret=$3
  for _ in $(seq 1 60); do
    if kubectl -n "$namespace" logs "$pod" -c sidecar | grep -q "secret \"${secret}\""; then
      echo "the sidecar of $pod refused the reference to ${secret}"
      return 0
    fi
    sleep 2
  done
  die "the sidecar of $pod did not refuse the reference to ${secret}"
}

# usage: wait_init_container_failure <namespace> <pod> <tenant>
# Waits until the pod's init container has exited with status 1.
function wait_init_container_failure() {
  local namespace=$1 pod=$2 tenant=$3 codes=""
  for _ in $(seq 1 90); do
    codes=$(kubectl -n "$namespace" get pod "$pod" -o jsonpath='{.status.initContainerStatuses[0].lastState.terminated.exitCode} {.status.initContainerStatuses[0].state.terminated.exitCode}' 2>/dev/null || true)
    if [[ " $codes " == *" 1 "* ]]; then
      echo "the init container of $pod exited with status 1"
      return 0
    fi
    sleep 2
  done
  print_tenant_diagnostics "$namespace" "v1.min.io/tenant=$tenant"
  die "the init container of $pod did not exit with status 1 (exit codes: '${codes}')"
}

# usage: tenant_resource_version <namespace> <tenant>
function tenant_resource_version() {
  kubectl -n "$1" get tenant "$2" -o jsonpath='{.metadata.resourceVersion}'
}

# usage: wait_tenant_settled <namespace> <tenant>
# Waits until the Tenant's resourceVersion has not changed for 20 seconds:
# the Operator has finished updating it after a change.
function wait_tenant_settled() {
  local namespace=$1 tenant=$2 last current quiet=0
  last=$(tenant_resource_version "$namespace" "$tenant")
  for _ in $(seq 1 90); do
    sleep 2
    current=$(tenant_resource_version "$namespace" "$tenant")
    if [ "$current" = "$last" ]; then
      quiet=$((quiet + 2))
      [ "$quiet" -lt 20 ] || return 0
    else
      last=$current
      quiet=0
    fi
  done
  die "Tenant $tenant kept changing for three minutes"
}

# usage: check_secret_creation_reaches_pods <namespace> <tenant> <variable> <pod>...
# Points the variable at a Secret that does not exist yet, waits until every
# sidecar has refused it and the Tenant has settled, then creates the Secret.
# Passes only if every pod got the value while the Tenant's resourceVersion
# stayed the same: then nothing but the Secret's creation can have brought
# it (a Tenant update makes every sidecar rebuild config.env as well). A
# Tenant update during the wait makes the attempt inconclusive; three are
# tried.
function check_secret_creation_reaches_pods() {
  local namespace=$1 tenant=$2 variable=$3 attempt secret value before after pod arrived
  shift 3
  for attempt in 1 2 3; do
    secret="env-valuefrom-later-${attempt}"
    value="later-value-${attempt}"
    point_env_reference "$namespace" "$tenant" "$variable" "$secret"
    for pod in "$@"; do
      wait_sidecar_refusal "$namespace" "$pod" "$secret"
    done
    wait_tenant_settled "$namespace" "$tenant"
    before=$(tenant_resource_version "$namespace" "$tenant")
    try kubectl -n "$namespace" create secret generic "$secret" --from-literal=value="$value"
    arrived=yes
    for pod in "$@"; do
      config_env_value_within "$namespace" "$pod" "$variable" "$value" 60 || arrived=no
    done
    after=$(tenant_resource_version "$namespace" "$tenant")
    if [ "$before" != "$after" ]; then
      echo "attempt ${attempt}: the Tenant changed (${before} -> ${after}) while waiting; inconclusive"
      continue
    fi
    if [ "$arrived" = yes ]; then
      echo "attempt ${attempt}: the Secret's creation alone brought the value to $*"
      return 0
    fi
    die "the value of ${secret}, created after the reference, did not reach every running pod"
  done
  die "three attempts were inconclusive: the Tenant changed during each"
}

# usage: config_env_value_within <namespace> <pod> <variable> <value> <seconds>
# Returns 0 if the pod's config.env exports the variable with the value
# within the given time, 1 otherwise.
function config_env_value_within() {
  local namespace=$1 pod=$2 variable=$3 value=$4 seconds=$5 content
  for _ in $(seq 1 $((seconds / 2))); do
    content=$(kubectl -n "$namespace" exec "$pod" -c minio -- cat /tmp/minio/config.env 2>&1 || true)
    if printf '%s\n' "$content" | grep -qx "export ${variable}=\"${value}\""; then
      echo "config.env of $pod: $variable = $value"
      return 0
    fi
    sleep 2
  done
  echo "config.env of $pod: no $variable = $value after ${seconds}s"
  return 1
}

# usage: check_tenant_env_valuefrom <namespace> <tenant>
# A tenant env variable taken from a Secret (valueFrom.secretKeyRef):
#   1. its value reaches config.env;
#   2. a changed Secret is written again;
#   3. a reference to a missing Secret keeps the last good config.env;
#   4. running pods get the value once that Secret is created, while the
#      Tenant stays unchanged (see check_secret_creation_reaches_pods);
#   5. a new pod stops in its init container while its reference cannot be
#      resolved, and starts once the Secret exists.
function check_tenant_env_valuefrom() {
  local namespace=$1 tenant=$2 variable=TEST_ENV_VALUEFROM
  local first="$2-pool-0-0" second="$2-pool-0-1"
  echo "check_tenant_env_valuefrom():"

  echo "* 1. the value of a Secret reaches config.env"
  try kubectl -n "$namespace" create secret generic env-valuefrom --from-literal=value=first-value
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "[{\"op\":\"add\",\"path\":\"/spec/env/-\",\"value\":{\"name\":\"${variable}\",\"valueFrom\":{\"secretKeyRef\":{\"name\":\"env-valuefrom\",\"key\":\"value\"}}}}]"
  wait_config_env_value "$namespace" "$first" "$variable" first-value

  echo "* 2. a changed Secret is written again"
  kubectl -n "$namespace" create secret generic env-valuefrom --from-literal=value=second-value --dry-run=client -o yaml | try kubectl apply -f -
  wait_config_env_value "$namespace" "$first" "$variable" second-value
  wait_config_env_value "$namespace" "$second" "$variable" second-value

  echo "* 3. a reference to a missing Secret keeps the last good config.env"
  point_env_reference "$namespace" "$tenant" "$variable" env-valuefrom-absent
  wait_sidecar_refusal "$namespace" "$first" env-valuefrom-absent
  wait_sidecar_refusal "$namespace" "$second" env-valuefrom-absent
  wait_config_env_value "$namespace" "$first" "$variable" second-value

  echo "* 4. running pods get the value of the Secret created after the reference"
  check_secret_creation_reaches_pods "$namespace" "$tenant" "$variable" "$first" "$second"

  echo "* 5. a new pod stops in its init container until the Secret exists"
  point_env_reference "$namespace" "$tenant" "$variable" env-valuefrom-missing
  wait_sidecar_refusal "$namespace" "$first" env-valuefrom-missing
  try kubectl -n "$namespace" delete pod "$first" --wait=true
  wait_init_container_failure "$namespace" "$first" "$tenant"
  kubectl -n "$namespace" logs "$first" -c validate-arguments --previous 2>/dev/null | grep "$variable" ||
    kubectl -n "$namespace" logs "$first" -c validate-arguments | grep "$variable" ||
    die "the init container's log does not name $variable"
  try kubectl -n "$namespace" create secret generic env-valuefrom-missing --from-literal=value=fourth-value
  if ! kubectl -n "$namespace" wait --for=condition=ready pod "$first" --timeout=360s; then
    print_tenant_diagnostics "$namespace" "v1.min.io/tenant=$tenant"
    die "$first did not start after the Secret was created"
  fi
  wait_config_env_value "$namespace" "$first" "$variable" fourth-value
  echo "check_tenant_env_valuefrom(): passed"
}

# maxUnavailable, minAvailable, unhealthyPodEvictionPolicy and owner kind of a budget
function pdb_spec() {
  kubectl -n "$1" get pdb "$2" -o \
    jsonpath='{.spec.maxUnavailable}/{.spec.minAvailable}/{.spec.unhealthyPodEvictionPolicy}/{.metadata.ownerReferences[0].kind}' 2>/dev/null
}

# usage: wait_pdb_spec <namespace> <budget> <expected pdb_spec> <seconds>
function wait_pdb_spec() {
  local _
  for _ in $(seq 1 "$4"); do
    if [[ $(pdb_spec "$1" "$2") == "$3" ]]; then
      echo "wait_pdb_spec(): $2 is $3"
      return 0
    fi
    sleep 1
  done
  kubectl -n "$1" get pdb -o yaml
  die "budget $2 is '$(pdb_spec "$1" "$2")', want '$3'"
}

# usage: wait_pdb_allowed <namespace> <budget> <disruptionsAllowed> <seconds>
function wait_pdb_allowed() {
  local _
  for _ in $(seq 1 "$4"); do
    if [[ $(kubectl -n "$1" get pdb "$2" -o jsonpath='{.status.disruptionsAllowed}') == "$3" ]]; then
      echo "wait_pdb_allowed(): $2 allows $3"
      return 0
    fi
    sleep 1
  done
  kubectl -n "$1" get pdb "$2" -o yaml
  die "budget $2 does not allow $3 disruptions"
}

# an eviction of a pod through the API, not carried out (dryRun)
# usage: evict_dry_run <namespace> <pod>
function evict_dry_run() {
  printf '{"apiVersion": "policy/v1", "kind": "Eviction", "metadata": {"name": "%s", "namespace": "%s"}}' "$2" "$1" |
    kubectl create --raw "/api/v1/namespaces/$1/pods/$2/eviction?dryRun=All" -f -
}

# usage: wait_sts_ready <namespace> <statefulset> <seconds>
function wait_sts_ready() {
  local _
  for _ in $(seq 1 "$3"); do
    if [[ $(kubectl -n "$1" get statefulset "$2" -o jsonpath='{.status.readyReplicas}/{.spec.replicas}') =~ ^([0-9]+)/([0-9]+)$ ]] &&
      [[ ${BASH_REMATCH[1]} == "${BASH_REMATCH[2]}" ]]; then
      echo "wait_sts_ready(): $2 ${BASH_REMATCH[1]}/${BASH_REMATCH[2]} ready"
      return 0
    fi
    sleep 1
  done
  kubectl -n "$1" get pods -o wide
  die "statefulset $2 not ready"
}

# The pool's PodDisruptionBudget (fork note 19), on tenant-lite (4 servers x 2
# drives, one set of 8, EC:2: one server may be away):
# - off by default (the Operator is installed without OPERATOR_POOL_DISRUPTION_BUDGETS);
# - on for the tenant by its annotation: maxUnavailable 1, owned by the Tenant;
# - a budget as the upstream Operator v6 left it (minAvailable) taken over on a
#   real API server;
# - an eviction allowed while all pods are Ready;
# - a server kept away (its node cordoned, its pod Pending: its drives offline):
#   the budget goes to 0 and an eviction is refused by it;
# - "disabled" deletes the budget although the tenant is not green.
# usage: check_pool_disruption_budgets <namespace> <tenant>
function check_pool_disruption_budgets() {
  local pdb="$2-pool-0" sts="$2-pool-0" node out _
  echo "check_pool_disruption_budgets(): $1/$pdb"

  echo "off by default: no budget once the health check has seen the tenant"
  for _ in $(seq 1 300); do
    [[ $(kubectl -n "$1" get tenant "$2" -o jsonpath='{.status.healthStatus}') == green ]] && break
    sleep 1
  done
  [[ $(kubectl -n "$1" get tenant "$2" -o jsonpath='{.status.healthStatus}') == green ]] ||
    die "tenant $2 not green"
  if kubectl -n "$1" get pdb "$pdb" >/dev/null 2>&1; then
    die "budget $pdb exists although the budgets are off by default"
  fi

  echo "on for the tenant by its annotation"
  try kubectl -n "$1" annotate tenant "$2" v1.min.io/pdb=enabled --overwrite
  # the health check runs every second while the tenant is not green
  try kubectl -n "$1" delete pod "$2-pool-0-0" --wait=true
  wait_pdb_spec "$1" "$pdb" "1///Tenant" 300
  wait_sts_ready "$1" "$sts" 300

  echo "the budget as v6 left it: minAvailable"
  try kubectl -n "$1" patch pdb "$pdb" --type=json -p '[
    {"op": "remove", "path": "/spec/maxUnavailable"},
    {"op": "add", "path": "/spec/minAvailable", "value": 3}]'
  pdb_spec "$1" "$pdb"
  echo
  try kubectl -n "$1" delete pod "$2-pool-0-0" --wait=true
  wait_pdb_spec "$1" "$pdb" "1///Tenant" 300
  wait_sts_ready "$1" "$sts" 300

  echo "an eviction while all pods are Ready: allowed"
  wait_pdb_allowed "$1" "$pdb" 1 120
  evict_dry_run "$1" "$2-pool-0-1" || die "eviction of $2-pool-0-1 refused with all pods Ready"

  echo "a server kept away: its node cordoned, its pod deleted (Pending, its volumes are on that node)"
  node=$(kubectl -n "$1" get pod "$2-pool-0-0" -o jsonpath='{.spec.nodeName}')
  try kubectl cordon "$node"
  try kubectl -n "$1" delete pod "$2-pool-0-0" --wait=true
  wait_pdb_spec "$1" "$pdb" "0///Tenant" 180
  wait_pdb_allowed "$1" "$pdb" 0 60
  if out=$(evict_dry_run "$1" "$2-pool-0-1" 2>&1); then
    die "eviction of $2-pool-0-1 allowed while $2-pool-0-0 is away"
  fi
  if ! echo "$out" | grep -q -i 'disruption budget'; then
    echo "$out"
    die "eviction of $2-pool-0-1 refused, but not by the disruption budget"
  fi
  echo "refused by the budget"

  echo "disabled: the tenant's budget deleted although the tenant is not green"
  try kubectl -n "$1" annotate tenant "$2" v1.min.io/pdb=disabled --overwrite
  for _ in $(seq 1 120); do
    kubectl -n "$1" get pdb "$pdb" >/dev/null 2>&1 || break
    sleep 1
  done
  if kubectl -n "$1" get pdb "$pdb" >/dev/null 2>&1; then
    die "budget $pdb not deleted after v1.min.io/pdb=disabled"
  fi
  echo "budget deleted"

  try kubectl uncordon "$node"
  wait_sts_ready "$1" "$sts" 300
}
