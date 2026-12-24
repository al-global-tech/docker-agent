// Command workflowlint enforces Check 4 (image-output-push) of
// scripts/workflow-lint.sh across .github/workflows/*.{yml,yaml} and
// .github/actions/*/action.{yml,yaml}.
//
// Supported scope (targeted regression guard for docker/build-push-action
// configurations — not a general Bash or GitHub Actions expression evaluator):
//
//  1. `docker/build-push-action` steps in workflows and composite actions:
//     inspects `with.outputs`, `with.push`, and `with.tags` (resolving YAML
//     anchors/aliases/merge keys and case-insensitive `with:` input names,
//     step IDs, and step output keys).
//  2. `with.outputs` accepts static Buildx CSV output lines or a pure
//     `${{ steps.<id>.outputs.<key> }}` reference to an earlier POSIX `run:`
//     step in the same job/action that sets `<key>` via simple single-line
//     `echo "<key>=<value>"` statements (directly or inside a `{ ... } >>
//     "$GITHUB_OUTPUT"` block, as in `.github/workflows/ci.yml`).
//  3. Rejects pushing `type=image` / `type=registry` outputs that set
//     `push-by-digest=true` (or bare/dynamic `push-by-digest`), push an
//     untagged/digest-only/dynamic image name, or push `:latest`. Validates
//     `with.tags` both on implicit `with.push` pushes and whenever `with.tags`
//     is combined with a pushing image exporter (Buildx overrides `name=` with
//     `--tag`).
//
// Fail-closed boundaries within supported scope:
//   - Unsupported `${{ ... }}` expressions in `with.outputs` (anything other
//     than static lines or a pure `${{ steps.<id>.outputs.<key> }}`).
//   - Ambiguous/dynamic `with.push`, `with.tags` (when pushing), `type`,
//     `push`, `push-by-digest`, `name`, or attribute keys.
//   - Unsupported shell syntax inside a referenced `steps.<id>` producer step:
//     `${{ ... }}` interpolation, non-POSIX `shell:`, heredocs (`<<`), ANSI-C
//     quoting (`$'`), trailing-backslash line continuations, unbalanced or
//     multiline quotes, backslash escapes in `echo` output writes (which POSIX
//     `sh` `echo` can expand into extra records), `printf`, `eval`, `echo`
//     flags (`-e`, `-n`, etc.), brace syntax outside `${VAR}`, dynamic output
//     keys, non-`echo` writes to `GITHUB_OUTPUT`, or non-matching references
//     to `<key>`.
//
// Explicitly outside static scope (not parsed or claimed as enforced):
//   - Direct `docker [buildx] build` commands in `run:` steps or arbitrary
//     Bash scripts not referenced by `docker/build-push-action`.
//   - External scripts, Makefiles, Docker Bake HCL/JSON files, or actions
//     other than `docker/build-push-action`.
//   - Runtime values of environment variables (a simple `${VAR}:static-tag`
//     or `$VAR:static-tag` repository prefix is accepted when `:static-tag`
//     is a non-`:latest` literal) or runtime output of commands executed for
//     other output keys in a producer step.
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

var (
	reStepOutputRef  = regexp.MustCompile(`^\$\{\{\s*steps\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\s*\}\}$`)
	reValidOCITag    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	reStaticKey      = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	reUnsupportedCmd = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(?:printf|eval)(?:$|[^A-Za-z0-9_-])|(?:^|[^A-Za-z0-9_-])echo[ \t]+-`)
	reDynamicEcho    = regexp.MustCompile("(?:^|[^A-Za-z0-9_-])echo[ \t]+[\"']?[$`]")
	reOutputRedirect = regexp.MustCompile(`[ \t]+>>?[ \t]*(?:"\$GITHUB_OUTPUT"|"\$\{GITHUB_OUTPUT\}"|\$GITHUB_OUTPUT|\$\{GITHUB_OUTPUT\})$`)
	reGroupClose     = regexp.MustCompile(`^\}(?:[ \t]+>>?[ \t]*(?:"\$GITHUB_OUTPUT"|"\$\{GITHUB_OUTPUT\}"|\$GITHUB_OUTPUT|\$\{GITHUB_OUTPUT\}))?$`)
)

type finding struct {
	file string
	line int
	msg  string
}

func (f finding) String() string {
	if f.line > 0 {
		return fmt.Sprintf("%s:%d: %s", f.file, f.line, f.msg)
	}
	return fmt.Sprintf("%s: %s", f.file, f.msg)
}

