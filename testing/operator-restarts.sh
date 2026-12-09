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

# Operator-driven restarts (fork notes 22, 25) on a tenant of two pools:
#   - the pool StatefulSets are on OnDelete and the target is recorded;
#   - a pod label (class Metadata) is patched on the live pods, nothing restarts;
#   - a liveness probe (class Template) replaces one pod at a time, the
#     first one of pool-0 first, and survives an Operator restart midway;
#   - an image that cannot be pulled stops at the pre-pull: no pod changes,
#     and going back to the old image leaves the pods alone;
#   - another reference of the same binary (class ServersImage) is patched
#     into every pod at once: no pod re-created, the minio container
#     restarted, the init container not run again (fork note 32);
#   - another tag of the sidecar image (class Sidecar, an Operator upgrade)
#     is patched in pod by pod: no pod re-created, MinIO not restarted, at
#     most one pod not Ready at a time;
#   - a pool removed after its decommission: the remaining servers restart
#     once, together, without it, and only then is its StatefulSet deleted
#     (fork note 30);
#   - v1.min.io/restarts: statefulset goes back to RollingUpdate, where an
#     image change still tries MinIO's in-place update first (fork note 23).
# This script requires: kubectl, kind, jq.

SCRIPT_DIR=$(dirname "$0")
export SCRIPT_DIR

source "${SCRIPT_DIR}/common.sh"

namespace="tenant-lite"
tenant="myminio"
tenant_selector="v1.min.io/tenant=${tenant}"

# The test image by digest: another reference for the same binary, so that
# an image change restarts servers that agree with each other. Update it with
# TEST_MINIO_TAG.
same_image_tag="RELEASE.2026-12-01T11-12-05Z.aursu.7"
same_image="${TEST_MINIO_REPOSITORY}@sha256:06a781cf6efea80d19074e37e20493c199d7336472a64a422dcd23b46c51ca2a"

# name and uid, one line per pod
function pods_uids() {
  kubectl -n "$namespace" get pods -l "$tenant_selector" -o \
    jsonpath='{range .items[*]}{.metadata.name} {.metadata.uid}{"\n"}{end}' | sort
}

function restart_status() {
  kubectl -n "$namespace" get tenant "$tenant" -o json | jq -c '.status.restart // {}'
}

# usage: wait_restart_phase <phase> [seconds]: until status.restart.phase is
# <phase> for a target other than the one before the change ($old_target)
function wait_restart_phase() {
  local status
  for _ in $(seq 1 $((${2:-300} / 2))); do
    status=$(restart_status)
    if [[ $(jq -r .phase <<<"$status") == "$1" && $(jq -r .target <<<"$status") != "$old_target" ]]; then
      echo "restart: $status"
      return 0
    fi
    sleep 2
  done
  echo "restart: $status"
  restart_events
  print_tenant_diagnostics "$namespace" "$tenant_selector"
  die "status.restart did not reach $1"
}

function restart_events() {
  kubectl -n "$namespace" get events --sort-by=.lastTimestamp \
    -o custom-columns=T:.lastTimestamp,R:.reason,M:.message --no-headers | grep -E 'Restart|InPlace' | tail -n 20
}

function remember_target() {
  old_target=$(restart_status | jq -r '.target // ""')
}

