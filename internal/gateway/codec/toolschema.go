package codec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
)

// NormalizeToolSchema returns a normalized deep copy of a tool JSON Schema
// for compatible endpoints whose structural-tag validators reject two common
// JSON Schema forms:
//
//   - A "type" array with more than one non-null type is lowered to an
//     equivalent "anyOf" of single-type branches. All sibling keywords stay at
//     their original JSON paths, so keyword scopes and local JSON Pointer
//     references (#/$defs/..., #/properties/..., #/prefixItems/0) remain
//     valid. An array branch receives a vacuous "items": {} so the branch
//     itself has an item schema.
//   - A schema whose type is "array" (including nullable ["array", "null"])
//     and has no "items" receives "items": {}. The empty schema accepts items
//     of any shape, matching the unconstrained JSON Schema default.
//
// Adding "items": {} marks items evaluated, which can relax an enclosing
// unevaluatedItems constraint. Such synthetic item schemas are skipped for
// every schema node that participates in the same-instance annotation scope of
// an unevaluatedItems keyword, including through in-place applicators and
// local or document-internal resource $ref, $dynamicRef, and $recursiveRef
// targets (resolved against the nearest enclosing schema resource declared by
// a nested $id, including $anchor, $dynamicAnchor, and $recursiveAnchor
// declarations). Only references that cannot be resolved within the document,
// or that target ambiguous duplicate resource identifiers, fall back to
// document-wide protection. Relative identifiers in documents without an
// absolute root $id keep distinct symbolic identities. The guard is
// computed per scope, never per document: an independent property schema or a
// property literally named "unevaluatedItems" is unaffected. Data-valued
// keywords such as default, enum, const, and examples are never traversed as
// schemas.
//
// Compliant schemas are returned semantically unchanged. The input map and its
// nested maps/slices are never mutated, numeric literals are preserved, and
// the transformation is idempotent.
func NormalizeToolSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return nil
	}
	guards := analyzeSchemaGuards(schema)
	out, _ := normalizeToolSchemaNode(schema, "", guards)
	return out
}

// NormalizeAnthropicCompatibleTools normalizes tools[].input_schema for
// Anthropic-compatible endpoints. Payloads without schema changes are returned
// byte-for-byte unchanged. Callers must not invoke it for api.anthropic.com.
func NormalizeAnthropicCompatibleTools(body []byte) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}
	var payload map[string]json.RawMessage
	if err := decodeJSONUseNumber(body, &payload); err != nil {
		return nil, err
	}
	rawTools, ok := payload["tools"]
	if !ok || isJSONNull(rawTools) {
		return body, nil
	}
	var tools []map[string]json.RawMessage
	if err := decodeJSONUseNumber(rawTools, &tools); err != nil {
		return body, nil
	}
	changed := false
	for i, tool := range tools {
		rawSchema, ok := tool["input_schema"]
		if !ok || isJSONNull(rawSchema) {
			continue
		}
		schema, schemaChanged := normalizeRawToolSchema(rawSchema)
		if !schemaChanged {
			continue
		}
		tool["input_schema"] = schema
		tools[i] = tool
		changed = true
	}
	if !changed {
		return body, nil
	}
	encodedTools, err := json.Marshal(tools)
	if err != nil {
		return nil, err
	}
	payload["tools"] = encodedTools
	return json.Marshal(payload)
}

func normalizeRawToolSchema(raw json.RawMessage) (json.RawMessage, bool) {
	var schema map[string]any
	if err := decodeJSONUseNumber(raw, &schema); err != nil || schema == nil {
		return raw, false
	}
	normalized, changed := normalizeToolSchemaNode(schema, "", analyzeSchemaGuards(schema))
	if !changed {
		return raw, false
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return raw, false
	}
	return encoded, true
}