func main() {
	root := flag.String("root", ".", "repository root containing .github/workflows and .github/actions")
	flag.Parse()

	findings, err := lintRoot(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "workflowlint: %v\n", err)
		os.Exit(2)
	}
	for _, f := range findings {
		fmt.Println(f.String())
	}
	if len(findings) > 0 {
		os.Exit(1)
	}
}

func lintRoot(root string) ([]finding, error) {
	patterns := []string{
		filepath.Join(".github", "workflows", "*.yml"),
		filepath.Join(".github", "workflows", "*.yaml"),
		filepath.Join(".github", "actions", "*", "action.yml"),
		filepath.Join(".github", "actions", "*", "action.yaml"),
	}

	var relFiles []string
	for _, pat := range patterns {
		matches, err := filepath.Glob(filepath.Join(root, pat))
		if err != nil {
			return nil, fmt.Errorf("glob %s: %w", pat, err)
		}
		for _, m := range matches {
			if info, err := os.Stat(m); err != nil || info.IsDir() {
				continue
			}
			rel, err := filepath.Rel(root, m)
			if err != nil {
				return nil, fmt.Errorf("relative path for %s: %w", m, err)
			}
			relFiles = append(relFiles, filepath.ToSlash(rel))
		}
	}
	slices.Sort(relFiles)
	relFiles = slices.Compact(relFiles)

	var findings []finding
	for _, rel := range relFiles {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", rel, err)
		}
		findings = append(findings, checkYAMLBytes(rel, data)...)
	}
	return findings, nil
}

func checkYAMLBytes(relPath string, data []byte) []finding {
	file, err := parser.ParseBytes(data, 0)
	if err != nil {
		return []finding{{file: relPath, line: 1, msg: fmt.Sprintf("failed to parse YAML: %v", err)}}
	}
	w := &yamlWalker{file: relPath, anchors: make(map[string]ast.Node), seen: make(map[finding]bool)}
	for _, doc := range file.Docs {
		if doc != nil && doc.Body != nil {
			w.collectAnchors(doc.Body)
		}
	}
	for _, doc := range file.Docs {
		if doc != nil && doc.Body != nil {
			w.walkNode(doc.Body, "")
		}
	}
	return w.findings
}

type stepRecord struct {
	id, shell, runText string
	runLine            int
	runLiteral, hasRun bool
}

type yamlWalker struct {
	file     string
	anchors  map[string]ast.Node
	findings []finding
	seen     map[finding]bool
}

func (w *yamlWalker) add(line int, msg string) {
	f := finding{file: w.file, line: line, msg: msg}
	if !w.seen[f] {
		w.seen[f] = true
		w.findings = append(w.findings, f)
	}
}

func (w *yamlWalker) collectAnchors(node ast.Node) {
	switch n := node.(type) {
	case *ast.AnchorNode:
		if n.Name != nil {
			if name, ok := scalarString(n.Name); ok {
				w.anchors[name] = n.Value
			}
		}
		w.collectAnchors(n.Value)
	case *ast.TagNode:
		w.collectAnchors(n.Value)
	case *ast.MappingNode:
		for _, mv := range n.Values {
			w.collectAnchors(mv)
		}
	case *ast.MappingValueNode:
		w.collectAnchors(n.Value)
	case *ast.SequenceNode:
		for _, v := range n.Values {
			w.collectAnchors(v)
		}
	}
}

func (w *yamlWalker) unwrap(node ast.Node) ast.Node {
	var visited map[string]bool
	for node != nil {
		switch n := node.(type) {
		case *ast.AnchorNode:
			node = n.Value
		case *ast.TagNode:
			node = n.Value
		case *ast.AliasNode:
			name, ok := scalarString(n.Value)
			if !ok {
				return nil
			}
			if visited == nil {
				visited = make(map[string]bool)
			}
			if visited[name] {
				return nil
			}
			visited[name] = true
			node = w.anchors[name]
		default:
			return node
		}
	}
	return nil
}

