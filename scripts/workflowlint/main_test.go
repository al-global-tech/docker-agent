package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSHA = "c3c9e263c25d99ce0380d002d59b67737d91b0dc"

func TestRepoWorkflowsPass(t *testing.T) {
	findings, err := lintRoot(filepath.Join("..", ".."))
	require.NoError(t, err)
	assert.Empty(t, findings)
}

func TestBuildPushActionStaticOutputs(t *testing.T) {
	t.Run("valid static configurations pass", func(t *testing.T) {
		yml := `
name: ci
on: push
jobs:
  image:
    runs-on: ubuntu-latest
    steps:
      # Commented-out bad config is ignored:
      # outputs: type=image,name=docker/docker-agent,push-by-digest=true,push=true
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent:ci-staging,push=true
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=localhost:5000/org/img:ci-staging,push=true
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent:ci-staging,push-by-digest=false,push=true
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: 'type=image,"name=docker/a:ci-staging,docker/b:staging",push=true'
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=cacheonly
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent:latest,push=false
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent
      - uses: docker/build-push-action@` + testSHA + `
        with:
          push: true
          tags: |
            docker/a:ci-staging
            docker/b:staging,docker/c:v1
      - uses: docker/build-push-action@` + testSHA + `
        with:
          push: false
          tags: docker/docker-agent:latest
          outputs: type=local,dest=/tmp/out
`
		findings := checkYAMLBytes(".github/workflows/ci.yml", []byte(yml))
		assert.Empty(t, findings)
	})

	cases := []struct {
		name    string
		yaml    string
		wantMsg string
	}{
		{
			name: "push-by-digest=true rejected",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent:ci-staging,push-by-digest=true,push=true
`,
			wantMsg: "push-by-digest=true",
		},
		{
			name: "bare push-by-digest and bare push rejected",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent:ci-staging,push-by-digest,push
`,
			wantMsg: "push-by-digest=true",
		},
		{
			name: "untagged name rejected",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent,push=true
`,
			wantMsg: "untagged name",
		},
		{
			name: "registry host:port without tag rejected",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=localhost:5000/docker/docker-agent,push=true
`,
			wantMsg: "untagged name",
		},
		{
			name: "digest-only name rejected",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef,push=true
`,
			wantMsg: "digest-qualified",
		},
		{
			name: "direct :latest rejected",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=docker/docker-agent:latest,push=true
`,
			wantMsg: "directly to :latest",
		},
		{
			name: "type=registry implies push even with push=false",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=registry,name=example/reg:latest,push=false
`,
			wantMsg: "example/reg:latest",
		},
		{
			name: "attributes before type= still checked",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: push=true,name=example/before-type:latest,type=image
`,
			wantMsg: "example/before-type:latest",
		},
		{
			name: "multi-name CSV catches second :latest entry",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: 'type=image,"name=docker/a:ci-staging,docker/b:latest",push=true'
`,
			wantMsg: "docker/b:latest",
		},
		{
			name: "multiline outputs block checks every line",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: |
            type=local,dest=/tmp/out
            type=image,name=example/multiline-output:latest,push=true
`,
			wantMsg: "example/multiline-output:latest",
		},
		{
			name: "dynamic attribute key fails closed",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=example/safe:ci-staging,${KEY}=true
`,
			wantMsg: "dynamic Buildx output attribute",
		},
		{
			name: "arbitrary GitHub expression in with.outputs fails closed",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ github.ref == 'refs/heads/main' && 'type=image,name=example/cond:latest,push=true' || 'type=cacheonly' }}
`,
			wantMsg: "cannot be statically verified",
		},
		{
			name: "case-insensitive with keys handled",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          Push: true
          Outputs: type=image,name=example/mixed-case:latest
`,
			wantMsg: "example/mixed-case:latest",
		},
		{
			name: "dynamic with.push treated as potentially pushing",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          push: ${{ inputs.publish }}
          outputs: type=image,name=example/dyn-push:latest
`,
			wantMsg: "example/dyn-push:latest",
		},
		{
			name: "implicit push via with.push validates CSV with.tags",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          push: true
          tags: example/safe:ci-staging,example/untagged
`,
			wantMsg: "untagged name",
		},
		{
			name: "implicit push with type=local still validates with.tags",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          push: true
          tags: example/implicit-local:latest
          outputs: type=local,dest=/tmp/out
`,
			wantMsg: "example/implicit-local:latest",
		},
		{
			name: "dynamic with.tags on pushing step fails closed",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          push: true
          tags: ${{ steps.meta.outputs.tags }}
`,
			wantMsg: "dynamic or malformed `with.tags`",
		},
		{
			name: "with.tags overrides safe exporter name on pushing build",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=example/widget:ci-staging,push=true
          tags: example/widget:latest
`,
			wantMsg: "example/widget:latest",
		},
		{
			name: "dynamic with.tags combined with pushing image exporter fails closed",
			yaml: `
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: type=image,name=example/widget:ci-staging,push=true
          tags: ${{ steps.meta.outputs.tags }}
`,
			wantMsg: "dynamic or malformed `with.tags`",
		},
		{
			name: "YAML anchor and merge key resolved",
			yaml: `
x-defaults: &build_defaults
  push: true
  tags: example/from-anchor:latest
jobs:
  j:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          <<: *build_defaults
`,
			wantMsg: "example/from-anchor:latest",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := checkYAMLBytes(".github/workflows/ci.yml", []byte(tc.yaml))
			require.NotEmpty(t, findings)
			assert.Contains(t, joinFindings(findings), tc.wantMsg)
		})
	}
}

