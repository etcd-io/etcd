#!/usr/bin/env bash

# Copyright 2026 The etcd Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

set -euo pipefail

ETCD_ROOT_DIR=${ETCD_ROOT_DIR:-$(git rev-parse --show-toplevel)}
source "${ETCD_ROOT_DIR}/scripts/test_lib.sh"

function update_otel_semconv {
  local cur_semconv new_semconv confirm
  cur_semconv=$(git grep go.opentelemetry.io/otel/semconv/v -- '**/*.go' | awk -F'[/"]' '{ print $(NF-1) }')
  new_semconv=$(go list -deps | awk -F/ '/^go.opentelemetry.io\/otel\/semconv\/v[0-9.]+$/ { print $4 }' | sort -V | tail -n 1)
  if [[ -n "$cur_semconv" ]] && [[ -n "$new_semconv" ]] && [[ "$cur_semconv" != "$new_semconv" ]]; then
    read -p "An otel semconv update from $cur_semconv to $new_semconv is available. Do you want to update it? [Y/n] " -r confirm
    [[ "$confirm" == [Nn] ]] && return
    git grep -l -z "go.opentelemetry.io/otel/semconv/$cur_semconv" | xargs -0 sed -i "sXgo.opentelemetry.io/otel/semconv/${cur_semconv}Xgo.opentelemetry.io/otel/semconv/${new_semconv}X"
  fi
}

update_otel_semconv
