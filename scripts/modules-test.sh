#!/bin/sh
# Copyright 2022 The codesjoy Authors.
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

# Exercise module discovery in a fixture without modifying the checkout.
set -eu

script_dir=$(CDPATH= cd "$(dirname "$0")" && pwd -P)
fixture=$(mktemp -d "${TMPDIR:-/tmp}/yggdrasil-modules.XXXXXXXX")
trap 'rm -rf "$fixture"' EXIT

cd "$fixture"
git init -q
root=$(pwd -P)
mkdir -p cmd/plugin examples/nested third_party/dependency
for module in . cmd/plugin examples examples/nested third_party/dependency; do
	printf 'module example.test/fixture\n' >"$module/go.mod"
done
ln -s third_party/dependency dependency-link

assert_modules() (
	label=$1
	expected=$2
	shift 2
	actual=$("$@")
	if [ "$actual" != "$expected" ]; then
		printf '%s: expected:\n%s\ngot:\n%s\n' "$label" "$expected" "$actual" >&2
		exit 1
	fi
)

script="$script_dir/modules.sh"
core=$(printf '%s\n' "$root/cmd/plugin" "$root")
all=$(printf '%s\n' "$root/cmd/plugin" "$root/examples" "$root/examples/nested" "$root")
assert_modules default "$core" env MODULES= INCLUDE_EXAMPLES=0 sh "$script"
assert_modules examples "$all" env MODULES= INCLUDE_EXAMPLES=1 sh "$script"
assert_modules all "$all" env MODULES=third_party INCLUDE_EXAMPLES=0 sh "$script" --all
assert_modules coverage "$core" env MODULES=examples INCLUDE_EXAMPLES=1 sh "$script" --no-examples
selection="third_party/dependency $root/third_party/dependency dependency-link examples"
assert_modules explicit "$root/examples" env MODULES="$selection" INCLUDE_EXAMPLES=0 sh "$script"

if actual=$(MODULES=third_party/dependency sh "$script" 2>/dev/null) || [ -n "$actual" ]; then
	echo 'third-party-only selection must fail without listing a module' >&2
	exit 1
fi