func (w *yamlWalker) mappingEntries(m *ast.MappingNode) []*ast.MappingValueNode {
	var merged []*ast.MappingValueNode
	for _, mv := range m.Values {
		_, isMerge := mv.Key.(*ast.MergeKeyNode)
		if key, _ := scalarString(mv.Key); isMerge || key == "<<" {
			switch mn := w.unwrap(mv.Value).(type) {
			case *ast.MappingNode:
				merged = append(merged, w.mappingEntries(mn)...)
			case *ast.SequenceNode:
				for _, elem := range slices.Backward(mn.Values) {
					if sub, ok := w.unwrap(elem).(*ast.MappingNode); ok {
						merged = append(merged, w.mappingEntries(sub)...)
					}
				}
			}
			continue
		}
		merged = append(merged, mv)
	}
	lastIdx := make(map[string]int, len(merged))
	for i, mv := range merged {
		if key, ok := scalarString(mv.Key); ok {
			lastIdx[key] = i
		}
	}
	out := make([]*ast.MappingValueNode, 0, len(merged))
	for i, mv := range merged {
		if key, ok := scalarString(mv.Key); ok && lastIdx[key] != i {
			continue
		}
		out = append(out, mv)
	}
	return out
}

func (w *yamlWalker) lookupMapping(m *ast.MappingNode, want string) ast.Node {
	for _, mv := range w.mappingEntries(m) {
		if key, _ := scalarString(mv.Key); key == want {
			return w.unwrap(mv.Value)
		}
	}
	return nil
}

func (w *yamlWalker) defaultShellFromMapping(m *ast.MappingNode, inherited string) string {
	dm, ok := w.lookupMapping(m, "defaults").(*ast.MappingNode)
	if !ok {
		return inherited
	}
	rm, ok := w.lookupMapping(dm, "run").(*ast.MappingNode)
	if !ok {
		return inherited
	}
	if sh, ok := scalarString(w.lookupMapping(rm, "shell")); ok {
		return sh
	}
	return inherited
}

func (w *yamlWalker) walkNode(node ast.Node, defaultShell string) {
	node = w.unwrap(node)
	switch n := node.(type) {
	case *ast.MappingNode:
		curShell := w.defaultShellFromMapping(n, defaultShell)
		for _, mv := range w.mappingEntries(n) {
			key, _ := scalarString(mv.Key)
			if key == "steps" {
				if seq, ok := w.unwrap(mv.Value).(*ast.SequenceNode); ok {
					w.walkStepList(seq.Values, curShell)
					continue
				}
			}
			w.walkNode(mv.Value, curShell)
		}
	case *ast.MappingValueNode:
		w.walkNode(n.Value, defaultShell)
	case *ast.SequenceNode:
		for _, elem := range n.Values {
			w.walkNode(elem, defaultShell)
		}
	}
}

func (w *yamlWalker) walkStepList(steps []ast.Node, defaultShell string) {
	priorSteps := make(map[string]*stepRecord)
	for _, elem := range steps {
		if rec := w.walkStep(elem, defaultShell, priorSteps); rec != nil && rec.id != "" {
			priorSteps[strings.ToLower(rec.id)] = rec
		}
	}
}

func (w *yamlWalker) walkStep(node ast.Node, defaultShell string, priorSteps map[string]*stepRecord) *stepRecord {
	node = w.unwrap(node)
	m, ok := node.(*ast.MappingNode)
	if !ok {
		return nil
	}

	rec := &stepRecord{shell: defaultShell}
	var stepUses string
	var withNode ast.Node

	for _, mv := range w.mappingEntries(m) {
		key, _ := scalarString(mv.Key)
		val := w.unwrap(mv.Value)
		switch key {
		case "id":
			rec.id, _ = scalarString(val)
		case "shell":
			if sh, ok := scalarString(val); ok {
				rec.shell = sh
			}
		case "uses":
			stepUses, _ = scalarString(val)
		case "run":
			if text, line, ok := scalarStringWithLine(val); ok {
				rec.hasRun, rec.runText, rec.runLine, rec.runLiteral = true, text, line, isLiteralBlock(val)
			}
		case "with":
			withNode = val
		}
	}

	if withNode != nil && isBuildPushAction(stepUses) {
		w.checkBuildPushActionWith(withNode, priorSteps)
	}
	return rec
}

func isBuildPushAction(uses string) bool {
	u := strings.ToLower(strings.TrimSpace(uses))
	return u == "docker/build-push-action" || strings.HasPrefix(u, "docker/build-push-action@")
}

type pushMode int

const (
	pushFalse pushMode = iota
	pushTrue
	pushDynamic
)

type tagSet struct {
	tags    []string
	line    int
	dynamic bool
}

