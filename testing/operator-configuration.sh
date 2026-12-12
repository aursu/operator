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
# along with this program.  If not, see <http://www.gnu.org/licenses/>.

# The rendered configuration (fork notes 26, 27) on a tenant of one pool:
#   - the Operator renders config.env into an immutable Secret
#     <tenant>-config-<hash> and the pods mount it;
#   - a change of the configuration Secret (a new root password) waits for
#     confirmation: status.configuration.pending, nothing restarts;
#   - a Template change made meanwhile rolls pod by pod: the Operator still
#     talks to the servers with the root credentials they run;
#   - a Tenant change made meanwhile applies at once, every server at once,
#     with the old root password held;
#   - the confirmation by the pending hash applies the new password;
#   - the configuration Secret deleted: the applied configuration is held and
#     the status says what is missing, until the Secret is back;
#   - a configuration MinIO refuses (checked by the new binary, note 54)
#     restarts nothing and ends in Failed; going back restarts nothing either;
#   - rendered Secrets nothing uses any more are deleted.
# This script requires: kubectl, kind, jq.

SCRIPT_DIR=$(dirname "$0")
export SCRIPT_DIR

source "${SCRIPT_DIR}/common.sh"

namespace="tenant-lite"
tenant="myminio"
tenant_selector="v1.min.io/tenant=${tenant}"
config_secret="storage-configuration"

# name and uid, one line per pod
function pods_uids() {
  kubectl -n "$namespace" get pods -l "$tenant_selector" -o \
    jsonpath='{range .items[*]}{.metadata.name} {.metadata.uid}{"\n"}{end}' | sort
}

function tenant_status() {
  kubectl -n "$namespace" get tenant "$tenant" -o json | jq -c ".status.$1 // {}"
}

# usage: wait_restart_done [seconds]: until status.restart is Done for a
# target other than the one before the change ($old_target)
function wait_restart_done() {
  local status
  for _ in $(seq 1 $((${1:-300} / 2))); do
    status=$(tenant_status restart)
    if [[ $(jq -r .phase <<<"$status") == Done && $(jq -r .target <<<"$status") != "$old_target" ]]; then
      echo "restart: $status"
      return 0
    fi
    sleep 2
  done
  echo "restart: $status"
  configuration_events
  print_tenant_diagnostics "$namespace" "$tenant_selector"
  die "status.restart did not reach Done"
}

function remember_target() {
  old_target=$(tenant_status restart | jq -r '.target // ""')
}

# usage: wait_pending <not this hash>: until status.configuration.pending is
# set and is not <not this hash>; prints it
function wait_pending() {
  local pending
  for _ in $(seq 1 60); do
    pending=$(tenant_status configuration | jq -r '.pending // ""')
    if [[ -n $pending && $pending != "$1" ]]; then
      echo "$pending"
      return 0
    fi
    sleep 2
  done
  configuration_events >&2
  die "no configuration pending: $(tenant_status configuration)"
}

function applied() {
  tenant_status configuration | jq -r '.applied // ""'
}

function configuration_events() {
  kubectl -n "$namespace" get events --sort-by=.lastTimestamp \
    -o custom-columns=T:.lastTimestamp,R:.reason,M:.message --no-headers | grep -E 'Configuration|Restart' | tail -n 20
}

# usage: rendered <hash>: the config.env of the rendered Secret
function rendered() {
  kubectl -n "$namespace" get secret "${tenant}-config-$1" -o jsonpath='{.data.config\.env}' | base64 -d
}

# usage: set_root_password <password>: rewrites the configuration Secret
function set_root_password() {
  try kubectl -n "$namespace" patch secret "$config_secret" --type=merge -p "$(
    jq -nc --arg env "export MINIO_ROOT_USER=\"minio\"
export MINIO_ROOT_PASSWORD=\"$1\"
export MINIO_STORAGE_CLASS_STANDARD=\"EC:2\"
export MINIO_BROWSER=\"on\"" '{stringData: {"config.env": $env}}'
  )"
}

