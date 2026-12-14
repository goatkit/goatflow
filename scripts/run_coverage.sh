#!/usr/bin/env bash
# Measure combined Go unit + integration statement coverage across core packages.
set -uo pipefail

export PATH=/usr/local/go/bin:$PATH
export GOFLAGS="-buildvcs=false"

mkdir -p generated
git config --global --add safe.directory /workspace 2>/dev/null || true
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || {
	echo "run_coverage: must run inside git work tree" >&2
	exit 1
}

MODULE=$(go list -m)
NPROC=$(nproc)
RACE_FLAG=""
if [ "${COVERAGE_RACE:-0}" = "1" ]; then
	RACE_FLAG="-race"
fi

CORE_EXCLUDE='tests/e2e|tests/integration|tests/api|internal/email/integration|internal/platform/template|tools/test-utilities|/examples$|/tmp$'
DB_SYMBOLS='database\.(GetDB|InitTestDB|SetDB|ResetDB|CloseTestDB)'

rm -f generated/coverage-templates.out \
	generated/coverage-unit-nondb.out \
	generated/coverage-unit-db.out \
	generated/coverage-int-internal.out \
	generated/coverage-int-api.out \
	generated/coverage-int-suite.out \
	generated/coverage-unit.out \
	generated/coverage-integration.out \
	generated/coverage.out

ROOTS=()
for d in */; do
	d=${d%/}
	case $d in _* | testdata) continue ;; esac
	git check-ignore -q -- "$d" && continue
	ROOTS+=("./$d/...")
done
compgen -G '*.go' >/dev/null && ROOTS+=(.)

LISTED=$(go list -e "${ROOTS[@]}") || exit 1
CORE_PKGS=$(echo "$LISTED" | grep -Ev "$CORE_EXCLUDE")

DB_FILES=$(git grep -lE "$DB_SYMBOLS" -- '*_test.go' || true)
DB_DIRS=""
if [ -n "$DB_FILES" ]; then
	DB_DIRS=$(echo "$DB_FILES" | xargs -rn1 dirname | sort -u | sed 's|^|./|')
fi

DB_PKGS=""
for d in $DB_DIRS; do
	p=$(go list "$d" 2>/dev/null || true)
	[ -n "$p" ] && DB_PKGS="$DB_PKGS $p"
done
DB_PKGS=$(echo "$DB_PKGS" | tr ' ' '\n' | grep -Fx -f <(echo "$CORE_PKGS" | tr ' ' '\n' | sort -u) | sort -u | tr '\n' ' ')

NON_DB_PKGS="$CORE_PKGS"
if [ -n "$DB_PKGS" ]; then
	NON_DB_PKGS=$(echo "$CORE_PKGS" | tr ' ' '\n' | grep -Fxv -f <(echo "$DB_PKGS" | tr ' ' '\n' | sort -u) | tr '\n' ' ')
fi

status=0
FAILED=""
record_fail() {
	status=1
	FAILED="$FAILED $1"
}

echo "==> [1/4] Template tests coverage..."
go test -timeout=2m -buildvcs=false -count=1 $RACE_FLAG \
	-covermode=atomic -coverprofile=generated/coverage-templates.out \
	-p "$NPROC" ./internal/platform/template/... || record_fail templates

echo "==> [2/4] Non-DB unit packages coverage (parallel -p $NPROC)..."
if [ -n "$NON_DB_PKGS" ]; then
	go test -timeout=15m -buildvcs=false -count=1 $RACE_FLAG \
		-covermode=atomic -coverprofile=generated/coverage-unit-nondb.out \
		-p "$NPROC" $NON_DB_PKGS || record_fail unit-non-db
fi

echo "==> [3/4] DB unit packages coverage (serialized -p 1)..."
if [ -n "$DB_PKGS" ]; then
	go test -timeout=15m -buildvcs=false -count=1 $RACE_FLAG \
		-covermode=atomic -coverprofile=generated/coverage-unit-db.out \
		-p 1 $DB_PKGS || record_fail unit-db
fi

echo "==> [4/4] Integration tests coverage (-tags=integration -p 1)..."
INT_INTERNAL_DIRS=$(git grep -lE '^//go:build[[:space:]]+integration' -- 'internal/*_test.go' 'internal/**/*_test.go' 2>/dev/null | xargs -rn1 dirname | sort -u | grep -Ev '^(internal/platform/auth|internal/platform/search|internal/email/integration|internal/api)$' || true)
INT_INTERNAL_PKGS=""
for d in $INT_INTERNAL_DIRS; do
	p=$(go list -tags=integration "./$d" 2>/dev/null || true)
	[ -n "$p" ] && INT_INTERNAL_PKGS="$INT_INTERNAL_PKGS $p"
done

if [ -n "$INT_INTERNAL_PKGS" ]; then
	go test -timeout=15m -buildvcs=false -tags=integration -count=1 $RACE_FLAG \
		-covermode=atomic -coverpkg=./internal/... -coverprofile=generated/coverage-int-internal.out \
		-p 1 $INT_INTERNAL_PKGS || record_fail int-internal
fi

API_INT_FILES=$(git grep -lE '^//go:build[[:space:]]+integration' -- 'internal/api/*_test.go' 2>/dev/null | grep -v 'ldap_login_integration_test.go' || true)
if [ -n "$API_INT_FILES" ]; then
	API_INT_TESTS=$(grep -hE '^func Test[A-Za-z0-9_]+\(' $API_INT_FILES | sed -E 's/^func (Test[A-Za-z0-9_]+)\(.*/^\1$/' | paste -sd'|' -)
	if [ -n "$API_INT_TESTS" ]; then
		go test -timeout=15m -buildvcs=false -tags=integration -count=1 $RACE_FLAG \
			-covermode=atomic -coverpkg=./internal/... -coverprofile=generated/coverage-int-api.out \
			-p 1 ./internal/api -run "$API_INT_TESTS" || record_fail int-api
	fi
fi

go test -timeout=15m -buildvcs=false -tags=integration -count=1 $RACE_FLAG \
	-covermode=atomic -coverpkg=./internal/... -coverprofile=generated/coverage-int-suite.out \
	-p 1 ./tests/integration/... || record_fail int-suite

if [ "$status" -ne 0 ]; then
	echo "run_coverage: FAILED:$FAILED" >&2
	exit 1
fi

echo "==> Merging coverprofiles..."
python3 scripts/coverage/check_coverage.py --merge generated/coverage-unit.out \
	generated/coverage-templates.out \
	generated/coverage-unit-nondb.out \
	generated/coverage-unit-db.out \
	--ignore-missing

python3 scripts/coverage/check_coverage.py --merge generated/coverage-integration.out \
	generated/coverage-int-internal.out \
	generated/coverage-int-api.out \
	generated/coverage-int-suite.out \
	--ignore-missing

python3 scripts/coverage/check_coverage.py --merge generated/coverage.out \
	generated/coverage-unit.out \
	generated/coverage-integration.out \
	--ignore-missing

echo "==> Combined coverage summary ($MODULE):"
go tool cover -func=generated/coverage.out | tail -n 1
