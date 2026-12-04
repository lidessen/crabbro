package transform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
)

const (
	maxJSONRewriteEdits  = 32
	maxJSONRewriteFields = 16
	maxJSONRewriteBytes  = 64 * 1024
	maxJSONRewriteSteps  = 16
)

var (
	rewriteField        = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	rewriteSelectorStep = regexp.MustCompile(`^(?:\.([A-Za-z_][A-Za-z0-9_]{0,63})|\[(\*|0|[1-9][0-9]{0,8})\])`)
)

// JSONRewrite is a compiled object selector with a predicate and field edits.
type JSONRewrite struct {
	path   []jsonRewriteStep
	where  map[string]any
	set    map[string]jsonRewriteValue
	remove []string
}

type jsonRewriteStep struct {
	field    string
	index    int
	wildcard bool
}

type jsonRewriteValue struct {
	value any
	size  int64
}

type JSONRewriteSpec struct {
	Select string         `yaml:"select" json:"select"`
	Where  map[string]any `yaml:"where,omitempty" json:"where,omitempty"`
	Set    map[string]any `yaml:"set,omitempty" json:"set,omitempty"`
	Remove []string       `yaml:"remove,omitempty" json:"remove,omitempty"`
}

// ParseJSONRewrites validates and compiles the edits in one pipeline action.
func ParseJSONRewrites(params map[string]any) ([]JSONRewrite, error) {
	var spec struct {
		Edits []JSONRewriteSpec `json:"edits"`
	}
	encoded, err := json.Marshal(params)
	if err != nil || len(encoded) > maxJSONRewriteBytes {
		return nil, errors.New("invalid JSON rewrite parameters")
	}
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&spec); err != nil || len(spec.Edits) == 0 || len(spec.Edits) > maxJSONRewriteEdits {
		return nil, errors.New("JSON rewrite requires an edits list of 1 to 32 entries")
	}

	return CompileJSONRewrites(spec.Edits)
}

// CompileJSONRewrites validates and compiles declarative rewrite specs.
func CompileJSONRewrites(specs []JSONRewriteSpec) ([]JSONRewrite, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	if len(specs) > maxJSONRewriteEdits {
		return nil, errors.New("JSON rewrite requires an edits list of 1 to 32 entries")
	}
	encoded, err := json.Marshal(specs)
	if err != nil || len(encoded) > maxJSONRewriteBytes {
		return nil, errors.New("invalid JSON rewrite parameters")
	}
	var normalized []JSONRewriteSpec
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&normalized); err != nil {
		return nil, errors.New("invalid JSON rewrite parameters")
	}
	edits := make([]JSONRewrite, 0, len(normalized))
	for i, edit := range normalized {
		compiled, err := compileJSONRewrite(edit)
		if err != nil {
			return nil, fmt.Errorf("JSON rewrite edit %d: %w", i+1, err)
		}
		edits = append(edits, compiled)
	}
	return edits, nil
}

func compileJSONRewrite(spec JSONRewriteSpec) (JSONRewrite, error) {
	path, err := parseJSONRewriteSelector(spec.Select)
	if err != nil {
		return JSONRewrite{}, err
	}
	if len(spec.Set)+len(spec.Remove) == 0 || len(spec.Set) > maxJSONRewriteFields ||
		len(spec.Remove) > maxJSONRewriteFields || len(spec.Where) > maxJSONRewriteFields {
		return JSONRewrite{}, errors.New("set or remove is required, with at most 16 fields per option")
	}
	for field, want := range spec.Where {
		if !rewriteField.MatchString(field) {
			return JSONRewrite{}, errors.New("invalid where field")
		}
		switch want.(type) {
		case nil, bool, string, json.Number:
		default:
			return JSONRewrite{}, errors.New("where values must be JSON scalars")
		}
	}
	remove := make(map[string]bool, len(spec.Remove))
	for _, field := range spec.Remove {
		_, alsoSet := spec.Set[field]
		if !rewriteField.MatchString(field) || alsoSet || remove[field] {
			return JSONRewrite{}, errors.New("invalid or conflicting remove field")
		}
		remove[field] = true
	}
	set := make(map[string]jsonRewriteValue, len(spec.Set))
	for field, value := range spec.Set {
		if !rewriteField.MatchString(field) {
			return JSONRewrite{}, errors.New("invalid set field")
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return JSONRewrite{}, errors.New("invalid set value")
		}
		set[field] = jsonRewriteValue{value: value, size: int64(len(encoded))}
	}
	return JSONRewrite{path: path, where: spec.Where, set: set, remove: spec.Remove}, nil
}

