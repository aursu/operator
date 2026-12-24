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
# on a tenant of two pools the pods stay and MinIO is not restarted; a
# StatefulSet deleted by hand with --cascade=orphan comes back without a MinIO
# restart; a policy change made together with a configuration MinIO refuses
# leaves the StatefulSets on the template their pods run, so a pod deleted
# meanwhile comes back and serves (fork note 61); a policy change made together
# with an image change converges: the StatefulSets are re-created with the
# template their pods run, the restart waits until they have adopted their
# pods and then pre-pulls the image before it patches the pods (fork note 58),
# and both pools end on the new image. This script requires: kubectl, kind, jq.

SCRIPT_DIR=$(dirname "$0")
export SCRIPT_DIR

source "${SCRIPT_DIR}/common.sh"

namespace="tenant-lite"
tenant="myminio"
# not "selector": common.sh functions set that one
tenant_selector="v1.min.io/tenant=${tenant}"

# The test image by digest: another image reference for the same binary, so
# the Operator takes the path of an image change (the image patched into the
# running pods, fork note 32) without servers of two versions waiting for each
# other. Update it with TEST_MINIO_TAG.
same_image_tag="RELEASE.2026-12-24T09-32-06Z.aursu.20"
same_image="${TEST_MINIO_REPOSITORY}@sha256:bc63fc690e550963f4665ed01e9095776e5ded9792a63006f241a6bce1235b52"

# name, uid and restart count of the minio container, one line per pod
function pods_state() {
  kubectl -n "$namespace" get pods -l "$tenant_selector" -o \
    jsonpath='{range .items[*]}{.metadata.name} {.metadata.uid} {.status.containerStatuses[?(@.name=="minio")].restartCount}{"\n"}{end}' |
    sort
}

# usage: pods_state_of <number of pods>
function pods_state_of() {
  local state
  state=$(pods_state)
  if [[ $(echo "$state" | grep -c .) != "$1" ]]; then
    echo "$state" >&2
    die "want $1 pods of ${tenant}"
  fi
  echo "$state"
}

# usage: operator_event_messages <reason>
# the messages of the Operator's events of that reason, one per line, from
# its log: the API keeps only the first 25 events of each type per object,
# then one in five minutes (client-go's spam filter), and this test emits
# more than that on the tenant
function operator_event_messages() {
  operator_logs | grep -o "reason: '$1' .*" | sed "s/^reason: '$1' //"
}

