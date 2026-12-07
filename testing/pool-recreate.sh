#!/usr/bin/env bash
# Copyright (C) 2026, MinIO, Inc.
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

# A new podManagementPolicy re-creates the pools' StatefulSets (fork note 20):
# on a tenant of two pools the pods stay and MinIO is not restarted; a policy
# change made together with a pod template change converges (the template is
# updated first, the StatefulSets are re-created after it, and both pools end
# with the same template). This script requires: kubectl, kind, jq.

SCRIPT_DIR=$(dirname "$0")
export SCRIPT_DIR

source "${SCRIPT_DIR}/common.sh"

namespace="tenant-lite"
tenant="myminio"
selector="v1.min.io/tenant=${tenant}"

# name, uid and restart count of the minio container, one line per pod
function pods_state() {
  kubectl -n "$namespace" get pods -l "$selector" -o \
    jsonpath='{range .items[*]}{.metadata.name} {.metadata.uid} {.status.containerStatuses[?(@.name=="minio")].restartCount}{"\n"}{end}' |
    sort
}

function sts_policies() {
  kubectl -n "$namespace" get statefulsets -l "$selector" -o \
    jsonpath='{range .items[*]}{.metadata.name}={.spec.podManagementPolicy}{"\n"}{end}' | sort
}

# usage: wait_policies <policy> <number of StatefulSets>
function wait_policies() {

  for _ in $(seq 1 90); do
    if [[ $(sts_policies | grep -c "=$1\$") == "$2" ]]; then
      echo "wait_policies(): $2 StatefulSets with podManagementPolicy $1"
      sts_policies
      return 0
    fi
    sleep 2
  done
  sts_policies
  print_tenant_diagnostics "$namespace" "$selector"
  die "the StatefulSets did not reach podManagementPolicy $1"
}

function operator_logs() {
  local pod
  for pod in $(kubectl -n minio-operator get pods -o name); do
    kubectl -n minio-operator logs "$pod" --all-containers --prefix
  done 2>&1
}

# MinIO restarts by the Operator (restartInitializedPool)
function operator_restarts() {
  operator_logs | grep -c "'${namespace}/${tenant}' was restarted" || true
}

# usage: wait_pods_annotated <annotation> <value> <number of pods>
function wait_pods_annotated() {
  local n
  for _ in $(seq 1 120); do
    n=$(kubectl -n "$namespace" get pods -l "$selector" -o json |
      jq --arg k "$1" --arg v "$2" '[.items[] | select(.metadata.deletionTimestamp == null and .metadata.annotations[$k] == $v and (.status.conditions // [] | any(.type == "Ready" and .status == "True")))] | length')
    if [[ $n == "$3" ]]; then
      echo "wait_pods_annotated(): $3 Ready pods with $1=$2"
      return 0
    fi
    sleep 5
  done
  print_tenant_diagnostics "$namespace" "$selector"
  die "the pods did not all get $1=$2 (have $n of $3)"
}

function main() {
  local before after restarts

  destroy_kind
  setup_kind
  install_operator
  install_tenant
  check_tenant_status "$namespace" "$tenant"

  echo "* A second pool (an expansion: the Operator restarts MinIO for it)"
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "add", path: "/spec/pools/-", value: (.spec.pools[0] | .name = "pool-1")}]'
  )"
  wait_for_n_tenant_pods 8 "$namespace" "$tenant"
  check_tenant_status "$namespace" "$tenant"
  sts_policies

  echo "* Policy only: Parallel -> OrderedReady"
  before=$(pods_state)
  restarts=$(operator_restarts)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge -p '{"spec":{"podManagementPolicy":"OrderedReady"}}'
  wait_policies OrderedReady 2
  # give an unwanted pod replacement or MinIO restart time to show
  sleep 30
  after=$(pods_state)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "pods were replaced or restarted by the re-creation"
  fi
  if [[ $(operator_restarts) != "$restarts" ]]; then
    operator_logs | grep "was restarted" || true
    die "the Operator restarted MinIO for a re-created pool"
  fi
  echo "same pods, same restart counts, no MinIO restart"
  check_tenant_status "$namespace" "$tenant"

  echo "* Policy and pod template in one edit: OrderedReady -> Parallel, a new pool annotation"
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p '{"spec":{"podManagementPolicy":"Parallel","poolsMetadata":{"annotations":{"fork-note-20":"1"}}}}'
  wait_policies Parallel 2
  wait_pods_annotated fork-note-20 1 8
  if operator_logs | grep -q 'all pools are required to be on the same MinIO version'; then
    die "the pools ended with different templates"
  fi
  check_tenant_status "$namespace" "$tenant"
  check_informer_bookmarks "$namespace" "$tenant"

  destroy_kind
}

main "$@"