func parseActionPushNode(node ast.Node) (pushMode, int) {
	if node == nil {
		return pushFalse, 0
	}
	line := nodeLine(node)
	switch n := node.(type) {
	case *ast.BoolNode:
		if n.Value {
			return pushTrue, line
		}
		return pushFalse, line
	case *ast.NullNode:
		return pushFalse, line
	case *ast.IntegerNode:
		if n.Token.Value == "0" {
			return pushFalse, line
		}
		if n.Token.Value == "1" {
			return pushTrue, line
		}
		return pushDynamic, line
	}
	text, l, ok := scalarStringWithLine(node)
	if !ok {
		return pushDynamic, line
	}
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "", "false", "0", "f", "no", "off":
		return pushFalse, l
	case "true", "1", "t", "yes", "on":
		return pushTrue, l
	default:
		return pushDynamic, l
	}
}

func parseActionTagsNode(node ast.Node) tagSet {
	if node == nil {
		return tagSet{}
	}
	text, l, ok := scalarStringWithLine(node)
	if !ok {
		if _, isNull := node.(*ast.NullNode); isNull {
			return tagSet{}
		}
		return tagSet{line: nodeLine(node), dynamic: true}
	}
	if strings.Contains(text, "${{") || strings.ContainsRune(text, '\x00') {
		return tagSet{line: l, dynamic: true}
	}
	var tags []string
	for rawLine := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		// docker/build-push-action splits `tags` as a newline- and comma-delimited
		// CSV list (Util.getInputList); fail closed on malformed CSV.
		r := csv.NewReader(strings.NewReader(trimmed))
		r.FieldsPerRecord = -1
		parts, err := r.Read()
		if err != nil {
			return tagSet{line: l, dynamic: true}
		}
		for _, part := range parts {
			if p := strings.TrimSpace(part); p != "" {
				tags = append(tags, p)
			}
		}
	}
	return tagSet{tags: tags, line: l}
}

func mergeTagSets(dst *tagSet, src tagSet) {
	if dst.line == 0 {
		dst.line = src.line
	}
	if src.dynamic {
		dst.dynamic = true
	}
	dst.tags = append(dst.tags, src.tags...)
}