function sts_policies() {
  kubectl -n "$namespace" get statefulsets -l "$tenant_selector" -o \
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
  print_tenant_diagnostics "$namespace" "$tenant_selector"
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

# usage: expect_same_pods <state before> <restart count before>
function expect_same_pods() {
  local after
  # give an unwanted pod replacement or MinIO restart time to show
  sleep 30
  after=$(pods_state_of 8)
  if [[ $1 != "$after" ]]; then
    diff <(echo "$1") <(echo "$after") || true
    die "pods were replaced or restarted by the re-creation"
  fi
  if [[ $(operator_restarts) != "$2" ]]; then
    operator_logs | grep "was restarted" || true
    die "the Operator restarted MinIO for a re-created pool"
  fi
  echo "same pods, same restart counts, no MinIO restart"
}

# the update revision of each StatefulSet, one line each
function sts_revisions() {
  kubectl -n "$namespace" get statefulsets -l "$tenant_selector" -o \
    jsonpath='{range .items[*]}{.metadata.name}={.status.updateRevision}{"\n"}{end}' | sort
}

# usage: wait_restart_phase <phase> [message part]
function wait_restart_phase() {
  local status
  for _ in $(seq 1 150); do
    status=$(kubectl -n "$namespace" get tenant "$tenant" -o json | jq -c '.status.restart // {}')
    if [[ $(jq -r .phase <<<"$status") == "$1" && $(jq -r '.message // ""' <<<"$status") == *"${2:-}"* ]]; then
      echo "restart: $status"
      return 0
    fi
    sleep 2
  done
  print_tenant_diagnostics "$namespace" "$tenant_selector"
  die "the restart did not reach $1 ${2:-}: $status"
}

# usage: wait_pod_ready <pod>
function wait_pod_ready() {
  for _ in $(seq 1 60); do
    if [[ $(kubectl -n "$namespace" get pod "$1" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null) == True ]]; then
      echo "wait_pod_ready(): $1 Ready"
      return 0
    fi
    sleep 5
  done
  kubectl -n "$namespace" describe pod "$1" || true
  die "pod $1 is not Ready"
}

# usage: wait_tenant_health <health>
function wait_tenant_health() {
  local health
  for _ in $(seq 1 60); do
    health=$(kubectl -n "$namespace" get tenant "$tenant" -o jsonpath='{.status.healthStatus}')
    if [[ $health == "$1" ]]; then
      echo "wait_tenant_health(): ${tenant} ${health}"
      return 0
    fi
    sleep 5
  done
  print_tenant_diagnostics "$namespace" "$tenant_selector"
  die "the tenant's health is ${health}, want $1"
}

# usage: wait_pods_image <image> <number of pods>
function wait_pods_image() {
  local n
  for _ in $(seq 1 120); do
    n=$(kubectl -n "$namespace" get pods -l "$tenant_selector" -o json |
      jq --arg img "$1" '[.items[] | select(.metadata.deletionTimestamp == null and
        any(.spec.containers[]; .name == "minio" and .image == $img) and
        (.status.conditions // [] | any(.type == "Ready" and .status == "True")))] | length')
    if [[ $n == "$2" ]]; then
      echo "wait_pods_image(): $2 Ready pods on $1"
      return 0
    fi
    sleep 5
  done
  print_tenant_diagnostics "$namespace" "$tenant_selector"
  die "the pods did not all get $1 (have $n of $2)"
}

function main() {
  local before restarts revisions target

  if [[ ${TEST_MINIO_TAG} != "${same_image_tag}" ]]; then
    die "TEST_MINIO_TAG is ${TEST_MINIO_TAG}: set same_image to its digest"
  fi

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
  before=$(pods_state_of 8)
  restarts=$(operator_restarts)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge -p '{"spec":{"podManagementPolicy":"OrderedReady"}}'
  wait_policies OrderedReady 2
  expect_same_pods "$before" "$restarts"
  check_tenant_status "$namespace" "$tenant"

  echo "* The second pool's StatefulSet deleted by hand with --cascade=orphan"
  before=$(pods_state_of 8)
  restarts=$(operator_restarts)
  try kubectl -n "$namespace" delete statefulset "${tenant}-pool-1" --cascade=orphan
  wait_policies OrderedReady 2
  expect_same_pods "$before" "$restarts"
  check_tenant_status "$namespace" "$tenant"

  echo "* Policy and a configuration MinIO refuses in one edit: OrderedReady -> Parallel"
  revisions=$(sts_revisions)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "add", path: "/spec/podManagementPolicy", value: "Parallel"},
        {op: "add", path: "/spec/env", value: ((.spec.env // []) + [{name: "MINIO_API_REQUESTS_MAX", value: "notanumber"}])}]'
  )"
  wait_policies Parallel 2
  wait_restart_phase Failed MINIO_API_REQUESTS_MAX
  # The re-created StatefulSets kept the template their pods run (fork note
  # 61), not the refused one: same update revisions as before the edit.
  if [[ $(sts_revisions) != "$revisions" ]]; then
    diff <(echo "$revisions") <(sts_revisions) || true
    die "a re-created StatefulSet carries another template than its pods"
  fi
  # A pod deleted meanwhile (a drain) comes back from the StatefulSet and
  # serves: on the refused template it could not start.
  try kubectl -n "$namespace" delete pod "${tenant}-pool-0-0" --wait=true
  wait_pod_ready "${tenant}-pool-0-0"
  # the restart stays Failed, so the tenant's state is not Initialized; its
  # health is green again with that pod back
  wait_tenant_health green
  echo "* Back: the configuration and the policy as before (Parallel -> OrderedReady)"
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "add", path: "/spec/podManagementPolicy", value: "OrderedReady"},
        {op: "replace", path: "/spec/env", value: [.spec.env[] | select(.name != "MINIO_API_REQUESTS_MAX")]}]'
  )"
  wait_policies OrderedReady 2
  before=$(pods_state_of 8)
  restarts=$(operator_restarts)
  wait_restart_phase Done
  expect_same_pods "$before" "$restarts"
  check_tenant_status "$namespace" "$tenant"

  echo "* Policy and image in one edit: OrderedReady -> Parallel, ${same_image}"
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p "{\"spec\":{\"podManagementPolicy\":\"Parallel\",\"image\":\"${same_image}\"}}"
  wait_policies Parallel 2
  wait_pods_image "$same_image" 8
  if operator_logs | grep -q 'all pools are required to be on the same MinIO version'; then
    die "the pools ended on different images"
  fi
  # The re-created StatefulSets' pods were adopted before the restart was
  # decided: the target of the new image was pre-pulled, never recorded as
  # one that restarts no pod (issue #74, fork note 58).
  target=$(kubectl -n "$namespace" get tenant "$tenant" -o jsonpath='{.status.restart.target}')
  if [[ -z $target ]]; then
    die "the tenant has no restart target"
  fi
  if operator_event_messages RestartTargetRecorded | grep -q "Target ${target} recorded; no pod needs a restart"; then
    print_tenant_diagnostics "$namespace" "$tenant_selector"
    die "the target ${target} of the new image was recorded as one that restarts no pod"
  fi
  if ! operator_event_messages RestartPrePulling | grep -q "before the restart to ${target}"; then
    print_tenant_diagnostics "$namespace" "$tenant_selector"
    die "no pre-pull for the target ${target} of the new image"
  fi
  check_tenant_status "$namespace" "$tenant"
  check_informer_bookmarks "$namespace" "$tenant"

  destroy_kind
}

main "$@"