func TestStepOutputIndirection(t *testing.T) {
	t.Run("ci.yml pattern passes", func(t *testing.T) {
		yml := `
jobs:
  image:
    steps:
      - id: mode
        run: |
          # comment with echo "image-outputs=type=image,name=${IMAGE}:latest,push=true"
          if [[ "$PUBLISH" == true ]]; then
            {
              echo "publish=true"
              echo "image-outputs=type=image,name=${IMAGE}:ci-staging,push=true"
              echo "template-outputs=type=image,name=${TEMPLATE}:ci-staging,push=true"
              echo "record-upload=false"
            } >> "$GITHUB_OUTPUT"
          else
            {
              echo "publish=false"
              echo "image-outputs=type=cacheonly"
              echo "template-outputs=type=cacheonly"
              echo "record-upload=$([[ "$builder" == cloud ]] && echo true || echo false)"
            } >> "$GITHUB_OUTPUT"
          fi
          echo "platforms=linux/amd64" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.template-outputs }}
`
		findings := checkYAMLBytes(".github/workflows/ci.yml", []byte(yml))
		assert.Empty(t, findings)
	})

	t.Run("short output key does not collide with hyphenated sibling key", func(t *testing.T) {
		yml := `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          echo "outputs=type=image,name=${IMAGE}:ci-staging,push=true" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.outputs }}
`
		findings := checkYAMLBytes(".github/workflows/ci.yml", []byte(yml))
		assert.Empty(t, findings)
	})

	cases := []struct {
		name    string
		yaml    string
		wantMsg string
	}{
		{
			name: "old ci.yml regression (push-by-digest + untagged) caught",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          {
            echo "image-outputs=type=image,name=${IMAGE},push-by-digest=true,name-canonical=true,push=true"
          } >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "push-by-digest=true",
		},
		{
			name: "dynamic producer value fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: echo "image-outputs=$DYNAMIC" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "cannot be statically verified",
		},
		{
			name: "shell brace expansion in tag fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: echo image-outputs=type=image,name=example/brace:{ci-staging,latest},push=true >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "brace syntax",
		},
		{
			name: "shell brace expansion on key name fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          echo {other,image-outputs}=type=image,name=example/brace-key:latest,push=true >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "brace syntax",
		},
		{
			name: "ANSI-C NUL quoting fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          echo $'image-outputs=type=image,name=example/ansic:latest,push=true\x00ignored' >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "ANSI-C quoting",
		},
		{
			name: "heredoc output write fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          cat <<EOF >> "$GITHUB_OUTPUT"
          image-outputs=type=image,name=example/heredoc:latest,push=true
          EOF
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "heredoc syntax",
		},
		{
			name: "GitHub multiline key<<EOF output fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs<<EOF" >> "$GITHUB_OUTPUT"
          echo "type=image,name=example/gh-heredoc:latest,push=true" >> "$GITHUB_OUTPUT"
          echo "EOF" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "heredoc syntax",
		},
		{
			name: "line continuation in producer fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" \
            >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "line continuation",
		},
		{
			name: "multiline quoted echo fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          echo "other=1
          image-outputs=type=image,name=example/multiline-echo:latest,push=true" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "unbalanced quotes",
		},
		{
			name: "printf escape injection fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          printf 'other=1\012image-outputs=type=image,name=example/printf:latest,push=true\n' >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "printf, eval, or echo flags",
		},
		{
			name: "echo -e escape injection fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          echo -e 'other=1\nimage-outputs=type=image,name=example/echo-e:latest,push=true' >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "printf, eval, or echo flags",
		},
		{
			name: "non-echo command inside output group fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          {
            echo "image-outputs=type=cacheonly"
            cat /tmp/override
          } >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "inside output group",
		},
		{
			name: "chained command inside output group fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          {
            echo "image-outputs=type=cacheonly"
            echo "other=1" && cat "/tmp/override"
          } >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "inside output group",
		},
		{
			name: "GitHub expression inside producer run fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: echo "image-outputs=${{ inputs.out }}" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "textual interpolation",
		},
		{
			name: "non-POSIX producer shell fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        shell: pwsh
        run: echo "image-outputs=type=cacheonly" >> "$env:GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "non-POSIX shell",
		},
		{
			name: "case-variant output key in producer caught",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          echo "IMAGE-OUTPUTS=type=image,name=example/case-override:latest,push=true" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "example/case-override:latest",
		},
		{
			name: "case-variant step ID resolved",
			yaml: `
jobs:
  image:
    steps:
      - id: Mode
        run: echo "image-outputs=type=image,name=example/case-step-id:latest,push=true" >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "example/case-step-id:latest",
		},
		{
			name: "POSIX sh sibling echo backslash escape injection fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        shell: sh
        run: |
          echo "image-outputs=type=cacheonly" >> "$GITHUB_OUTPUT"
          echo 'other=1\012\151mage-outputs=type=image,name=example/sh-esc:latest,push=true' >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "writes to GITHUB_OUTPUT outside supported",
		},
		{
			name: "sibling echo backslash escape inside output group fails closed",
			yaml: `
jobs:
  image:
    steps:
      - id: mode
        shell: sh
        run: |
          {
            echo "image-outputs=type=cacheonly"
            echo 'other=1\n\151mage-outputs=type=image,name=example/sh-group-esc:latest,push=true'
          } >> "$GITHUB_OUTPUT"
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.mode.outputs.image-outputs }}
`,
			wantMsg: "inside output group",
		},
		{
			name: "missing prior producer step fails closed",
			yaml: `