func parseJSONRewriteSelector(selector string) ([]jsonRewriteStep, error) {
	errSelector := errors.New("invalid JSON rewrite selector")
	if len(selector) == 0 || len(selector) > 256 || selector[0] != '$' {
		return nil, errSelector
	}
	var path []jsonRewriteStep
	for rest := selector[1:]; rest != ""; {
		match := rewriteSelectorStep.FindStringSubmatch(rest)
		if match == nil || len(path) == maxJSONRewriteSteps {
			return nil, errSelector
		}
		step := jsonRewriteStep{field: match[1], wildcard: match[2] == "*"}
		if step.field == "" && !step.wildcard {
			step.index, _ = strconv.Atoi(match[2])
		}
		path = append(path, step)
		rest = rest[len(match[0]):]
	}
	return path, nil
}

// ApplyJSONRewrites applies ordered edits to a private decoded object.
// Budget bounds expansion before the caller encodes the result. The caller
// must discard the object on error.
func ApplyJSONRewrites(obj map[string]any, edits []JSONRewrite, budget int64) (bool, error) {
	changed := false
	for _, edit := range edits {
		applied, err := edit.apply(obj, edit.path, &budget)
		if err != nil {
			return false, err
		}
		changed = changed || applied
	}
	return changed, nil
}

func (r JSONRewrite) apply(value any, path []jsonRewriteStep, budget *int64) (bool, error) {
	if len(path) == 0 {
		obj, ok := value.(map[string]any)
		if !ok {
			return false, nil
		}
		return r.editObject(obj, budget)
	}
	step, rest := path[0], path[1:]
	if step.field != "" {
		obj, _ := value.(map[string]any)
		return r.apply(obj[step.field], rest, budget)
	}
	items, _ := value.([]any)
	if !step.wildcard {
		if step.index >= len(items) {
			return false, nil
		}
		return r.apply(items[step.index], rest, budget)
	}
	changed := false
	for _, item := range items {
		applied, err := r.apply(item, rest, budget)
		if err != nil {
			return false, err
		}
		changed = changed || applied
	}
	return changed, nil
}

func (r JSONRewrite) editObject(obj map[string]any, budget *int64) (bool, error) {
	for field, want := range r.where {
		got, exists := obj[field]
		if !exists || got != want {
			return false, nil
		}
	}

	changed := false
	var growth int64
	for field, replacement := range r.set {
		if old, exists := obj[field]; exists {
			if reflect.DeepEqual(old, replacement.value) {
				continue
			}
			growth += replacement.size - jsonSizeFloor(old)
		} else {
			// Charge a comma as well as the new field, including on empty objects.
			growth += int64(len(field)+4) + replacement.size
		}
		changed = true
	}
	for _, field := range r.remove {
		if old, exists := obj[field]; exists {
			growth -= int64(len(field)+3) + jsonSizeFloor(old)
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	if growth > *budget {
		return false, errors.New("rewritten JSON body exceeds limit")
	}
	*budget -= growth
	for field, replacement := range r.set {
		if old, exists := obj[field]; !exists || !reflect.DeepEqual(old, replacement.value) {
			obj[field] = cloneBodyValue(replacement.value)
		}
	}
	for _, field := range r.remove {
		delete(obj, field)
	}
	return true, nil
}

// jsonSizeFloor accounts only for bytes present in any encoding of the decoded
// value. In particular, it takes no credit for whitespace or optional escapes.
func jsonSizeFloor(value any) int64 {
	switch v := value.(type) {
	case nil:
		return 4
	case bool:
		if v {
			return 4
		}
		return 5
	case string:
		return int64(len(v) + 2)
	case json.Number:
		return int64(len(v))
	case []any:
		n := int64(2 + max(0, len(v)-1))
		for _, element := range v {
			n += jsonSizeFloor(element)
		}
		return n
	case map[string]any:
		n := int64(2 + max(0, len(v)-1))
		for key, field := range v {
			n += int64(len(key)+3) + jsonSizeFloor(field)
		}
		return n
	default:
		return 0
	}
}