func (w *yamlWalker) checkBuildPushActionWith(node ast.Node, priorSteps map[string]*stepRecord) {
	if _, isNull := node.(*ast.NullNode); isNull {
		return
	}
	m, ok := node.(*ast.MappingNode)
	if !ok {
		w.add(nodeLine(node), "docker/build-push-action `with` is not a mapping; cannot statically verify image outputs")
		return
	}

	// GitHub Actions matches `with:` input names case-insensitively.
	mayPush, pushLine := false, nodeLine(node)
	var tags tagSet
	var outputsNodes []ast.Node
	for _, mv := range w.mappingEntries(m) {
		key, _ := scalarString(mv.Key)
		val := w.unwrap(mv.Value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "push":
			pMode, l := parseActionPushNode(val)
			if pMode != pushFalse {
				mayPush = true
				pushLine = l
			}
		case "tags":
			mergeTagSets(&tags, parseActionTagsNode(val))
		case "outputs":
			outputsNodes = append(outputsNodes, val)
		}
	}

	hasImageExporter := false
	for _, outputsNode := range outputsNodes {
		text, l, ok := scalarStringWithLine(outputsNode)
		if !ok {
			if _, isNull := outputsNode.(*ast.NullNode); !isNull {
				w.add(nodeLine(outputsNode), "docker/build-push-action `with.outputs` is not a scalar; cannot statically verify image outputs")
				return
			}
			continue
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		trackLines := isLiteralBlock(outputsNode)
		for idx, rawLine := range strings.Split(text, "\n") {
			spec := strings.TrimSpace(rawLine)
			if spec == "" {
				continue
			}
			specLine := l
			if trackLines && l > 0 {
				specLine = l + idx
			}
			if strings.Contains(spec, "${{") {
				match := reStepOutputRef.FindStringSubmatch(spec)
				if match == nil {
					w.add(specLine, "dynamic GitHub expression in docker/build-push-action `with.outputs` cannot be statically verified; use static output lines or a pure `${{ steps.<id>.outputs.<key> }}` reference")
					return
				}
				resolved, errMsg := resolveStepOutputs(priorSteps[strings.ToLower(match[1])], match[1], match[2])
				if errMsg != "" {
					w.add(specLine, errMsg)
					return
				}
				for _, rSpec := range resolved {
					if !w.checkOutputSpec(rSpec.line, rSpec.value, mayPush, tags) && mayPush {
						w.validateTagsForPush(pushLine, tags)
					}
				}
				hasImageExporter = true
				continue
			}
			if w.checkOutputSpec(specLine, spec, mayPush, tags) {
				hasImageExporter = true
			}
		}
	}

	// Buildx treats `with.push: true` without an image exporter as an implicit
	// `type=registry` push of `with.tags`.
	if mayPush && !hasImageExporter {
		w.validateTagsForPush(pushLine, tags)
	}
}

func (w *yamlWalker) checkOutputSpec(line int, spec string, actionMayPush bool, tags tagSet) bool {
	if strings.ContainsRune(spec, '\x00') {
		w.add(line, "Buildx output spec contains a NUL byte")
		return true
	}
	r := csv.NewReader(strings.NewReader(spec))
	r.FieldsPerRecord = -1
	fields, err := r.Read()
	if err != nil {
		w.add(line, fmt.Sprintf("malformed Buildx output CSV %q: %v", spec, err))
		return true
	}

	var (
		typ          string
		specPush     = pushFalse
		pushByDigest = pushFalse
		names        []string
	)
	for _, rawField := range fields {
		field := strings.TrimSpace(rawField)
		if field == "" {
			continue
		}
		k, v, hasEq := strings.Cut(field, "=")
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		if strings.ContainsAny(key, "$`{}") {
			w.add(line, fmt.Sprintf("dynamic Buildx output attribute %q cannot be statically verified", field))
			return true
		}
		switch key {
		case "type":
			if !hasEq || val == "" || strings.ContainsAny(val, "$`{}") {
				w.add(line, fmt.Sprintf("dynamic or empty Buildx output type %q cannot be statically verified", field))
				return true
			}
			typ = strings.ToLower(val)
		case "push":
			if !hasEq {
				specPush = pushTrue
			} else if m := parseBuildxBool(val); m != pushFalse {
				specPush = m
			}
		case "push-by-digest":
			if !hasEq {
				pushByDigest = pushTrue
			} else if m := parseBuildxBool(val); m != pushFalse {
				pushByDigest = m
			}
		case "name":
			if !hasEq {
				w.add(line, "Buildx output `name` attribute is missing a value")
				return true
			}
			for part := range strings.SplitSeq(val, ",") {
				names = append(names, strings.TrimSpace(part))
			}
		}
	}

	if typ == "" {
		if strings.ContainsAny(spec, "$`{}") || specPush != pushFalse || pushByDigest != pushFalse || len(names) > 0 {
			w.add(line, fmt.Sprintf("Buildx output spec %q cannot be statically verified (missing static `type=`)", spec))
			return true
		}
		return false
	}
	if typ != "image" && typ != "registry" {
		return false
	}

	pushing := typ == "registry" || specPush != pushFalse || actionMayPush
	if !pushing {
		return true
	}

	switch pushByDigest {
	case pushTrue:
		w.add(line, "pushing image output must not set push-by-digest=true (Buildx multi-node merges ignore it and write :latest)")
	case pushDynamic:
		w.add(line, "pushing image output has dynamic push-by-digest value that cannot be statically verified")
	}

	if len(names) == 0 {
		w.validateTagsForPush(line, tags)
		return true
	}
	for _, name := range names {
		w.validateImageRef(line, name, "pushing image output")
	}
	// Buildx overrides an image exporter's `name=` when `--tag` (`with.tags`) is
	// also supplied, so validate `with.tags` whenever present on a pushing build.
	if tags.dynamic || len(tags.tags) > 0 {
		w.validateTagsForPush(line, tags)
	}
	return true
}

func (w *yamlWalker) validateTagsForPush(line int, tags tagSet) {
	errLine := line
	if tags.line > 0 {
		errLine = tags.line
	}
	if tags.dynamic {
		w.add(errLine, "pushing docker/build-push-action has dynamic or malformed `with.tags` that cannot be statically verified")
		return
	}
	if len(tags.tags) == 0 {
		w.add(errLine, "pushing docker/build-push-action has no static image name or `with.tags`")
		return
	}
	for _, tag := range tags.tags {
		w.validateImageRef(errLine, tag, "pushing docker/build-push-action `with.tags`")
	}
}

func (w *yamlWalker) validateImageRef(line int, ref, context string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		w.add(line, context+" has an empty image name")
		return
	}
	if strings.ContainsRune(ref, '@') {
		w.add(line, fmt.Sprintf("%s has untagged or digest-qualified name %q (must use an explicit non-:latest tag)", context, ref))
		return
	}
	lastColon := strings.LastIndexByte(ref, ':')
	lastSlash := strings.LastIndexByte(ref, '/')
	if lastColon <= lastSlash {
		w.add(line, fmt.Sprintf("%s has untagged name %q (Buildx defaults untagged pushes to :latest)", context, ref))
		return
	}
	repo := ref[:lastColon]
	tag := ref[lastColon+1:]
	if !isSafeRepoPrefix(repo) {
		w.add(line, fmt.Sprintf("%s has unsupported or dynamic image name %q", context, ref))
		return
	}
	if tag == "latest" {
		w.add(line, fmt.Sprintf("%s must not push directly to :latest (%q)", context, ref))
		return
	}
	if !reValidOCITag.MatchString(tag) {
		w.add(line, fmt.Sprintf("%s has dynamic or invalid tag in %q (must use an explicit static non-:latest tag)", context, ref))
	}
}

