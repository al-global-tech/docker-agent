#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir "$TMP/bin"

cat > "$TMP/bin/gh" << 'MOCK'
#!/usr/bin/env bash
cat "$GH_MOCK_RESPONSE"
MOCK
chmod +x "$TMP/bin/gh"

fail() {
  echo "ci-check-commits-test.sh: $1" >&2
  cat "$TMP/out" >&2
  exit 1
}

# commit OID SIGNATURE_STATE MESSAGE [LOGIN] [PARENTS]
commit() {
  jq -cn --arg oid "$1" --arg state "$2" --arg message "$3" --arg login "${4:-dev}" --argjson parents "${5:-1}" '
    {commit: {oid: $oid, message: $message, parents: {totalCount: $parents}, author: {user: {login: $login}},
      signature: (if $state == "NONE" then null else {isValid: ($state == "VALID"), state: $state} end)}}'
}

# page TOTAL_COUNT, with commits on stdin
page() {
  jq -cs --argjson total "$1" '
    {data: {repository: {pullRequest: {baseRefName: "main", commits: {totalCount: $total, nodes: .}}}}}'
}

check() {
  PATH="$TMP/bin:$PATH" GH_MOCK_RESPONSE="$TMP/response" GH_REPO=docker/docker-agent PR_NUMBER=1 \
    GITHUB_STEP_SUMMARY="$TMP/summary" "$ROOT/scripts/ci-check-commits.sh" > "$TMP/out" 2>&1
}

signoff=$'\n\nSigned-off-by: Dev <dev@example.com>'

{
  commit 1111111111 VALID "fix: one$signoff"
  commit 2222222222 VALID "Merge branch 'main'" dev 2
  commit 3333333333 VALID 'chore: refresh' 'github-actions[bot]'
} | page 3 > "$TMP/response"
check || fail 'compliant commits must pass'

{
  { commit 1111111111 VALID "fix: one$signoff"; commit 2222222222 NONE "fix: two$signoff"; } | page 5
  {
    commit 3333333333 UNKNOWN_KEY 'fix: three'
    commit 4444444444 VALID 'fix: mention Signed-off-by: Dev <dev@example.com> inline'
    commit 5555555555 NONE 'chore: refresh' 'github-actions[bot]'
  } | page 5
} > "$TMP/response"
if check; then fail 'non-compliant commits must fail'; fi
diff -u - <(grep -E '^\| [0-9]' "$TMP/summary") << 'EOF' || fail 'unexpected problems'
| 222222222 | not signed |
| 333333333 | signature not verified by GitHub (UNKNOWN_KEY); no Signed-off-by trailer |
| 444444444 | no Signed-off-by trailer |
| 555555555 | not signed |
EOF
grep -qx '    git rebase -S --signoff FETCH_HEAD' "$TMP/summary" || fail 'the summary must print the fix'

commit 1111111111 VALID "fix: one$signoff" | page 2 > "$TMP/response"
if check; then fail 'a truncated commit list must fail'; fi
grep -q 'incomplete commit list' "$TMP/out" || fail 'a truncated commit list must be reported'

echo 'ci-check-commits-test.sh: OK'