jobs:
  image:
    steps:
      - uses: docker/build-push-action@` + testSHA + `
        with:
          outputs: ${{ steps.missing.outputs.image-outputs }}
`,
			wantMsg: `no prior ` + "`run:`" + ` step with id "missing"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := checkYAMLBytes(".github/workflows/ci.yml", []byte(tc.yaml))
			require.NotEmpty(t, findings)
			assert.Contains(t, joinFindings(findings), tc.wantMsg)
		})
	}
}

func TestExplicitScopeBoundaries(t *testing.T) {
	t.Run("composite action build-push-action reports exact file and line", func(t *testing.T) {
		tmp := t.TempDir()
		actionDir := filepath.Join(tmp, ".github", "actions", "bad")
		require.NoError(t, os.MkdirAll(actionDir, 0o755))
		actionYML := `name: Bad
runs:
  using: composite
  steps:
    - uses: docker/build-push-action@` + testSHA + `
      with:
        outputs: type=image,name=docker/docker-agent:latest,push=true
`
		require.NoError(t, os.WriteFile(filepath.Join(actionDir, "action.yml"), []byte(actionYML), 0o600))

		findings, err := lintRoot(tmp)
		require.NoError(t, err)
		require.Len(t, findings, 1)
		assert.Equal(t, ".github/actions/bad/action.yml", findings[0].file)
		assert.Equal(t, 7, findings[0].line)
		assert.Contains(t, findings[0].msg, "directly to :latest")
	})

	t.Run("unreferenced run steps are outside scope and not parsed as Bash", func(t *testing.T) {
		yml := `
jobs:
  unrelated:
    steps:
      - run: |
          cat <<'EOF'
          not a build-push-action step; arbitrary shell is explicitly outside scope
          EOF
          echo $'hello\x00world'
`
		findings := checkYAMLBytes(".github/workflows/ci.yml", []byte(yml))
		assert.Empty(t, findings)
	})
}

func joinFindings(findings []finding) string {
	lines := make([]string, len(findings))
	for i, f := range findings {
		lines[i] = f.String()
	}
	return strings.Join(lines, "\n")
}
