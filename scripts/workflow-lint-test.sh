#!/usr/bin/env bash
# scripts/workflow-lint-test.sh — fixture regression tests for
# scripts/workflow-lint.sh (including Check 4's docker/build-push-action guard).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LINTER="$ROOT/scripts/workflow-lint.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

go build -C "$ROOT" -o "$TMP/workflowlint" ./scripts/workflowlint
export WORKFLOW_LINT_IMAGE_CHECK="$TMP/workflowlint"

SHA="3d3c42e5aac5ba805825da76410c181273ba90b1"

run_case() {
  local name="$1"
  local expect="$2"
  local dir="$3"
  local pattern="${4:-}"
  local out="$TMP/${name}.out"
  local status=0

  (cd "$dir" && "$LINTER") >"$out" 2>&1 || status=$?

  if [ "$expect" = pass ] && [ "$status" -ne 0 ]; then
    echo "FAIL [$name]: expected pass, got exit $status" >&2
    cat "$out" >&2
    exit 1
  fi
  if [ "$expect" = fail ] && [ "$status" -eq 0 ]; then
    echo "FAIL [$name]: expected failure, got exit 0" >&2
    cat "$out" >&2
    exit 1
  fi
  if [ -n "$pattern" ] && ! grep -qE -- "$pattern" "$out"; then
    echo "FAIL [$name]: output did not match /$pattern/" >&2
    cat "$out" >&2
    exit 1
  fi
}

make_fixture() {
  local name="$1"
  local dir="$TMP/$name"
  mkdir -p "$dir/.github/workflows"
  printf '%s\n' "$dir"
}

# 1. Good fixture: ci.yml-style mode producer + build-push-action, static
#    allowed outputs/tags, non-pushing outputs, and composite action.
dir="$(make_fixture good)"
mkdir -p "$dir/.github/actions/sample"
cat >"$dir/.github/workflows/ci.yml" <<EOF
name: ci
concurrency:
  group: ci-\${{ github.ref }}
  cancel-in-progress: true
on: [pull_request, push]
jobs:
  build:
    runs-on: ubuntu-latest
    env:
      IMAGE: docker/docker-agent
      TEMPLATE: docker/docker-agent-sbx-templates
    steps:
      - uses: actions/checkout@${SHA} # v7.0.1
      - uses: \$/.github/actions/sample
      # Comments mentioning push-by-digest=true or :latest are ignored:
      # echo "image-outputs=type=image,name=\${IMAGE},push-by-digest=true,push=true"
      - id: mode
        run: |
          if [[ "\$PUBLISH" == true ]]; then
            {
              echo "image-outputs=type=image,name=\${IMAGE}:ci-staging,push=true"
              echo "template-outputs=type=image,name=\${TEMPLATE}:ci-staging,push=true"
            } >> "\$GITHUB_OUTPUT"
          else
            {
              echo "image-outputs=type=cacheonly"
              echo "template-outputs=type=cacheonly"
              echo "record-upload=\$([[ "\$builder" == cloud ]] && echo true || echo false)"
            } >> "\$GITHUB_OUTPUT"
          fi
      - uses: docker/build-push-action@${SHA} # v7.4.0
        with:
          outputs: \${{ steps.mode.outputs.image-outputs }}
      - uses: docker/build-push-action@${SHA} # v7.4.0
        with:
          outputs: \${{ steps.mode.outputs.template-outputs }}
      - uses: docker/build-push-action@${SHA} # v7.4.0
        with:
          outputs: type=image,name=localhost:5000/org/img:ci-staging,push=true
      - uses: docker/build-push-action@${SHA} # v7.4.0
        with:
          push: true
          tags: docker/a:ci-staging,docker/b:staging
      - uses: docker/build-push-action@${SHA} # v7.4.0
        with:
          push: false
          outputs: type=image,name=docker/docker-agent:latest
EOF
cat >"$dir/.github/actions/sample/action.yml" <<EOF
name: Sample
runs:
  using: composite
  steps:
    - uses: docker/build-push-action@${SHA} # v7.4.0
      with:
        outputs: type=image,name=docker/docker-agent:ci-staging,push=true
EOF
run_case good pass "$dir" "workflow-lint: OK"

# 2. Bad: old ci.yml regression via steps.mode.outputs.image-outputs.
dir="$(make_fixture bad-old-ci)"
cat >"$dir/.github/workflows/ci.yml" <<EOF
name: ci
on: push
jobs:
  image:
    runs-on: ubuntu-latest
    steps:
      - id: mode
        run: |
          {
            echo "image-outputs=type=image,name=\${IMAGE},push-by-digest=true,name-canonical=true,push=true"
          } >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.mode.outputs.image-outputs }}
EOF
run_case bad-old-ci fail "$dir" "push-by-digest=true"
grep -q "untagged name" "$TMP/bad-old-ci.out"