// isSafeRepoPrefix accepts static OCI repository prefixes (including an
// optional registry host:port before the first '/') and simple $VAR / ${VAR}
// repository placeholders, rejecting shell metacharacters or parameter
// expansions such as ${VAR:-default} or brace lists.
func isSafeRepoPrefix(repo string) bool {
	if repo == "" {
		return false
	}
	firstSlash := strings.IndexByte(repo, '/')
	for i := 0; i < len(repo); {
		ch := repo[i]
		if ch == '$' {
			next, ok := consumeSimpleVarRef(repo, i)
			if !ok {
				return false
			}
			i = next
			continue
		}
		if ch == ':' {
			if firstSlash <= 0 || i > firstSlash {
				return false
			}
			i++
			continue
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == '-' || ch == '/' {
			i++
			continue
		}
		return false
	}
	return true
}

func consumeSimpleVarRef(s string, i int) (int, bool) {
	n := len(s)
	if i+1 >= n {
		return 0, false
	}
	if s[i+1] == '{' {
		j := i + 2
		if j >= n || !isIdentStart(s[j]) {
			return 0, false
		}
		j++
		for j < n && isIdentPart(s[j]) {
			j++
		}
		if j >= n || s[j] != '}' {
			return 0, false
		}
		return j + 1, true
	}
	j := i + 1
	if !isIdentStart(s[j]) {
		return 0, false
	}
	j++
	for j < n && isIdentPart(s[j]) {
		j++
	}
	return j, true
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

type resolvedOutput struct {
	value string
	line  int
}

// resolveStepOutputs extracts simple single-line `echo "<key>=<value>"`
// assignments from a referenced POSIX `run:` producer step without attempting
// general Bash parsing. Unsupported shell constructs fail closed.
func resolveStepOutputs(rec *stepRecord, stepID, key string) ([]resolvedOutput, string) {
	fail := func(reason string) ([]resolvedOutput, string) {
		return nil, fmt.Sprintf("cannot statically verify `steps.%s.outputs.%s`: %s", stepID, key, reason)
	}
	if rec == nil || !rec.hasRun {
		return fail(fmt.Sprintf("no prior `run:` step with id %q in this job", stepID))
	}
	if !isPOSIXShell(rec.shell) {
		return fail(fmt.Sprintf("producer step uses non-POSIX shell %q", rec.shell))
	}
	if strings.Contains(rec.runText, "${{") {
		return fail("producer step contains GitHub `${{ ... }}` textual interpolation")
	}
	if strings.ContainsRune(rec.runText, '\x00') {
		return fail("producer step contains a NUL byte")
	}

	var out []resolvedOutput
	inGroup := false

	for idx, rawLine := range strings.Split(rec.runText, "\n") {
		lineNum := rec.runLine
		if rec.runLiteral && rec.runLine > 0 {
			lineNum = rec.runLine + idx
		}
		line := strings.TrimSuffix(rawLine, "\r")
		stripped, unbalanced, trailingBackslash := stripTrailingShellComment(line)
		code := strings.TrimSpace(stripped)
		if code == "" && !unbalanced && !trailingBackslash {
			continue
		}
		if trailingBackslash {
			return fail(fmt.Sprintf("line %d uses line continuation (outside static scope)", lineNum))
		}
		if unbalanced {
			return fail(fmt.Sprintf("line %d has unbalanced quotes or a multiline string (outside static scope)", lineNum))
		}
		if strings.Contains(code, "<<") {
			return fail(fmt.Sprintf("line %d uses heredoc syntax (outside static scope)", lineNum))
		}
		if strings.Contains(code, "$'") {
			return fail(fmt.Sprintf("line %d uses ANSI-C quoting (outside static scope)", lineNum))
		}
		if reUnsupportedCmd.MatchString(code) {
			return fail(fmt.Sprintf("line %d uses printf, eval, or echo flags (outside static scope)", lineNum))
		}
		if hasBraceOutsideVar(code) {
			return fail(fmt.Sprintf("line %d uses brace syntax outside `${VAR}` (outside static scope)", lineNum))
		}
		if code == "{" {
			if inGroup {
				return fail(fmt.Sprintf("line %d opens a nested brace group (outside static scope)", lineNum))
			}
			inGroup = true
			continue
		}
		if reGroupClose.MatchString(code) {
			if !inGroup {
				return fail(fmt.Sprintf("line %d has an unmatched closing brace", lineNum))
			}
			inGroup = false
			continue
		}

		if val, ok := matchKeyEcho(code, key); ok {
			out = append(out, resolvedOutput{value: strings.TrimSpace(val), line: lineNum})
			continue
		}
		if containsKeyRef(code, key) {
			return fail(fmt.Sprintf("line %d references %q outside supported single-line `echo \"%s=...\"` form", lineNum, key, key))
		}
		if reDynamicEcho.MatchString(code) {
			return fail(fmt.Sprintf("line %d uses dynamic `echo` argument (outside static scope)", lineNum))
		}
		if inGroup {
			if !isOtherStaticOutputEcho(code, false) {
				return fail(fmt.Sprintf("line %d inside output group is not a simple static `echo \"<key>=...\"` assignment", lineNum))
			}
			continue
		}
		if strings.Contains(code, "GITHUB_OUTPUT") && !isOtherStaticOutputEcho(code, true) {
			return fail(fmt.Sprintf("line %d writes to GITHUB_OUTPUT outside supported single-line `echo \"<key>=...\"` form", lineNum))
		}
	}

	if inGroup {
		return fail("unclosed `{ ... }` group in producer step")
	}
	if len(out) == 0 {
		return fail(fmt.Sprintf("no static `echo \"%s=...\"` assignment found in step %q", key, stepID))
	}
	return out, ""
}

// stripTrailingShellComment strips an unquoted trailing `# ...` comment from a
// single line and reports unclosed quotes or a trailing-backslash continuation.
func stripTrailingShellComment(line string) (string, bool, bool) {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' {
				if i+1 >= len(line) {
					return line, true, true
				}
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\\':
			if i+1 >= len(line) {
				return line, false, true
			}
			i++
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '#':
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i], false, false
			}
		}
	}
	return line, inSingle || inDouble, false
}