// decodeJSONUseNumber decodes JSON while keeping numeric literals as
// json.Number so schema rewrites never round large integers through float64.
func decodeJSONUseNumber(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			return fmt.Errorf("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// schemaGuards records schema nodes whose same-instance annotation scope
// contains unevaluatedItems. Keyed by canonical JSON Pointer path.
type schemaGuards struct {
	guarded map[string]bool
	// all marks a conservative fallback for documents where an unresolvable
	// reference could feed an unevaluatedItems scope.
	all bool
}

func (g schemaGuards) isGuarded(path string) bool {
	return g.all || g.guarded[path]
}

var schemaRefKeywords = []string{"$ref", "$dynamicRef", "$recursiveRef"}

// schemaAnalyzer collects schema nodes, $id resources, anchors, and reference
// sites so local and document-internal resource references can be resolved
// before guard propagation.
type schemaAnalyzer struct {
	nodes            map[string]map[string]any
	resourceRoots    map[string]string
	resourceURIs     map[string]string
	resourcesByURI   map[string]string
	ambiguousURIs    map[string]bool
	anchors          map[string]map[string][]string
	dynamicAnchors   map[string][]string
	recursiveAnchors []string
	hasUnevaluated   bool
}

func newSchemaAnalyzer(root map[string]any) *schemaAnalyzer {
	a := &schemaAnalyzer{
		nodes:          make(map[string]map[string]any),
		resourceRoots:  make(map[string]string),
		resourceURIs:   make(map[string]string),
		resourcesByURI: make(map[string]string),
		ambiguousURIs:  make(map[string]bool),
		anchors:        make(map[string]map[string][]string),
		dynamicAnchors: make(map[string][]string),
	}
	a.collect(root, "", "", "")
	return a
}

func (a *schemaAnalyzer) collect(node map[string]any, path, resourceRoot, baseURI string) {
	if id, ok := node["$id"].(string); ok && id != "" {
		if path != "" {
			resourceRoot = path
		}
		baseURI = resolveSchemaURI(baseURI, id)
		a.resourceURIs[resourceRoot] = baseURI
		a.registerResource(baseURI, resourceRoot)
	}
	a.nodes[path] = node
	a.resourceRoots[path] = resourceRoot
	if _, ok := a.resourceURIs[resourceRoot]; !ok {
		a.resourceURIs[resourceRoot] = baseURI
	}
	if _, ok := node["unevaluatedItems"]; ok {
		a.hasUnevaluated = true
	}
	if name, ok := node["$anchor"].(string); ok && name != "" {
		a.addAnchor(resourceRoot, name, path)
	}
	if name, ok := node["$dynamicAnchor"].(string); ok && name != "" {
		a.addAnchor(resourceRoot, name, path)
		a.dynamicAnchors[name] = append(a.dynamicAnchors[name], path)
	}
	if recursive, ok := node["$recursiveAnchor"].(bool); ok && recursive {
		a.recursiveAnchors = append(a.recursiveAnchors, path)
	}
	walkSchemaChildren(node, path, func(childPath string, child map[string]any, _ bool) {
		a.collect(child, childPath, resourceRoot, baseURI)
	})
}

func (a *schemaAnalyzer) registerResource(uri, root string) {
	if existing, ok := a.resourcesByURI[uri]; ok && existing != root {
		delete(a.resourcesByURI, uri)
		a.ambiguousURIs[uri] = true
		return
	}
	if !a.ambiguousURIs[uri] {
		a.resourcesByURI[uri] = root
	}
}

func (a *schemaAnalyzer) addAnchor(resourceRoot, name, path string) {
	byName := a.anchors[resourceRoot]
	if byName == nil {
		byName = make(map[string][]string)
		a.anchors[resourceRoot] = byName
	}
	byName[name] = append(byName[name], path)
}

// resolveRef resolves a reference as seen at path. Local "#..." references
// resolve within the enclosing schema resource; references with a URI part
// resolve against that resource's base URI and select the embedded $id
// resource they identify. It returns every schema path that can receive
// constraints or annotations at the same instance location, and reports false
// when the reference cannot be resolved statically within this document.
func (a *schemaAnalyzer) resolveRef(path, key, ref string) ([]string, bool) {
	uriPart, fragment := ref, ""
	if i := strings.IndexByte(ref, '#'); i >= 0 {
		uriPart, fragment = ref[:i], ref[i+1:]
	}
	resourceRoot := a.resourceRoots[path]
	if uriPart != "" {
		resolved := resolveSchemaURI(a.resourceURIs[resourceRoot], uriPart)
		if a.ambiguousURIs[resolved] {
			return nil, false
		}
		target, ok := a.resourcesByURI[resolved]
		if !ok {
			return nil, false
		}
		resourceRoot = target
	}
	resource := a.nodes[resourceRoot]
	if resource == nil {
		return nil, false
	}
	if fragment == "" {
		targets := []string{resourceRoot}
		if key == "$recursiveRef" {
			// A recursive reference can follow the dynamic scope to an
			// enclosing recursive anchor; include every recursive anchor
			// declaration so the guard never under-approximates.
			targets = append(targets, a.recursiveAnchors...)
		}
		return dedupeSchemaPaths(targets), true
	}
	if strings.HasPrefix(fragment, "/") {
		target, ok := resolveSchemaPointer(resource, resourceRoot, fragment)
		if !ok {
			return nil, false
		}
		return []string{target}, true
	}
	decoded, err := url.PathUnescape(fragment)
	if err != nil || decoded == "" || strings.Contains(decoded, "/") {
		return nil, false
	}
	targets := append([]string(nil), a.anchors[resourceRoot][decoded]...)
	if key == "$dynamicRef" {
		// A dynamic anchor can resolve to the outermost matching dynamic
		// scope during evaluation; include every matching $dynamicAnchor
		// declaration in the document.
		targets = append(targets, a.dynamicAnchors[decoded]...)
	}
	if len(targets) == 0 {
		return nil, false
	}
	return dedupeSchemaPaths(targets), true
}

// resolveSchemaURI resolves ref against base and returns the canonical
// resource identifier form used for $id indexing. Fragments are interpreted
// separately from the resource identifier, so they are stripped here.
//
// When base has a scheme or authority, standard RFC 3986 resolution applies.
// Documents without an absolute root $id resolve relative identifiers
// symbolically relative to the unknown retrieval directory: dot segments pop
// enclosing segments but never clamp at an invented root, so distinct relative
// identities such as "array" and "../array" stay distinct and match the
// retrieval URI semantics. Path cleaning operates on the escaped path so
// encoded separators such as a%2Fb remain distinct from nested segments a/b.
func resolveSchemaURI(base, ref string) string {
	parsed, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	parsed.Fragment = ""
	parsed.RawFragment = ""
	baseURL, baseErr := url.Parse(base)
	if baseErr == nil && (baseURL.Scheme != "" || baseURL.Host != "") {
		return baseURL.ResolveReference(parsed).String()
	}
	if parsed.Scheme != "" || parsed.Host != "" {
		setEscapedSchemaPath(parsed, cleanRelativeSchemaPath(parsed.EscapedPath()))
		return parsed.String()
	}
	basePath := ""
	if baseErr == nil {
		basePath = baseURL.EscapedPath()
	}
	refPath := parsed.EscapedPath()
	if refPath == "" {
		setEscapedSchemaPath(parsed, basePath)
		return parsed.String()
	}
	targetPath := refPath
	if !strings.HasPrefix(refPath, "/") {
		dir := ""
		if i := strings.LastIndexByte(basePath, '/'); i >= 0 {
			dir = basePath[:i+1]
		}
		targetPath = dir + refPath
	}
	setEscapedSchemaPath(parsed, cleanRelativeSchemaPath(targetPath))
	return parsed.String()
}

// setEscapedSchemaPath stores an already escaped path on u while preserving
// its encoding so encoded separators are not re-decoded into path segments.
func setEscapedSchemaPath(u *url.URL, escaped string) {
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		u.Path = escaped
		u.RawPath = ""
		return
	}
	u.Path = decoded
	u.RawPath = escaped
}

// cleanRelativeSchemaPath removes dot segments without inventing an absolute
// root: leading ".." segments are preserved so relative identities remain
// distinct, empty path segments are preserved as in RFC 3986 section 5.2.4,
// and a final "." or ".." leaves the result in directory form with a trailing
// separator. It operates on escaped paths so encoded separators stay
// distinct.
func cleanRelativeSchemaPath(path string) string {
	if path == "" {
		return ""
	}
	absolute := strings.HasPrefix(path, "/")
	if absolute {
		path = path[1:]
	}
	parts := strings.Split(path, "/")
	stack := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case ".":
			continue
		case "..":
			if len(stack) > 0 && stack[len(stack)-1] != ".." {
				stack = stack[:len(stack)-1]
			} else if !absolute {
				stack = append(stack, "..")
			}
		default:
			stack = append(stack, part)
		}
	}
	out := strings.Join(stack, "/")
	if absolute {
		out = "/" + out
	}
	last := parts[len(parts)-1]
	if (last == "." || last == "..") && out != "" && !(absolute && len(stack) == 0) {
		out += "/"
	}
	return out
}