# 3. Bad: static build-push-action violations (:latest, untagged, port-only,
#    type=registry, case-insensitive inputs, dynamic expressions, implicit push).
dir="$(make_fixture bad-static)"
cat >"$dir/.github/workflows/ci.yml" <<EOF
name: ci
on: push
jobs:
  image:
    runs-on: ubuntu-latest
    steps:
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: type=image,name=localhost:5000/docker/docker-agent,push=true
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: type=registry,name=example/reg:latest
      - uses: docker/build-push-action@${SHA}
        with:
          Push: true
          Outputs: type=image,name=example/mixed-case:latest
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ github.ref == 'refs/heads/main' && 'type=image,name=example/cond:latest,push=true' || 'type=cacheonly' }}
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: type=image,name=example/widget:ci-staging,push=true
          tags: example/widget:latest
      - uses: docker/build-push-action@${SHA}
        with:
          push: \${{ inputs.publish }}
          tags: example/dyn-push:latest
EOF
run_case bad-static fail "$dir" "untagged name"
grep -q "example/reg:latest" "$TMP/bad-static.out"
grep -q "example/mixed-case:latest" "$TMP/bad-static.out"
grep -q "cannot be statically verified" "$TMP/bad-static.out"
grep -q "example/widget:latest" "$TMP/bad-static.out"
grep -q "example/dyn-push:latest" "$TMP/bad-static.out"

# 4. Bad: producer step fail-closed boundaries (brace expansion, ANSI-C quoting,
#    heredoc, multiline quoted echo, printf, dynamic value).
dir="$(make_fixture bad-producer)"
cat >"$dir/.github/workflows/ci.yml" <<EOF
name: ci
on: push
jobs:
  image:
    runs-on: ubuntu-latest
    steps:
      - id: brace
        run: echo image-outputs=type=image,name=example/brace:{a,latest},push=true >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.brace.outputs.image-outputs }}
      - id: ansic
        run: echo \$'image-outputs=type=cacheonly\x00' >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.ansic.outputs.image-outputs }}
      - id: heredoc
        run: |
          echo "image-outputs<<EOF" >> "\$GITHUB_OUTPUT"
          echo "type=image,name=example/hd:latest,push=true" >> "\$GITHUB_OUTPUT"
          echo "EOF" >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.heredoc.outputs.image-outputs }}
      - id: multiline
        run: |
          echo "other=1
          image-outputs=type=image,name=example/ml:latest,push=true" >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.multiline.outputs.image-outputs }}
      - id: casevar
        run: |
          echo "image-outputs=type=cacheonly" >> "\$GITHUB_OUTPUT"
          echo "IMAGE-OUTPUTS=type=image,name=example/casevar:latest,push=true" >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.casevar.outputs.image-outputs }}
      - id: shesc
        shell: sh
        run: |
          echo "image-outputs=type=cacheonly" >> "\$GITHUB_OUTPUT"
          echo 'other=1\012\151mage-outputs=type=image,name=example/shesc:latest,push=true' >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.shesc.outputs.image-outputs }}
      - id: dyn
        run: echo "image-outputs=\$DYNAMIC" >> "\$GITHUB_OUTPUT"
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: \${{ steps.dyn.outputs.image-outputs }}
EOF
run_case bad-producer fail "$dir" "brace syntax"
grep -q "ANSI-C quoting" "$TMP/bad-producer.out"
grep -q "heredoc syntax" "$TMP/bad-producer.out"
grep -q "unbalanced quotes" "$TMP/bad-producer.out"
grep -q "example/casevar:latest" "$TMP/bad-producer.out"
grep -q "writes to GITHUB_OUTPUT outside supported" "$TMP/bad-producer.out"
grep -q "cannot be statically verified" "$TMP/bad-producer.out"

# 5. Bad: build-push-action inside a composite action (exact file:line).
dir="$(make_fixture bad-action)"
mkdir -p "$dir/.github/actions/bad"
cat >"$dir/.github/workflows/ci.yml" <<'EOF'
name: ci
on: push
jobs:
  noop:
    runs-on: ubuntu-latest
    steps:
      - run: echo ok
EOF
cat >"$dir/.github/actions/bad/action.yml" <<EOF
name: Bad
runs:
  using: composite
  steps:
    - uses: docker/build-push-action@${SHA}
      with:
        outputs: type=image,name=docker/docker-agent:latest,push=true
EOF
run_case bad-action fail "$dir" "\.github/actions/bad/action\.yml:7:.*directly to :latest"

# 6. Default `go run` invocation path when WORKFLOW_LINT_IMAGE_CHECK is unset.
dir="$(make_fixture bad-default-gorun)"
cat >"$dir/.github/workflows/ci.yml" <<EOF
name: ci
on: push
jobs:
  image:
    runs-on: ubuntu-latest
    steps:
      - uses: docker/build-push-action@${SHA}
        with:
          outputs: type=image,name=example/default-gorun:latest,push=true
EOF
WORKFLOW_LINT_IMAGE_CHECK="" run_case bad-default-gorun fail "$dir" "example/default-gorun:latest"

# 7. Pre-existing rules still fire (concurrency, SHA pin, broken payload).
dir="$(make_fixture bad-existing-rules)"
cat >"$dir/.github/workflows/pr.yml" <<'EOF'
name: pr
on: pull_request
jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: echo "${{ github.event.issue.type }}"
EOF
run_case bad-existing-rules fail "$dir" "no concurrency: block"
grep -q "not pinned by a 40-char SHA" "$TMP/bad-existing-rules.out"
grep -q "github.event.issue.type" "$TMP/bad-existing-rules.out"

printf '%s\n' 'workflow-lint-test.sh: OK'