func hasBraceOutsideVar(code string) bool {
	if code == "{" || reGroupClose.MatchString(code) {
		return false
	}
	for i := range len(code) {
		if code[i] == '{' && (i == 0 || code[i-1] != '$') {
			return true
		}
	}
	return false
}

func stripEchoAndRedirect(code string, requireRedirect bool) (string, bool) {
	hadRedirect := false
	if loc := reOutputRedirect.FindStringIndex(code); loc != nil {
		code = strings.TrimSpace(code[:loc[0]])
		hadRedirect = true
	}
	if requireRedirect && !hadRedirect {
		return "", false
	}
	if strings.Contains(code, "GITHUB_OUTPUT") {
		return "", false
	}
	if !strings.HasPrefix(code, "echo") || len(code) < 5 || (code[4] != ' ' && code[4] != '\t') {
		return "", false
	}
	return strings.TrimSpace(code[5:]), true
}

func matchKeyEcho(code, key string) (string, bool) {
	arg, ok := stripEchoAndRedirect(code, false)
	if !ok || arg == "" {
		return "", false
	}
	var inner string
	switch {
	case len(arg) >= 2 && arg[0] == '"' && arg[len(arg)-1] == '"':
		inner = arg[1 : len(arg)-1]
		if strings.ContainsAny(inner, "\"\\`") || strings.Contains(inner, "$(") {
			return "", false
		}
	case len(arg) >= 2 && arg[0] == '\'' && arg[len(arg)-1] == '\'':
		inner = arg[1 : len(arg)-1]
		if strings.ContainsAny(inner, "'\\") {
			return "", false
		}
	default:
		if strings.ContainsAny(arg, " \t'\"\\`;&|<>()*?[]~") {
			return "", false
		}
		inner = arg
	}
	k, val, hasEq := strings.Cut(inner, "=")
	if !hasEq || !strings.EqualFold(k, key) {
		return "", false
	}
	return val, true
}