# Background sampler: once a second, the number of tenant pods that are not
# Ready or are missing. Stopped by stop_sampler, which prints the maximum.
function start_sampler() {
  sampler_file=$(mktemp)
  (
    while true; do
      kubectl -n "$namespace" get pods -l "$tenant_selector" -o json 2>/dev/null |
        jq '8 - ([.items[] | select(.metadata.deletionTimestamp == null and
          (.status.conditions // [] | any(.type == "Ready" and .status == "True")))] | length)'
      sleep 1
    done
  ) >"$sampler_file" &
  sampler_pid=$!
}

function stop_sampler() {
  kill "$sampler_pid" 2>/dev/null || true
  wait "$sampler_pid" 2>/dev/null || true
  sort -n "$sampler_file" | tail -n 1
}

# usage: container_restarts <container>: name and restart count of that
# container, one line per pod
function container_restarts() {
  kubectl -n "$namespace" get pods -l "$tenant_selector" -o json |
    jq -r --arg c "$1" '.items[] | .metadata.name + " " +
      ([.status.containerStatuses[]? | select(.name == $c) | .restartCount] | first // -1 | tostring)' | sort
}

# usage: restarts_rose <before> <after>: every pod's count in after is
# higher than in before (both from container_restarts, same pods)
function restarts_rose() {
  paste -d ' ' <(echo "$1") <(echo "$2") | awk '$1 != $3 || $4 <= $2 { bad = 1; print "  " $0 } END { exit bad }'
}

# name and the time the init container finished, one line per pod
function init_finished() {
  kubectl -n "$namespace" get pods -l "$tenant_selector" -o json |
    jq -r '.items[] | .metadata.name + " " + ([.status.initContainerStatuses[]?.state.terminated.finishedAt] | join(","))' | sort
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

# The pool-1 argument the servers run with, from the rendered configuration
function second_pool_argument() {
  local applied
  applied=$(kubectl -n "$namespace" get tenant "$tenant" -o jsonpath='{.status.configuration.applied}')
  kubectl -n "$namespace" get secret "${tenant}-config-${applied}" -o jsonpath='{.data.config\.env}' | base64 -d |
    sed -n 's/^export MINIO_ARGS="\(.*\)"$/\1/p' | tr ' ' '\n' | grep -- '-pool-1-'
}

# Decommissions pool-1 with mc, removes it from the Tenant, and checks that
# the remaining servers restart once, all together, before its StatefulSet
# is deleted, and that the tenant stays healthy.
function remove_second_pool() {
  local pool user password before after i
  pool=$(second_pool_argument)
  [[ -n $pool ]] || die "no pool-1 in MINIO_ARGS"
  echo "pool-1: $pool"
  user=$(kubectl -n "$namespace" get secret storage-configuration -o go-template='{{index .data "config.env"|base64decode }}' | sed -n 's/^export MINIO_ROOT_USER="\(.*\)"$/\1/p')
  password=$(kubectl -n "$namespace" get secret storage-configuration -o go-template='{{index .data "config.env"|base64decode }}' | sed -n 's/^export MINIO_ROOT_PASSWORD="\(.*\)"$/\1/p')
  # shellcheck disable=SC2016  # $s expands in the pod
  try kubectl -n "$namespace" run --restart=Never decommission-mc --image "${TEST_MC_IMAGE}" \
    --env="MC_HOST_minio=https://${user}:${password}@minio.${namespace}.svc.cluster.local" --env="POOL=${pool}" \
    --command -- bash -c 'mc --insecure admin decommission start minio/ "$POOL" &&
      for i in $(seq 1 120); do s=$(mc --insecure admin decommission status minio/ "$POOL" 2>&1); echo "$s";
        [[ $s == *omplete* ]] && exit 0; sleep 5; done; exit 1'
  if ! kubectl -n "$namespace" wait --for=jsonpath='{.status.phase}'=Succeeded --timeout=11m pod/decommission-mc; then
    kubectl -n "$namespace" logs decommission-mc | tail -n 20
    die "the decommission of pool-1 did not complete"
  fi
  kubectl -n "$namespace" logs decommission-mc | tail -n 2
  try kubectl -n "$namespace" delete pod decommission-mc

  remember_target
  before=$(kubectl -n "$namespace" get pods -l "$tenant_selector,v1.min.io/pool=pool-0" -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.uid}{"\n"}{end}' | sort)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p '[{"op":"remove","path":"/spec/pools/1"}]'
  wait_restart_phase Done 600
  for i in $(seq 1 60); do
    if ! kubectl -n "$namespace" get statefulset "${tenant}-pool-1" >/dev/null 2>&1 &&
      [[ $(kubectl -n "$namespace" get tenant "$tenant" -o jsonpath='{.status.pools[*].ssName}') == "${tenant}-pool-0" ]]; then
      break
    fi
    if [[ $i -eq 60 ]]; then
      kubectl -n "$namespace" get statefulsets,tenant
      die "pool-1 was not removed"
    fi
    sleep 2
  done
  after=$(kubectl -n "$namespace" get pods -l "$tenant_selector,v1.min.io/pool=pool-0" -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.uid}{"\n"}{end}' | sort)
  if [[ $(comm -12 <(echo "$before") <(echo "$after") | grep -c .) != 0 ]]; then
    die "a server of pool-0 was not restarted without pool-1"
  fi
  if ! kubectl -n "$namespace" get events --field-selector reason=PoolRemoved -o name | grep -q .; then
    die "no PoolRemoved event"
  fi
  [[ -z $(second_pool_argument) ]] || die "pool-1 is still in MINIO_ARGS"
  wait_for_n_tenant_pods 4 "$namespace" "$tenant"
  check_tenant_status "$namespace" "$tenant"
}

function main() {
  local before after max

  if [[ ${TEST_MINIO_TAG} != "${same_image_tag}" ]]; then
    die "TEST_MINIO_TAG is ${TEST_MINIO_TAG}: set same_image to its digest"
  fi

  destroy_kind
  setup_kind
  install_operator
  install_tenant
  check_tenant_status "$namespace" "$tenant"

  echo "* A second pool"
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "add", path: "/spec/pools/-", value: (.spec.pools[0] | .name = "pool-1")}]'
  )"
  wait_for_n_tenant_pods 8 "$namespace" "$tenant"
  check_tenant_status "$namespace" "$tenant"
  old_target=""
  wait_restart_phase Done
  if kubectl -n "$namespace" get statefulsets -l "$tenant_selector" -o jsonpath='{.items[*].spec.updateStrategy.type}' |
    grep -qv '^OnDelete OnDelete$'; then
    die "the pool StatefulSets are not both on OnDelete"
  fi

  echo "* Metadata: a pod label"
  remember_target
  before=$(pods_uids)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p '{"spec":{"poolsMetadata":{"labels":{"restart-test":"metadata"}}}}'
  wait_restart_phase Done
  after=$(pods_uids)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "a Metadata change replaced pods"
  fi
  if [[ $(kubectl -n "$namespace" get pods -l "$tenant_selector,restart-test=metadata" -o name | grep -c .) != 8 ]]; then
    die "the label is not on all 8 pods"
  fi

  echo "* Template: a liveness probe, one pod at a time; the Operator restarted midway"
  remember_target
  before=$(pods_uids)
  start_sampler
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p '{"spec":{"liveness":{"httpGet":{"path":"/minio/health/live","port":9000,"scheme":"HTTPS"},"periodSeconds":30,"failureThreshold":5}}}'
  for _ in $(seq 1 150); do
    if [[ $(kubectl -n "$namespace" get events --field-selector reason=RestartPod -o name | grep -c .) -ge 2 ]]; then
      break
    fi
    sleep 2
  done
  echo "two pods restarted: restarting the Operator"
  try kubectl -n minio-operator delete pods -l app.kubernetes.io/name=operator --wait=false
  wait_restart_phase Done 900
  max=$(stop_sampler)
  after=$(pods_uids)
  if [[ $(comm -12 <(echo "$before") <(echo "$after") | grep -c .) != 0 ]]; then
    die "a pod was not replaced by the Template change"
  fi
  if [[ $max -gt 1 ]]; then
    die "$max pods were away at once during the Template change"
  fi
  if ! kubectl -n "$namespace" get events --sort-by=.firstTimestamp --field-selector reason=RestartPod \
    -o custom-columns=M:.message --no-headers | head -n 1 | grep -q "${tenant}-pool-0-0 "; then
    restart_events
    die "the first pod restarted was not ${tenant}-pool-0-0"
  fi
  echo "every pod replaced, at most one away at a time"

  echo "* An image that cannot be pulled: stops at the pre-pull"
  remember_target
  before=$(pods_uids)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p '{"spec":{"image":"quay.io/minio/minio:RELEASE.1999-01-01T00-00-00Z"}}'
  wait_restart_phase PrePulling
  sleep 30
  if [[ $(restart_status | jq -r .phase) != PrePulling ]]; then
    die "the restart went past the pre-pull of an image that cannot be pulled"
  fi
  echo "back to the image of the pods"
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p "{\"spec\":{\"image\":\"${TEST_MINIO_REPOSITORY}:${TEST_MINIO_TAG}\"}}"
  old_target=""
  wait_restart_phase Done
  after=$(pods_uids)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "pods were replaced for an image that was never applied"
  fi
  # Deleted with the default grace period: they may still be terminating,
  # but each must already carry a deletion timestamp, and go within 60 s.
  if kubectl -n "$namespace" get pods -l v1.min.io/prepull \
    -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.deletionTimestamp}{"\n"}{end}' | grep -q '=$'; then
    die "pre-pull pods left behind, not deleted"
  fi
  local i
  for i in $(seq 1 60); do
    if ! kubectl -n "$namespace" get pods -l v1.min.io/prepull -o name | grep -q .; then
      break
    fi
    if [[ $i -eq 60 ]]; then
      die "pre-pull pods still there 60 s after the restart was Done"
    fi
    sleep 1
  done

  echo "* ServersImage: the same binary by digest, patched into every pod at once"
  remember_target
  before=$(pods_uids)
  minio_before=$(container_restarts minio)
  init_before=$(init_finished)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge -p "{\"spec\":{\"image\":\"${same_image}\"}}"
  wait_restart_phase Done 600
  after=$(pods_uids)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "a pod was re-created by the image change: want a patch in place"
  fi
  if ! restarts_rose "$minio_before" "$(container_restarts minio)"; then
    die "the minio container did not restart on every pod"
  fi
  if [[ $init_before != "$(init_finished)" ]]; then
    die "an init container ran again after the patch"
  fi
  if ! kubectl -n "$namespace" get events --field-selector reason=RestartImagesPatched -o name | grep -q .; then
    restart_events
    die "no RestartImagesPatched event"
  fi
  wait_pods_image "${same_image}" 8
  check_tenant_status "$namespace" "$tenant"

  echo "* Sidecar: an Operator upgrade (another sidecar tag), pod by pod"
  remember_target
  before=$(pods_uids)
  minio_before=$(container_restarts minio)
  sidecar_before=$(container_restarts sidecar)
  try docker tag minio/operator-sidecar:noop minio/operator-sidecar:noop-upgrade
  try kind load docker-image minio/operator-sidecar:noop-upgrade
  start_sampler
  try kubectl -n minio-operator set env deployment/minio-operator OPERATOR_SIDECAR_IMAGE=minio/operator-sidecar:noop-upgrade
  try kubectl -n minio-operator rollout status deployment/minio-operator --timeout=120s
  wait_restart_phase Done 600
  max=$(stop_sampler)
  if [[ $before != "$(pods_uids)" ]]; then
    die "a pod was re-created by the sidecar change: want a patch in place"
  fi
  if [[ $minio_before != "$(container_restarts minio)" ]]; then
    diff <(echo "$minio_before") <(container_restarts minio) || true
    die "a minio container restarted for a sidecar change"
  fi
  if ! restarts_rose "$sidecar_before" "$(container_restarts sidecar)"; then
    die "the sidecar did not restart on every pod"
  fi
  if [[ $(kubectl -n "$namespace" get events --field-selector reason=RestartSidecarPatched -o name | grep -c .) -lt 8 ]]; then
    restart_events
    die "fewer than 8 RestartSidecarPatched events"
  fi
  if [[ $max -gt 1 ]]; then
    die "$max pods were not Ready at once during the sidecar change"
  fi
  check_tenant_status "$namespace" "$tenant"

  echo "* A pool removed: decommissioned, then the remaining servers restart without it"
  remove_second_pool

  echo "* v1.min.io/restarts: statefulset goes back to RollingUpdate"
  try kubectl -n "$namespace" annotate tenant "$tenant" v1.min.io/restarts=statefulset
  for _ in $(seq 1 60); do
    if kubectl -n "$namespace" get statefulsets -l "$tenant_selector" -o jsonpath='{.items[*].spec.updateStrategy.type}' |
      grep -qx 'RollingUpdate'; then
      break
    fi
    sleep 2
  done
  kubectl -n "$namespace" get statefulsets -l "$tenant_selector" -o jsonpath='{.items[*].spec.updateStrategy.type}' |
    grep -qx 'RollingUpdate' || die "the StatefulSet did not go back to RollingUpdate"
  check_tenant_status "$namespace" "$tenant"
  # The restart target is removed with the strategy: left there, the Operator
  # would update the StatefulSets in every sync.
  if kubectl -n "$namespace" get statefulsets -l "$tenant_selector" \
    -o jsonpath='{range .items[*]}{.metadata.annotations.v1\.min\.io/restart-target}{"\n"}{end}' | grep -q .; then
    die "a StatefulSet still carries v1.min.io/restart-target"
  fi

  echo "* RollingUpdate path: an image change tries MinIO's in-place update first"
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p "{\"spec\":{\"image\":\"${TEST_MINIO_REPOSITORY}:${TEST_MINIO_TAG}\"}}"
  for _ in $(seq 1 60); do
    if kubectl -n "$namespace" get events --field-selector reason=InPlaceUpdateSkipped -o name | grep -q .; then
      break
    fi
    sleep 2
  done
  kubectl -n "$namespace" get events --field-selector reason=InPlaceUpdateSkipped -o name | grep -q . ||
    die "no InPlaceUpdateSkipped event on the RollingUpdate path"
  wait_pods_image "${TEST_MINIO_REPOSITORY}:${TEST_MINIO_TAG}" 4
  check_tenant_status "$namespace" "$tenant"

  restart_events
  destroy_kind
}

main "$@"