# usage: pods_mount <secret>: every pod of the tenant mounts <secret>
function pods_mount() {
  local others
  others=$(kubectl -n "$namespace" get pods -l "$tenant_selector" -o json |
    jq -r --arg s "$1" '.items[] | select(.metadata.deletionTimestamp == null) |
      select([.spec.volumes[] | select(.name == "configuration") | .projected.sources[].secret.name] != [$s]) | .metadata.name')
  [[ -z $others ]]
}

function main() {
  local first second pending before after body saved i status

  destroy_kind
  setup_kind
  install_operator
  install_tenant
  check_tenant_status "$namespace" "$tenant"

  echo "* The configuration is rendered into a Secret of its own"
  first=$(applied)
  [[ -n $first ]] || die "no applied configuration: $(tenant_status configuration)"
  [[ $(kubectl -n "$namespace" get secret "${tenant}-config-${first}" -o jsonpath='{.immutable}') == true ]] ||
    die "the rendered Secret ${tenant}-config-${first} is not immutable"
  rendered "$first" | grep -q 'MINIO_ROOT_PASSWORD="minio123"' || die "the rendered configuration has not the root password"
  rendered "$first" | grep -q '^export MINIO_ARGS=' || die "the rendered configuration has no MINIO_ARGS"
  pods_mount "${tenant}-config-${first}" || die "not every pod mounts ${tenant}-config-${first}"
  old_target=""
  wait_restart_done

  echo "* A new root password in the configuration Secret waits for confirmation"
  before=$(pods_uids)
  set_root_password "minio456"
  pending=$(wait_pending "")
  echo "pending: $pending"
  sleep 30
  after=$(pods_uids)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "pods were replaced for a change that was not confirmed"
  fi
  [[ $(applied) == "$first" ]] || die "the applied configuration changed without confirmation"
  kubectl -n "$namespace" get events --field-selector reason=ConfigurationPending -o name | grep -q . ||
    die "no ConfigurationPending event"

  echo "* A Template change meanwhile rolls pod by pod with the running credentials"
  remember_target
  try kubectl -n "$namespace" patch tenant "$tenant" --type=merge \
    -p '{"spec":{"liveness":{"httpGet":{"path":"/minio/health/live","port":9000,"scheme":"HTTPS"},"periodSeconds":30,"failureThreshold":5}}}'
  wait_restart_done 900
  after=$(pods_uids)
  if [[ $(comm -12 <(echo "$before") <(echo "$after") | grep -c .) != 0 ]]; then
    die "a pod was not replaced by the Template change"
  fi
  [[ $(applied) == "$first" ]] || die "the applied configuration changed with a Template change"
  pods_mount "${tenant}-config-${first}" || die "not every pod mounts ${tenant}-config-${first}"

  echo "* A Tenant change meanwhile applies at once, with the old password held"
  remember_target
  before=$(pods_uids)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "add", path: "/spec/env", value: ((.spec.env // []) + [{name: "MINIO_SCANNER_SPEED", value: "slow"}])}]'
  )"
  wait_restart_done 600
  second=$(applied)
  [[ -n $second && $second != "$first" ]] || die "the Tenant change was not applied: $(tenant_status configuration)"
  body=$(rendered "$second")
  grep -q 'MINIO_SCANNER_SPEED="slow"' <<<"$body" || die "the rendered configuration has not the Tenant change"
  grep -q 'MINIO_ROOT_PASSWORD="minio123"' <<<"$body" || die "the rendered configuration has not the old root password"
  after=$(pods_uids)
  if [[ $(comm -12 <(echo "$before") <(echo "$after") | grep -c .) != 0 ]]; then
    die "a pod was not replaced by the configuration change"
  fi
  kubectl -n "$namespace" get events --field-selector reason=RestartServers -o name | grep -q . ||
    die "no RestartServers event"
  pods_mount "${tenant}-config-${second}" || die "not every pod mounts ${tenant}-config-${second}"
  pending=$(wait_pending "$second")
  echo "pending: $pending"

  echo "* The confirmation applies the new password"
  remember_target
  before=$(pods_uids)
  try kubectl -n "$namespace" annotate --overwrite tenant "$tenant" "v1.min.io/apply-configuration=${pending}"
  wait_restart_done 600
  [[ $(applied) == "$pending" ]] || die "the confirmed configuration is not applied: $(tenant_status configuration)"
  [[ $(tenant_status configuration | jq -r '.pending // ""') == "" ]] || die "still pending: $(tenant_status configuration)"
  rendered "$pending" | grep -q 'MINIO_ROOT_PASSWORD="minio456"' || die "the new root password is not applied"
  after=$(pods_uids)
  if [[ $(comm -12 <(echo "$before") <(echo "$after") | grep -c .) != 0 ]]; then
    die "a pod was not replaced by the confirmed change"
  fi
  pods_mount "${tenant}-config-${pending}" || die "not every pod mounts ${tenant}-config-${pending}"
  check_tenant_status "$namespace" "$tenant"

  echo "* A configuration MinIO refuses restarts nothing (fork note 54)"
  before=$(pods_uids)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "add", path: "/spec/env", value: ((.spec.env // []) + [{name: "MINIO_API_REQUESTS_MAX", value: "notanumber"}])}]'
  )"
  for i in $(seq 1 150); do
    status=$(tenant_status restart)
    if [[ $(jq -r .phase <<<"$status") == Failed && $(jq -r .message <<<"$status") == *MINIO_API_REQUESTS_MAX* ]]; then
      echo "restart: $status"
      break
    fi
    if [[ $i -eq 150 ]]; then
      configuration_events
      die "the refused configuration did not end in Failed: $status"
    fi
    sleep 2
  done
  [[ $(jq -r .message <<<"$status") != *notanumber* ]] || die "the status carries the value: $status"
  kubectl -n "$namespace" get events --field-selector reason=RestartConfigurationInvalid -o name | grep -q . ||
    die "no RestartConfigurationInvalid event"
  after=$(pods_uids)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "pods were replaced for a configuration MinIO refuses"
  fi
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "replace", path: "/spec/env", value: [.spec.env[] | select(.name != "MINIO_API_REQUESTS_MAX")]}]'
  )"
  for i in $(seq 1 150); do
    if [[ $(tenant_status restart | jq -r .phase) == Done && $(applied) == "$pending" ]]; then
      break
    fi
    if [[ $i -eq 150 ]]; then
      die "back from the refused configuration: $(tenant_status restart) $(tenant_status configuration)"
    fi
    sleep 2
  done
  after=$(pods_uids)
  [[ $before == "$after" ]] || die "pods were replaced going back from the refused configuration"

  # aursu.14's check called this valid, and the servers did not start
  # (minio#211): KES settings whose client certificate does not exist. The
  # check loads the certificate before it would reach the endpoint, so the
  # endpoint needs no server.
  echo "* KMS settings MinIO cannot load restart nothing (aursu.15, minio#211)"
  before=$(pods_uids)
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "add", path: "/spec/env", value: ((.spec.env // []) + [
        {name: "MINIO_KMS_KES_ENDPOINT", value: "https://kes.example.invalid:7373"},
        {name: "MINIO_KMS_KES_KEY_NAME", value: "minio-key"},
        {name: "MINIO_KMS_KES_CERT_FILE", value: "/tmp/kes/client.crt"},
        {name: "MINIO_KMS_KES_KEY_FILE", value: "/tmp/kes/client.key"}])}]'
  )"
  for i in $(seq 1 150); do
    status=$(tenant_status restart)
    if [[ $(jq -r .phase <<<"$status") == Failed && $(jq -r .message <<<"$status") == *MINIO_KMS_KES_CERT_FILE* ]]; then
      echo "restart: $status"
      break
    fi
    if [[ $i -eq 150 ]]; then
      configuration_events
      die "the KMS settings MinIO cannot load did not end in Failed: $status"
    fi
    sleep 2
  done
  [[ $(jq -r .message <<<"$status") != */tmp/kes/* ]] || die "the status carries a value: $status"
  after=$(pods_uids)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "pods were replaced for KMS settings MinIO cannot load"
  fi
  try kubectl -n "$namespace" patch tenant "$tenant" --type=json -p "$(
    kubectl -n "$namespace" get tenant "$tenant" -o json |
      jq -c '[{op: "replace", path: "/spec/env", value: [.spec.env[] | select(.name | startswith("MINIO_KMS_KES_") | not)]}]'
  )"
  for i in $(seq 1 150); do
    if [[ $(tenant_status restart | jq -r .phase) == Done && $(applied) == "$pending" ]]; then
      break
    fi
    if [[ $i -eq 150 ]]; then
      die "back from the KMS settings: $(tenant_status restart) $(tenant_status configuration)"
    fi
    sleep 2
  done
  after=$(pods_uids)
  [[ $before == "$after" ]] || die "pods were replaced going back from the KMS settings"

  echo "* The configuration Secret deleted: the applied configuration is held, and reported"
  before=$(pods_uids)
  saved=$(mktemp)
  kubectl -n "$namespace" get secret "$config_secret" -o json |
    jq 'del(.metadata.resourceVersion, .metadata.uid, .metadata.creationTimestamp, .metadata.managedFields)' >"$saved"
  try kubectl -n "$namespace" delete secret "$config_secret"
  wait_configuration_message "$namespace" "$tenant" "$config_secret"
  [[ $(applied) == "$pending" ]] || die "the applied configuration changed: $(tenant_status configuration)"
  after=$(pods_uids)
  if [[ $before != "$after" ]]; then
    diff <(echo "$before") <(echo "$after") || true
    die "pods were replaced when the configuration Secret was deleted"
  fi
  try kubectl apply -f "$saved"
  rm -f "$saved"
  for i in $(seq 1 60); do
    if [[ $(tenant_status configuration | jq -r '.message // ""') == "" ]]; then
      break
    fi
    if [[ $i -eq 60 ]]; then
      die "status.configuration.message not cleared: $(tenant_status configuration)"
    fi
    sleep 2
  done
  [[ $(tenant_status configuration | jq -r '.pending // ""') == "" ]] || die "pending after the Secret came back unchanged: $(tenant_status configuration)"

  echo "* Rendered Secrets nothing uses are deleted"
  for i in $(seq 1 60); do
    if [[ $(kubectl -n "$namespace" get secrets -l v1.min.io/rendered-configuration -o name) == "secret/${tenant}-config-${pending}" ]]; then
      break
    fi
    if [[ $i -eq 60 ]]; then
      kubectl -n "$namespace" get secrets -l v1.min.io/rendered-configuration
      die "unused rendered Secrets left behind"
    fi
    sleep 2
  done

  configuration_events
  destroy_kind
}

main "$@"
