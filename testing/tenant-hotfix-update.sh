#!/usr/bin/env bash
# Copyright (C) 2024, MinIO, Inc.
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

# This script requires: kubectl, kind

SCRIPT_DIR=$(dirname "$0")

export SCRIPT_DIR

source "${SCRIPT_DIR}/common.sh"

lower_version="$1"
hotfix_version="$2"
namespace="tenant-lite"
tenant="myminio"
bucket="data"
dummy="dummy.data"
localport="9000"
alias="minios3"

# Announce test
function announce_test() {
  local lower_text
  local hotfix_version_text
  if [ -n "$lower_version" ] 
  then 
    lower_text=$lower_version; 
  else 
    echo "missing MinIO version"
    exit 1
  fi

  if [ -n "$hotfix_version" ] 
  then 
    hotfix_version_text=$hotfix_version;
  else 
    echo "missing lower version"
		exit 1
  fi

  echo "## Testing upgrade of Tenant from version $lower_text to $hotfix_version_text ##"
}

# Preparing tenant for bucket manipulation
# shellcheck disable=SC2317
function bootstrap_tenant() {
  port_forward $namespace $tenant minio $localport

  # Obtain root credentials
  TENANT_CONFIG_SECRET=$(kubectl -n $namespace get tenants $tenant -o jsonpath="{.spec.configuration.name}")
  USER=$(kubectl -n $namespace get secrets "$TENANT_CONFIG_SECRET" -o go-template='{{index .data "config.env"|base64decode }}' | grep 'export MINIO_ROOT_USER="' | sed -e 's/export MINIO_ROOT_USER="//g' | sed -e 's/"//g')
  PASSWORD=$(kubectl -n $namespace get secrets "$TENANT_CONFIG_SECRET" -o go-template='{{index .data "config.env"|base64decode }}' | grep 'export MINIO_ROOT_PASSWORD="' | sed -e 's/export MINIO_ROOT_PASSWORD="//g' | sed -e 's/"//g')

  echo "Creating alias with user ${USER}"
  mc alias set $alias https://localhost:$localport ${USER} ${PASSWORD} --insecure

  echo "Creating bucket on tenant"
  mc mb $alias/$bucket --insecure
}

# Upload dummy data to tenant bucket
function upload_dummy_data() {
  port_forward $namespace $tenant minio $localport

  echo "Uploading dummy data to tenant bucket"
  cp ${SCRIPT_DIR}/tenant-hotfix-update.sh ${SCRIPT_DIR}/$dummy
  mc cp ${SCRIPT_DIR}/$dummy $alias/$bucket/$dummy --insecure
}

# Download dummy data from tenant bucket
function download_dummy_data() {
  port_forward $namespace $tenant minio $localport

  echo "Download dummy data from tenant bucket"
  mc cp $alias/$bucket/$dummy ${SCRIPT_DIR}/$dummy --insecure

  if cmp "${SCRIPT_DIR}/tenant-hotfix-update.sh" "${SCRIPT_DIR}/$dummy"; then
    echo "Tenant hotfix update test complete; no issue found"
  else
    echo "Tenant hotfix update failed"
    try false
  fi
}

function install_tenant_with_image() {
	minio_image="$1"
	if [ -z "$1" ]
	then
		echo "MinIO version is not set"
		exit 1
	fi
	kustomize build "${SCRIPT_DIR}/../examples/kustomization/tenant-lite" > tenant-lite.yaml
	yq -i e "select(.kind == \"Tenant\").spec.image = \"${minio_image}\"" tenant-lite.yaml
   
	echo "#################"
    echo "tenant-lite.yaml:"
	echo "#################"
	echo " "
	echo " "
	echo " "
    cat tenant-lite.yaml
	echo " "
	echo " "
	echo " "

	try kubectl apply -f tenant-lite.yaml
}

# The fork's images carry no minio.minisig: the Operator must skip MinIO's
# in-place update and say so, instead of failing on the missing file
# (fork note 23).
# The image change is a restart of the class ServersImage: the Operator
# deletes every pod at once (fork notes 22, 25). MinIO's in-place update and
# its InPlaceUpdateSkipped event belong to the RollingUpdate path
# (v1.min.io/restarts: statefulset), checked by operator-restarts.sh.
function check_restart_servers() {
  echo "Checking that the Operator patched the new image into every server at once (fork note 32)"
  local waited=0
  until kubectl -n $namespace get events --field-selector reason=RestartImagesPatched -o name | grep -q .; do
    if [ "$waited" -ge 120 ]; then
      echo "No RestartImagesPatched event on the tenant after ${waited}s"
      kubectl -n $namespace get events --sort-by=.lastTimestamp | tail -n 30
      try false
    fi
    sleep 5
    waited=$((waited + 5))
  done
  echo "Event RestartImagesPatched found"
}

function main() {
  announce_test

  destroy_kind

  setup_kind

  install_operator

  echo "Installing tenant with Image: $lower_version"

  install_tenant_with_image "$lower_version"

  check_tenant_status tenant-lite myminio

  bootstrap_tenant

  upload_dummy_data

  install_tenant_with_image "$hotfix_version"
  
  check_tenant_status tenant-lite myminio

  check_restart_servers

  download_dummy_data

  destroy_kind
}

main "$@"
