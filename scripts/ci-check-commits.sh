#!/usr/bin/env bash
# Fails when a pull request has a commit without a GitHub-verified signature or
# a DCO sign-off. It reads live PR data, so after adding a signing key to GitHub
# re-running the job is enough.
set -euo pipefail

: "${GH_REPO:?GH_REPO is required}"
: "${PR_NUMBER:?PR_NUMBER is required}"

# shellcheck disable=SC2016 # GraphQL variables
readonly QUERY='
  query($owner: String!, $name: String!, $number: Int!, $endCursor: String) {
    repository(owner: $owner, name: $name) {
      pullRequest(number: $number) {
        baseRefName
        commits(first: 100, after: $endCursor) {
          totalCount
          pageInfo { hasNextPage endCursor }
          nodes {
            commit {
              oid
              message
              parents { totalCount }
              author { user { login } }
              signature { isValid state }
            }
          }
        }
      }
    }
  }'

# Merge commits and bots cannot certify the DCO, so only signatures apply to them.
# shellcheck disable=SC2016 # jq variables
readonly PROBLEMS='
  def dco_exempt:
    .parents.totalCount > 1 or ((.author.user.login // "") | endswith("[bot]"));

  [.[].data.repository.pullRequest.commits] as $pages
  | [$pages[].nodes[].commit] as $commits
  | if ($commits | length) == 0 or ($commits | length) != $pages[0].totalCount
    then error("incomplete commit list: got \($commits | length) of \($pages[0].totalCount)")
    else $commits[] end
  | [
      (if .signature == null then "not signed"
       elif .signature.isValid then empty
       else "signature not verified by GitHub (\(.signature.state))" end),
      (if dco_exempt or (.message | test("(^|\n)signed-off-by: [^\n]+ <[^\n]+>"; "i")) then empty
       else "no Signed-off-by trailer" end)
    ] as $problems
  | select($problems | length > 0)
  | "| \(.oid[0:9]) | \($problems | join("; ")) |"'

pages="$(gh api graphql --paginate -f query="$QUERY" \
  -f owner="${GH_REPO%%/*}" -f name="${GH_REPO#*/}" -F number="$PR_NUMBER")"
problems="$(jq -rs "$PROBLEMS" <<< "$pages")"

if [ -z "$problems" ]; then
  echo 'Every commit has a verified signature and a DCO sign-off.'
  exit 0
fi

base="$(jq -rs '.[0].data.repository.pullRequest.baseRefName' <<< "$pages")"
{
  printf '### Commits to fix\n\n| commit | problem |\n|---|---|\n%s\n\n' "$problems"
  printf 'Sign and sign off every commit of the branch, then force-push:\n\n'
  printf '    %s\n' \
    "git fetch https://github.com/$GH_REPO $base" \
    'git rebase -S --signoff FETCH_HEAD' \
    'git push --force-with-lease'
  printf '\nIf a commit is signed but not verified, check that the signing key and your commit email are on your GitHub account, then re-run this job.\n'
  printf '\nSetup: https://docs.github.com/en/authentication/managing-commit-signature-verification/signing-commits\n'
} | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
echo '::error title=Commits::Some commits lack a verified signature or a DCO sign-off; see the job summary.'
exit 1
