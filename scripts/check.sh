#!/bin/bash
# Runs all checks of the client. It downloads nothing and leaves no files.
# Usage: scripts/check.sh GO_PROGRAM LOBSTER_PROGRAM
# It ends with "FULL PASS" and the status 0 only when every test of the code ran and passed.
set -euo pipefail

go=${1:?give the program go}
server=${2:?give the program lobster}

cd "$(dirname "$0")/.."
out=$(mktemp -d)
trap 'chmod -R u+w "$out"; rm -rf "$out"' EXIT

# Tests must not see the tokens and settings of the person who runs them.
run() {
    env -i PATH=/usr/bin:/bin HOME="$out" TMPDIR="$out" GOPATH="$out/path" GOCACHE="$out/cache" GOENV=off \
        GOTOOLCHAIN=local GOPROXY=off GOTELEMETRY=off LOBSTER_BIN="$server" "$@"
}

problems=()
run "$go" version
unformatted=$(run "$(dirname "$go")/gofmt" -l .)
[ -z "$unformatted" ] || problems+=("gofmt changes $unformatted")
run "$go" vet ./... || problems+=("go vet found a problem")

# The tests also compare the list of the files and look for secrets and local paths in them.
run "$go" test -race -count=1 -v ./... > "$out/tests.txt" 2>&1 || problems+=("a test failed")
grep -vE '^ *(=== |--- PASS)|^PASS$' "$out/tests.txt" || true

count() {
    grep -cE "$1" "$out/tests.txt" || true
}
found=$(cat ./*_test.go | grep -cE '^func Test[^a-z]')
held=$(grep -c . held-tests.txt || true)
ran=$(($(count '^=== RUN   Test[^/]*$') - held))
skipped=$(($(count '^--- SKIP: Test') - held))
grep -oE 'conformance cases: .*' "$out/tests.txt" || true
echo "held tests: $held found, 0 run"
echo "other tests: $((found - held)) found, $ran run, $(count '^--- PASS: Test') passed," \
    "$(count '^--- FAIL: Test') failed, $skipped skipped"

[ "$ran" -eq $((found - held)) ] || problems+=("not every test ran")
[ "$skipped" -eq 0 ] || problems+=("a test was skipped")
[ "$held" -eq 0 ] || problems+=("held-tests.txt has names")

if [ ${#problems[@]} -gt 0 ]; then
    printf 'NOT A FULL PASS: %s\n' "${problems[@]}"
    exit 1
fi
echo "FULL PASS"