func dedupeSchemaPaths(paths []string) []string {
	if len(paths) < 2 {
		return paths
	}
	out := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		out = append(out, path)
	}
	return out
}

// analyzeSchemaGuards computes which schema nodes must not receive synthetic
// items keywords because they participate in an unevaluatedItems scope.
//
// Same-instance applicators (allOf/anyOf/oneOf, if/then/else, not,
// dependentSchemas) and local reference targets inherit a guarded parent's
// scope. Child-instance keywords (properties, items, prefixItems, ...) start
// a fresh scope of their own unless referenced from a guarded scope.
// References resolve against the innermost enclosing schema resource
// established by $id, including $anchor, $dynamicAnchor, and $recursiveRef
// targets; only truly unresolvable references fall back to document-wide
// protection.
func analyzeSchemaGuards(root map[string]any) schemaGuards {
	a := newSchemaAnalyzer(root)
	if !a.hasUnevaluated {
		return schemaGuards{}
	}
	for path, node := range a.nodes {
		for _, key := range schemaRefKeywords {
			if ref, ok := node[key].(string); ok {
				if _, resolved := a.resolveRef(path, key, ref); !resolved {
					return schemaGuards{all: true}
				}
			}
		}
	}

	guarded := make(map[string]bool)
	var queue []string
	mark := func(path string) {
		if !guarded[path] {
			guarded[path] = true
			queue = append(queue, path)
		}
	}
	for path, node := range a.nodes {
		if _, ok := node["unevaluatedItems"]; ok {
			mark(path)
		}
	}
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		node := a.nodes[path]
		if node == nil {
			continue
		}
		walkSchemaChildren(node, path, func(childPath string, _ map[string]any, sameLocation bool) {
			if sameLocation {
				mark(childPath)
			}
		})
		for _, key := range schemaRefKeywords {
			if ref, ok := node[key].(string); ok {
				targets, resolved := a.resolveRef(path, key, ref)
				if !resolved {
					continue
				}
				for _, target := range targets {
					if a.nodes[target] != nil {
						mark(target)
					}
				}
			}
		}
	}
	return schemaGuards{guarded: guarded}
}