func isOtherStaticOutputEcho(code string, requireRedirect bool) bool {
	arg, ok := stripEchoAndRedirect(code, requireRedirect)
	if !ok || arg == "" {
		return false
	}
	var inner string
	switch {
	case isSingleDoubleQuotedArg(arg):
		inner = arg[1 : len(arg)-1]
	case len(arg) >= 2 && arg[0] == '\'' && arg[len(arg)-1] == '\'':
		inner = arg[1 : len(arg)-1]
		// Reject backslashes too: POSIX `sh` (e.g. dash) interprets `\n`/`\012`
		// escapes in `echo` even without `-e`, which can emit extra output records.
		if strings.ContainsAny(inner, "'\\") {
			return false
		}
	default:
		if strings.ContainsAny(arg, " \t'\"\\`;&|<>()*?[]~") {
			return false
		}
		inner = arg
	}
	k, _, hasEq := strings.Cut(inner, "=")
	return hasEq && reStaticKey.MatchString(k)
}

// isSingleDoubleQuotedArg reports whether arg is a single `"..."` token whose
// opening quote is closed only by the final byte (allowing nested quotes only
// inside `$(...)` command substitutions, as in `ci.yml`'s `record-upload`),
// and containing no backslashes (which POSIX `sh` `echo` can expand).
func isSingleDoubleQuotedArg(arg string) bool {
	if len(arg) < 2 || arg[0] != '"' || arg[len(arg)-1] != '"' {
		return false
	}
	subDepth := 0
	for i := 1; i < len(arg)-1; i++ {
		switch arg[i] {
		case '\\':
			return false
		case '$':
			if i+1 < len(arg)-1 && arg[i+1] == '(' {
				subDepth++
				i++
			}
		case '(':
			if subDepth > 0 {
				subDepth++
			}
		case ')':
			if subDepth > 0 {
				subDepth--
			}
		case '"':
			if subDepth == 0 {
				return false
			}
		case ';':
			if subDepth == 0 {
				return false
			}
		}
	}
	return subDepth == 0
}

func containsKeyRef(code, key string) bool {
	lowerCode := strings.ToLower(code)
	lowerKey := strings.ToLower(key)
	for start := 0; ; {
		idx := strings.Index(lowerCode[start:], lowerKey)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(lowerKey)
		beforeOK := pos == 0 || !isKeyChar(lowerCode[pos-1])
		afterOK := end == len(lowerCode) || !isKeyChar(lowerCode[end])
		if beforeOK && afterOK {
			return true
		}
		start = pos + 1
	}
}

func isKeyChar(b byte) bool {
	return isIdentPart(b) || b == '-'
}

func isPOSIXShell(sh string) bool {
	for field := range strings.FieldsSeq(sh) {
		base := filepath.Base(field)
		return base == "bash" || base == "sh"
	}
	return true
}

func parseBuildxBool(v string) pushMode {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "t":
		return pushTrue
	case "false", "0", "f":
		return pushFalse
	default:
		return pushDynamic
	}
}

func scalarString(node ast.Node) (string, bool) {
	s, _, ok := scalarStringWithLine(node)
	return s, ok
}

func scalarStringWithLine(node ast.Node) (string, int, bool) {
	switch n := node.(type) {
	case *ast.StringNode:
		return n.Value, nodeLine(n), true
	case *ast.LiteralNode:
		if n.Value == nil {
			return "", 0, false
		}
		line := nodeLine(n.Value)
		if n.Start != nil && n.Start.Position != nil {
			// goccy/go-yaml places LiteralNode.Value's token on the final line;
			// content starts on the line after the `|`/`>` header.
			line = n.Start.Position.Line + 1
		}
		return n.Value.Value, line, true
	case *ast.MappingKeyNode:
		return scalarStringWithLine(n.Value)
	default:
		return "", 0, false
	}
}

func isLiteralBlock(node ast.Node) bool {
	lit, ok := node.(*ast.LiteralNode)
	return ok && lit.Start != nil && strings.HasPrefix(lit.Start.Value, "|")
}

func nodeLine(node ast.Node) int {
	if node != nil {
		if tok := node.GetToken(); tok != nil && tok.Position != nil {
			return tok.Position.Line
		}
	}
	return 0
}