// walkSchemaChildren visits schema-valued children of one schema node using
// structural keyword semantics: keys of properties/patternProperties/$defs/
// definitions/dependentSchemas/dependencies are names, never keywords, and
// data-valued keywords (default, enum, const, examples, ...) are not
// traversed. Array-valued draft-07 dependencies entries are property-name
// lists, not schemas, and are skipped.
func walkSchemaChildren(node map[string]any, path string, visit func(childPath string, child map[string]any, sameLocation bool)) {
	single := func(key string, sameLocation bool) {
		if child, ok := node[key].(map[string]any); ok {
			visit(schemaPath(path, key), child, sameLocation)
		}
	}
	list := func(key string, sameLocation bool) {
		base := schemaPath(path, key)
		switch items := node[key].(type) {
		case []any:
			for i, item := range items {
				if child, ok := item.(map[string]any); ok {
					visit(schemaPath(base, strconv.Itoa(i)), child, sameLocation)
				}
			}
		case []map[string]any:
			for i, child := range items {
				visit(schemaPath(base, strconv.Itoa(i)), child, sameLocation)
			}
		}
	}
	mapOf := func(key string, sameLocation bool) {
		schemas, ok := node[key].(map[string]any)
		if !ok {
			return
		}
		base := schemaPath(path, key)
		for name, value := range schemas {
			if child, ok := value.(map[string]any); ok {
				visit(schemaPath(base, name), child, sameLocation)
			}
		}
	}

	single("not", true)
	single("if", true)
	single("then", true)
	single("else", true)
	list("allOf", true)
	list("anyOf", true)
	list("oneOf", true)
	mapOf("dependentSchemas", true)
	mapOf("dependencies", true)

	mapOf("properties", false)
	mapOf("patternProperties", false)
	mapOf("$defs", false)
	mapOf("definitions", false)
	single("additionalItems", false)
	single("additionalProperties", false)
	single("contains", false)
	single("propertyNames", false)
	single("unevaluatedItems", false)
	single("unevaluatedProperties", false)
	single("contentSchema", false)
	list("prefixItems", false)

	itemsBase := schemaPath(path, "items")
	switch items := node["items"].(type) {
	case map[string]any:
		visit(itemsBase, items, false)
	case []any:
		for i, item := range items {
			if child, ok := item.(map[string]any); ok {
				visit(schemaPath(itemsBase, strconv.Itoa(i)), child, false)
			}
		}
	case []map[string]any:
		for i, child := range items {
			visit(schemaPath(itemsBase, strconv.Itoa(i)), child, false)
		}
	}
}

func schemaPath(parent, token string) string {
	return parent + "/" + escapeJSONPointerToken(token)
}

func escapeJSONPointerToken(token string) string {
	token = strings.ReplaceAll(token, "~", "~0")
	return strings.ReplaceAll(token, "/", "~1")
}

func unescapeJSONPointerToken(token string) string {
	token = strings.ReplaceAll(token, "~1", "/")
	return strings.ReplaceAll(token, "~0", "~")
}

// resolveSchemaPointer resolves a local "#/..." JSON Pointer against the
// current schema resource root (established by the nearest enclosing $id) to
// its canonical path within the whole document.
func resolveSchemaPointer(resource map[string]any, basePath, fragment string) (string, bool) {
	decoded, err := url.PathUnescape(fragment)
	if err != nil || !strings.HasPrefix(decoded, "/") {
		return "", false
	}
	var current any = resource
	canonical := basePath
	for _, rawToken := range strings.Split(decoded[1:], "/") {
		token := unescapeJSONPointerToken(rawToken)
		switch node := current.(type) {
		case map[string]any:
			next, ok := node[token]
			if !ok {
				return "", false
			}
			current = next
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(node) {
				return "", false
			}
			current = node[index]
		case []map[string]any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(node) {
				return "", false
			}
			current = node[index]
		default:
			return "", false
		}
		canonical = schemaPath(canonical, token)
	}
	return canonical, true
}

// normalizeToolSchemaNode deep-copies and normalizes one schema node.
func normalizeToolSchemaNode(schema map[string]any, path string, guards schemaGuards) (map[string]any, bool) {
	if schema == nil {
		return nil, false
	}
	guarded := guards.isGuarded(path)
	out := make(map[string]any, len(schema)+1)
	changed := false
	for k, v := range schema {
		switch k {
		case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies":
			if m, ok := v.(map[string]any); ok {
				nm, c := normalizeSchemaMapOfSchemas(m, schemaPath(path, k), guards)
				out[k] = nm
				changed = changed || c
				continue
			}
			out[k] = cloneJSONValue(v)
		case "allOf", "anyOf", "oneOf", "prefixItems":
			switch lv := v.(type) {
			case []any:
				nm, c := normalizeSchemaList(lv, schemaPath(path, k), guards)
				out[k] = nm
				changed = changed || c
			case []map[string]any:
				nm, c := normalizeSchemaMapSlice(lv, schemaPath(path, k), guards)
				out[k] = nm
				changed = changed || c
			default:
				out[k] = cloneJSONValue(v)
			}
		case "items":
			switch iv := v.(type) {
			case map[string]any:
				nm, c := normalizeToolSchemaNode(iv, schemaPath(path, k), guards)
				out[k] = nm
				changed = changed || c
			case []any:
				nm, c := normalizeSchemaList(iv, schemaPath(path, k), guards)
				out[k] = nm
				changed = changed || c
			case []map[string]any:
				nm, c := normalizeSchemaMapSlice(iv, schemaPath(path, k), guards)
				out[k] = nm
				changed = changed || c
			default:
				out[k] = cloneJSONValue(v)
			}
		case "if", "then", "else", "not", "additionalItems", "additionalProperties", "contains", "propertyNames", "unevaluatedItems", "unevaluatedProperties", "contentSchema":
			if m, ok := v.(map[string]any); ok {
				nm, c := normalizeToolSchemaNode(m, schemaPath(path, k), guards)
				out[k] = nm
				changed = changed || c
				continue
			}
			out[k] = cloneJSONValue(v)
		default:
			out[k] = cloneJSONValue(v)
		}
	}

	types := uniqueStrings(mustSchemaTypeList(out["type"]))
	if len(types) > 0 {
		nonNull := 0
		for _, t := range types {
			if t != "null" {
				nonNull++
			}
		}
		if nonNull > 1 {
			expandTypeUnion(out, types, !guarded)
			return out, true
		}
	}
	if hasString(types, "array") && !guarded {
		if items, ok := out["items"]; !ok || items == nil {
			out["items"] = map[string]any{}
			changed = true
		}
	}
	return out, changed
}

func expandTypeUnion(out map[string]any, types []string, allowItems bool) {
	branches := make([]any, 0, len(types))
	for _, t := range types {
		branch := map[string]any{"type": t}
		if t == "array" && allowItems {
			branch["items"] = map[string]any{}
		}
		branches = append(branches, branch)
	}
	delete(out, "type")
	if _, exists := out["anyOf"]; exists {
		union := map[string]any{"anyOf": branches}
		out["allOf"] = appendAllOfClause(out["allOf"], union)
		return
	}
	out["anyOf"] = branches
}

// appendAllOfClause appends a generated constraint clause while preserving any
// pre-existing allOf entries.
func appendAllOfClause(existing any, clause map[string]any) []any {
	switch prev := existing.(type) {
	case nil:
		return []any{clause}
	case []any:
		out := make([]any, 0, len(prev)+1)
		out = append(out, prev...)
		return append(out, clause)
	case []map[string]any:
		out := make([]any, 0, len(prev)+1)
		for _, m := range prev {
			out = append(out, m)
		}
		return append(out, clause)
	default:
		return []any{prev, clause}
	}
}

func normalizeSchemaMapOfSchemas(schemas map[string]any, path string, guards schemaGuards) (map[string]any, bool) {
	out := make(map[string]any, len(schemas))
	changed := false
	for name, value := range schemas {
		if child, ok := value.(map[string]any); ok {
			nm, c := normalizeToolSchemaNode(child, schemaPath(path, name), guards)
			out[name] = nm
			changed = changed || c
			continue
		}
		out[name] = cloneJSONValue(value)
	}
	return out, changed
}

func normalizeSchemaList(list []any, path string, guards schemaGuards) ([]any, bool) {
	out := make([]any, len(list))
	changed := false
	for i, value := range list {
		if child, ok := value.(map[string]any); ok {
			nm, c := normalizeToolSchemaNode(child, schemaPath(path, strconv.Itoa(i)), guards)
			out[i] = nm
			changed = changed || c
			continue
		}
		out[i] = cloneJSONValue(value)
	}
	return out, changed
}

func normalizeSchemaMapSlice(list []map[string]any, path string, guards schemaGuards) ([]any, bool) {
	out := make([]any, len(list))
	changed := false
	for i, child := range list {
		nm, c := normalizeToolSchemaNode(child, schemaPath(path, strconv.Itoa(i)), guards)
		out[i] = nm
		changed = changed || c
	}
	return out, changed
}

func schemaTypeList(v any) ([]string, bool) {
	switch t := v.(type) {
	case string:
		return []string{t}, true
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	case []string:
		return append([]string(nil), t...), true
	default:
		return nil, false
	}
}

func mustSchemaTypeList(v any) []string {
	types, _ := schemaTypeList(v)
	return types
}

func uniqueStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, v := range values {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func hasString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func cloneJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneJSONValue(val)
		}
		return out
	case []string:
		out := make([]string, len(x))
		copy(out, x)
		return out
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, m := range x {
			out[i] = cloneJSONValue(m).(map[string]any)
		}
		return out
	default:
		return v
	}
}
