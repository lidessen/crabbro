package codec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/lidessen/crabbro/internal/gateway/config"
)

func decodeToolSchema(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode schema %s: %v", raw, err)
	}
	return out
}

func TestNormalizeToolSchema(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{
			name:  "compliant object unchanged",
			input: `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
			want:  `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
		},
		{
			name:  "array without items gains empty items",
			input: `{"type":"object","properties":{"files":{"type":"array"},"nested":{"type":"array","items":{"type":"object","properties":{"ids":{"type":"array"}}}}}}`,
			want:  `{"type":"object","properties":{"files":{"type":"array","items":{}},"nested":{"type":"array","items":{"type":"object","properties":{"ids":{"type":"array","items":{}}}}}}}`,
		},
		{
			name:  "array with existing items unchanged",
			input: `{"type":"array","items":{"type":"string"}}`,
			want:  `{"type":"array","items":{"type":"string"}}`,
		},
		{
			name:  "multi-type array expands to anyOf and keeps sibling keywords",
			input: `{"type":["array","string"],"description":"either","items":{"type":"integer"},"minLength":2}`,
			want:  `{"description":"either","items":{"type":"integer"},"minLength":2,"anyOf":[{"type":"array","items":{}},{"type":"string"}]}`,
		},
		{
			name:  "multi-type array without items only fills branch",
			input: `{"type":["array","string"]}`,
			want:  `{"anyOf":[{"type":"array","items":{}},{"type":"string"}]}`,
		},
		{
			name:  "multi-type array keeps prefixItems and local refs",
			input: `{"type":["array","string"],"prefixItems":[{"type":"integer"}],"items":{"$ref":"#/prefixItems/0"}}`,
			want:  `{"prefixItems":[{"type":"integer"}],"items":{"$ref":"#/prefixItems/0"},"anyOf":[{"type":"array","items":{}},{"type":"string"}]}`,
		},
		{
			name:  "multi-type array preserves definitions and refs",
			input: `{"type":["array","string"],"$defs":{"item":{"type":"integer"}},"items":{"$ref":"#/$defs/item"}}`,
			want:  `{"$defs":{"item":{"type":"integer"}},"items":{"$ref":"#/$defs/item"},"anyOf":[{"type":"array","items":{}},{"type":"string"}]}`,
		},
		{
			name:  "existing anyOf combined through allOf",
			input: `{"type":["string","integer"],"anyOf":[{"minLength":1}]}`,
			want:  `{"anyOf":[{"minLength":1}],"allOf":[{"anyOf":[{"type":"string"},{"type":"integer"}]}]}`,
		},
		{
			name:  "existing allOf and anyOf both preserved",
			input: `{"type":["string","integer"],"anyOf":[{"minLength":1}],"allOf":[{"maxLength":4}]}`,
			want:  `{"anyOf":[{"minLength":1}],"allOf":[{"maxLength":4},{"anyOf":[{"type":"string"},{"type":"integer"}]}]}`,
		},
		{
			name:  "nested schema positions normalize recursively",
			input: `{"type":"object","properties":{"choice":{"oneOf":[{"type":["number","string"]},{"type":"array"}]}},"$defs":{"list":{"type":"array"}},"additionalProperties":{"type":["string","array"]}}`,
			want:  `{"type":"object","properties":{"choice":{"oneOf":[{"anyOf":[{"type":"number"},{"type":"string"}]},{"type":"array","items":{}}]}},"$defs":{"list":{"type":"array","items":{}}},"additionalProperties":{"anyOf":[{"type":"string"},{"type":"array","items":{}}]}}`,
		},
		{
			name:  "multi-type array with null preserves null branch",
			input: `{"type":["string","null","integer"],"minLength":1,"minimum":0}`,
			want:  `{"minLength":1,"minimum":0,"anyOf":[{"type":"string"},{"type":"null"},{"type":"integer"}]}`,
		},
		{
			name:  "single non-null type with null left untouched",
			input: `{"type":["string","null"]}`,
			want:  `{"type":["string","null"]}`,
		},
		{
			name:  "nullable array gains items",
			input: `{"type":["array","null"]}`,
			want:  `{"type":["array","null"],"items":{}}`,
		},
		{
			name:  "null items repaired",
			input: `{"type":"array","items":null}`,
			want:  `{"type":"array","items":{}}`,
		},
		{
			name:  "items false preserved",
			input: `{"type":"array","items":false}`,
			want:  `{"type":"array","items":false}`,
		},
		{
			name:  "array with unevaluatedItems false keeps missing items",
			input: `{"type":"array","unevaluatedItems":false}`,
			want:  `{"type":"array","unevaluatedItems":false}`,
		},
		{
			name:  "union respects parent unevaluatedItems",
			input: `{"type":["array","string"],"unevaluatedItems":false}`,
			want:  `{"unevaluatedItems":false,"anyOf":[{"type":"array"},{"type":"string"}]}`,
		},
		{
			name:  "allOf array respects parent unevaluatedItems",
			input: `{"allOf":[{"type":"array"}],"unevaluatedItems":false}`,
			want:  `{"allOf":[{"type":"array"}],"unevaluatedItems":false}`,
		},
		{
			name:  "nested property location still fills items under parent unevaluatedItems",
			input: `{"type":"object","properties":{"a":{"type":"array"}},"unevaluatedItems":false}`,
			want:  `{"type":"object","properties":{"a":{"type":"array","items":{}}},"unevaluatedItems":false}`,
		},
		{
			name:  "independent sibling unevaluatedItems does not guard other properties",
			input: `{"type":"object","properties":{"a":{"type":"array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			want:  `{"type":"object","properties":{"a":{"type":"array","unevaluatedItems":false},"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "key names matching schema keywords are property names",
			input: `{"type":"object","properties":{"default":{"type":"array"},"enum":{"type":"array"},"const":{"type":"array"},"examples":{"type":"array"},"unevaluatedItems":{"type":"array"}}}`,
			want:  `{"type":"object","properties":{"default":{"type":"array","items":{}},"enum":{"type":"array","items":{}},"const":{"type":"array","items":{}},"examples":{"type":"array","items":{}},"unevaluatedItems":{"type":"array","items":{}}}}`,
		},
		{
			name:  "property named default with unevaluatedItems stays guarded",
			input: `{"type":"object","properties":{"default":{"type":"array","unevaluatedItems":false},"enum":{"type":"array"},"unevaluatedItems":{"type":"array"}}}`,
			want:  `{"type":"object","properties":{"default":{"type":"array","unevaluatedItems":false},"enum":{"type":"array","items":{}},"unevaluatedItems":{"type":"array","items":{}}}}`,
		},
		{
			name:  "data keywords containing schema-looking maps are not traversed",
			input: `{"type":"object","properties":{"a":{"type":"array"}},"default":{"unevaluatedItems":false,"type":"array"},"enum":[{"type":"array","unevaluatedItems":false}],"const":{"unevaluatedItems":false},"examples":{"unevaluatedItems":false}}`,
			want:  `{"type":"object","properties":{"a":{"type":"array","items":{}}},"default":{"unevaluatedItems":false,"type":"array"},"enum":[{"type":"array","unevaluatedItems":false}],"const":{"unevaluatedItems":false},"examples":{"unevaluatedItems":false}}`,
		},
		{
			name:  "local ref target stays guarded by root unevaluatedItems",
			input: `{"$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}`,
			want:  `{"$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}`,
		},
		{
			name:  "definitions ref target stays guarded by root unevaluatedItems",
			input: `{"definitions":{"a":{"type":["array","string"]}},"$ref":"#/definitions/a","unevaluatedItems":false}`,
			want:  `{"definitions":{"a":{"anyOf":[{"type":"array"},{"type":"string"}]}},"$ref":"#/definitions/a","unevaluatedItems":false}`,
		},
		{
			name:  "local ref chain inherits guard",
			input: `{"$defs":{"a":{"$ref":"#/$defs/b"},"b":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}`,
			want:  `{"$defs":{"a":{"$ref":"#/$defs/b"},"b":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}`,
		},
		{
			name:  "local ref under guarded branch stays protected",
			input: `{"$defs":{"a":{"type":"array"}},"allOf":[{"$ref":"#/$defs/a","unevaluatedItems":false}]}`,
			want:  `{"$defs":{"a":{"type":"array"}},"allOf":[{"$ref":"#/$defs/a","unevaluatedItems":false}]}`,
		},
		{
			name:  "local pointer into properties stays protected",
			input: `{"properties":{"x":{"type":"array"}},"allOf":[{"$ref":"#/properties/x","unevaluatedItems":false}]}`,
			want:  `{"properties":{"x":{"type":"array"}},"allOf":[{"$ref":"#/properties/x","unevaluatedItems":false}]}`,
		},
		{
			name:  "local ref without unevaluatedItems still normalizes targets",
			input: `{"$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a"}`,
			want:  `{"$defs":{"a":{"type":"array","items":{}}},"$ref":"#/$defs/a"}`,
		},
		{
			name:  "unrelated local ref does not block normalization",
			input: `{"$defs":{"a":{"type":"array"},"b":{"type":"string"}},"$ref":"#/$defs/b","properties":{"x":{"$ref":"#/$defs/a"}}}`,
			want:  `{"$defs":{"a":{"type":"array","items":{}},"b":{"type":"string"}},"$ref":"#/$defs/b","properties":{"x":{"$ref":"#/$defs/a"}}}`,
		},
		{
			name:  "prefixItems element scope is independent",
			input: `{"type":"object","properties":{"x":{"type":"array","prefixItems":[{"type":"array"}]}},"unevaluatedItems":false}`,
			want:  `{"type":"object","properties":{"x":{"type":"array","items":{},"prefixItems":[{"type":"array","items":{}}]}},"unevaluatedItems":false}`,
		},
		{
			name:  "tuple items are normalized",
			input: `{"type":"array","items":[{"type":"array"},{"type":"string"}]}`,
			want:  `{"type":"array","items":[{"type":"array","items":{}},{"type":"string"}]}`,
		},
		{
			name:  "dependentSchemas inherits same-instance guard",
			input: `{"type":"object","dependentSchemas":{"a":{"type":"array"}},"unevaluatedItems":false}`,
			want:  `{"type":"object","dependentSchemas":{"a":{"type":"array"}},"unevaluatedItems":false}`,
		},
		{
			name:  "dependencies schema values propagate guard and property lists stay data",
			input: `{"$defs":{"A":{"type":"array"}},"dependencies":{"flag":{"properties":{"a":{"$ref":"#/$defs/A","unevaluatedItems":false}}},"names":["other"]}}`,
			want:  `{"$defs":{"A":{"type":"array"}},"dependencies":{"flag":{"properties":{"a":{"$ref":"#/$defs/A","unevaluatedItems":false}}},"names":["other"]}}`,
		},
		{
			name:  "dependencies schema values normalize independently",
			input: `{"dependencies":{"x":{"properties":{"a":{"type":"array"}}},"names":["other"],"y":{"type":"array"}}}`,
			want:  `{"dependencies":{"x":{"properties":{"a":{"type":"array","items":{}}}},"names":["other"],"y":{"type":"array","items":{}}}}`,
		},
		{
			name:  "dependencies inherits same-instance guard",
			input: `{"type":["object","array"],"dependencies":{"x":{"type":"array"}},"unevaluatedItems":false}`,
			want:  `{"anyOf":[{"type":"object"},{"type":"array"}],"dependencies":{"x":{"type":"array"}},"unevaluatedItems":false}`,
		},
		{
			name:  "recursiveRef propagates guard to root resource",
			input: `{"$schema":"https://json-schema.org/draft/2019-09/schema","type":["object","array"],"properties":{"a":{"$recursiveRef":"#","unevaluatedItems":false}}}`,
			want:  `{"$schema":"https://json-schema.org/draft/2019-09/schema","anyOf":[{"type":"object"},{"type":"array"}],"properties":{"a":{"$recursiveRef":"#","unevaluatedItems":false}}}`,
		},
		{
			name:  "recursiveAnchor resource stays guarded through recursiveRef",
			input: `{"$recursiveAnchor":true,"type":["object","array"],"properties":{"a":{"$recursiveRef":"#","unevaluatedItems":false}}}`,
			want:  `{"$recursiveAnchor":true,"anyOf":[{"type":"object"},{"type":"array"}],"properties":{"a":{"$recursiveRef":"#","unevaluatedItems":false}}}`,
		},
		{
			name:  "local anchor resolves without document-wide guard",
			input: `{"properties":{"a":{"$anchor":"restricted","type":"array","unevaluatedItems":false},"b":{"type":"array"},"c":{"$ref":"#restricted"}}}`,
			want:  `{"properties":{"a":{"$anchor":"restricted","type":"array","unevaluatedItems":false},"b":{"type":"array","items":{}},"c":{"$ref":"#restricted"}}}`,
		},
		{
			name:  "dynamicAnchor propagates guard through dynamicRef",
			input: `{"$defs":{"base":{"$dynamicAnchor":"node","type":"array"}},"allOf":[{"$dynamicRef":"#node","unevaluatedItems":false}]}`,
			want:  `{"$defs":{"base":{"$dynamicAnchor":"node","type":"array"}},"allOf":[{"$dynamicRef":"#node","unevaluatedItems":false}]}`,
		},
		{
			name:  "anchor resolves within nested id resource only",
			input: `{"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"$anchor":"target","type":"array"}},"allOf":[{"$ref":"#target","unevaluatedItems":false}]},"y":{"type":"array"}}}`,
			want:  `{"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"$anchor":"target","type":"array"}},"allOf":[{"$ref":"#target","unevaluatedItems":false}]},"y":{"type":"array","items":{}}}}`,
		},
		{
			name:  "nested id resource local ref protects resource definition",
			input: `{"$defs":{"a":{"type":"array"}},"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}}}`,
			want:  `{"$defs":{"a":{"type":"array","items":{}}},"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}}}`,
		},
		{
			name:  "nested id resource local pointer resolves inside resource",
			input: `{"properties":{"x":{"$id":"https://example.org/child","properties":{"y":{"type":"array"}},"$ref":"#/properties/y","unevaluatedItems":false}}}`,
			want:  `{"properties":{"x":{"$id":"https://example.org/child","properties":{"y":{"type":"array"}},"$ref":"#/properties/y","unevaluatedItems":false}}}`,
		},
		{
			name:  "nested id resource without unevaluatedItems normalizes its local target",
			input: `{"$defs":{"a":{"type":"array"}},"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a"}}}`,
			want:  `{"$defs":{"a":{"type":"array","items":{}}},"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"type":"array","items":{}}},"$ref":"#/$defs/a"}}}`,
		},
		{
			name:  "document resource ref protects its target without blocking sibling normalization",
			input: `{"$id":"https://example.org/root","$defs":{"A":{"$id":"https://example.org/array","type":"array"}},"properties":{"a":{"$ref":"https://example.org/array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			want:  `{"$id":"https://example.org/root","$defs":{"A":{"$id":"https://example.org/array","type":"array"}},"properties":{"a":{"$ref":"https://example.org/array","unevaluatedItems":false},"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "relative document resource ref resolves against enclosing base URI",
			input: `{"$id":"https://example.org/schemas/root","$defs":{"A":{"$id":"array","type":"array"}},"properties":{"a":{"$ref":"array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			want:  `{"$id":"https://example.org/schemas/root","$defs":{"A":{"$id":"array","type":"array"}},"properties":{"a":{"$ref":"array","unevaluatedItems":false},"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "rootless relative id resource resolves against consistent document base",
			input: `{"$defs":{"A":{"$id":"array","type":"array"}},"properties":{"a":{"$id":"child","$ref":"array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			want:  `{"$defs":{"A":{"$id":"array","type":"array"}},"properties":{"a":{"$id":"child","$ref":"array","unevaluatedItems":false},"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "rootless relative resource identities remain distinct",
			input: `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"../array","type":"array"}},"properties":{"a":{"$ref":"array","unevaluatedItems":false},"c":{"$ref":"../array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			want:  `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"../array","type":"array"}},"properties":{"a":{"$ref":"array","unevaluatedItems":false},"c":{"$ref":"../array","unevaluatedItems":false},"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "relative directory id keeps trailing slash for nested refs",
			input: `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"dir/.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			want:  `{"$defs":{"A":{"$id":"array","type":"array","items":{}},"B":{"$id":"dir/.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "relative double-slash directory id keeps empty segment for nested refs",
			input: `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"dir//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			want:  `{"$defs":{"A":{"$id":"array","type":"array","items":{}},"B":{"$id":"dir//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "dot-double-slash directory id keeps empty segment for nested refs",
			input: `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":".//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			want:  `{"$defs":{"A":{"$id":"array","type":"array","items":{}},"B":{"$id":".//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "dot-double-slash directory id resolves against absolute root",
			input: `{"$id":"https://example.org/tools/schema.json","$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":".//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			want:  `{"$id":"https://example.org/tools/schema.json","$defs":{"A":{"$id":"array","type":"array","items":{}},"B":{"$id":".//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array","items":{}}}}`,
		},
		{
			name:  "rootless dot-double-slash ref targets and protects sibling resource",
			input: `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"/array","type":"array"}},"properties":{"x":{"$id":".//.","$ref":"../array","unevaluatedItems":false}}}`,
			want:  `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"/array","type":"array","items":{}}},"properties":{"x":{"$id":".//.","$ref":"../array","unevaluatedItems":false}}}`,
		},
		{
			name:  "rootless aliasing parent and root-relative refs guard conservatively",
			input: `{"$defs":{"A":{"$id":"../array","type":"array"}},"properties":{"x":{"$ref":"../array","unevaluatedItems":false},"y":{"$ref":"/array","unevaluatedItems":false},"z":{"type":"array"}}}`,
			want:  `{"$defs":{"A":{"$id":"../array","type":"array"}},"properties":{"x":{"$ref":"../array","unevaluatedItems":false},"y":{"$ref":"/array","unevaluatedItems":false},"z":{"type":"array"}}}`,
		},
		{
			name:  "rootless parent-climbing id cannot reconstruct synthetic directory",
			input: `{"$defs":{"A":{"$id":"../d3/array","type":"array"},"B":{"$id":"/array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}`,
			want:  `{"$defs":{"A":{"$id":"../d3/array","type":"array"},"B":{"$id":"/array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}`,
		},
		{
			name:  "encoded path separator in resource id stays distinct from slash",
			input: `{"$defs":{"A":{"$id":"a%2Fb","type":"array"},"B":{"$id":"a/b","type":"array"}},"properties":{"p":{"$ref":"a%2Fb","unevaluatedItems":false},"q":{"$ref":"a/b","unevaluatedItems":false},"s":{"type":"array"}}}`,
			want:  `{"$defs":{"A":{"$id":"a%2Fb","type":"array"},"B":{"$id":"a/b","type":"array"}},"properties":{"p":{"$ref":"a%2Fb","unevaluatedItems":false},"q":{"$ref":"a/b","unevaluatedItems":false},"s":{"type":"array","items":{}}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := decodeToolSchema(t, tc.input)
			before := decodeToolSchema(t, tc.input)
			got := NormalizeToolSchema(input)
			if !reflect.DeepEqual(input, before) {
				t.Fatalf("input map mutated:\n got %#v\nwant %#v", input, before)
			}
			want := decodeToolSchema(t, tc.want)
			if !reflect.DeepEqual(got, want) {
				gotJSON, _ := json.Marshal(got)
				t.Fatalf("normalized schema:\n got %s\nwant %s", gotJSON, tc.want)
			}
			if again := NormalizeToolSchema(got); !reflect.DeepEqual(again, got) {
				againJSON, _ := json.Marshal(again)
				t.Fatalf("normalizer is not idempotent:\n got %s", againJSON)
			}
			assertLocalToolRefsResolve(t, got)
		})
	}
}

func TestNormalizeToolSchemaUnresolvableLocalRefStaysConservative(t *testing.T) {
	for _, raw := range []string{
		`{"properties":{"x":{"$id":"https://example.org/child","$ref":"#/$defs/missing","unevaluatedItems":false},"y":{"type":"array"}}}`,
		`{"properties":{"x":{"$ref":"#missing","unevaluatedItems":false},"y":{"type":"array"}}}`,
		`{"$id":"https://example.org/root","properties":{"x":{"$ref":"https://example.org/missing","unevaluatedItems":false},"y":{"type":"array"}}}`,
		`{"$defs":{"A":{"$id":"same","type":"array"},"B":{"$id":"./same","type":"array"}},"properties":{"a":{"$ref":"same","unevaluatedItems":false},"b":{"type":"array"}}}`,
	} {
		input := decodeToolSchema(t, raw)
		got := NormalizeToolSchema(input)
		if want := decodeToolSchema(t, raw); !reflect.DeepEqual(got, want) {
			gotJSON, _ := json.Marshal(got)
			t.Fatalf("unresolvable local ref must guard conservatively, got %s", gotJSON)
		}
	}
}

func TestNormalizeToolSchemaDoesNotShareNestedValues(t *testing.T) {
	input := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tags": map[string]any{"type": "array"},
		},
	}
	out := NormalizeToolSchema(input)
	outProps := out["properties"].(map[string]any)
	outTags := outProps["tags"].(map[string]any)
	outTags["items"].(map[string]any)["type"] = "mutated"

	inProps := input["properties"].(map[string]any)
	inTags := inProps["tags"].(map[string]any)
	if _, ok := inTags["items"]; ok {
		t.Fatalf("output shares nested schema with input: %#v", input)
	}
}

func TestNormalizeToolSchemaNil(t *testing.T) {
	if got := NormalizeToolSchema(nil); got != nil {
		t.Fatalf("nil schema normalized to %#v", got)
	}
}

func assertLocalToolRefsResolve(t *testing.T, root map[string]any) {
	t.Helper()
	var resolve func(resource map[string]any, ref string)
	resolve = func(resource map[string]any, ref string) {
		var current any = resource
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			switch node := current.(type) {
			case map[string]any:
				next, ok := node[part]
				if !ok {
					t.Fatalf("ref %q does not resolve at %q", ref, part)
				}
				current = next
			case []any:
				var index int
				if _, err := fmt.Sscanf(part, "%d", &index); err != nil || index < 0 || index >= len(node) {
					t.Fatalf("ref %q does not resolve at %q", ref, part)
				}
				current = node[index]
			default:
				t.Fatalf("ref %q does not resolve at %q", ref, part)
			}
		}
	}
	var walk func(resource map[string]any, v any)
	walk = func(resource map[string]any, v any) {
		switch x := v.(type) {
		case map[string]any:
			if id, ok := x["$id"].(string); ok && id != "" {
				resource = x
			}
			if ref, ok := x["$ref"].(string); ok && strings.HasPrefix(ref, "#/") {
				resolve(resource, ref)
			}
			for _, child := range x {
				walk(resource, child)
			}
		case []any:
			for _, child := range x {
				walk(resource, child)
			}
		}
	}
	walk(root, root)
}

func TestRecursiveRefAndAnchorCounterexamplesKeepRejection(t *testing.T) {
	for _, tc := range []struct {
		name, schema, instance string
	}{
		{
			name:     "recursiveRef guard",
			schema:   `{"$schema":"https://json-schema.org/draft/2019-09/schema","type":["object","array"],"properties":{"a":{"$recursiveRef":"#","unevaluatedItems":false}}}`,
			instance: `{"a":[1]}`,
		},
		{
			name:     "anchor guard",
			schema:   `{"properties":{"a":{"$anchor":"restricted","type":"array","unevaluatedItems":false},"b":{"type":"array"},"c":{"$ref":"#restricted"}}}`,
			instance: `{"a":[1]}`,
		},
		{
			name:     "dependencies schema guard",
			schema:   `{"$defs":{"A":{"type":"array"}},"dependencies":{"flag":{"properties":{"a":{"$ref":"#/$defs/A","unevaluatedItems":false}}}}}`,
			instance: `{"flag":true,"a":[1]}`,
		},
		{
			name:     "rootless dot-double-slash parent ref guard",
			schema:   `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"/array","type":"array"}},"properties":{"x":{"$id":".//.","$ref":"../array","unevaluatedItems":false}}}`,
			instance: `{"x":[1]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := decodeToolSchema(t, tc.schema)
			normalized := NormalizeToolSchema(original)
			var instance any
			if err := json.Unmarshal([]byte(tc.instance), &instance); err != nil {
				t.Fatal(err)
			}
			for label, schema := range map[string]map[string]any{"original": original, "normalized": normalized} {
				if err := compileToolSchema(t, schema).Validate(instance); err == nil {
					t.Fatalf("%s schema accepted %s", label, tc.instance)
				}
			}
		})
	}
}

func TestNormalizeToolSchemaPreservesValidation(t *testing.T) {
	for _, tc := range []struct {
		name, schema string
		instances    []string
	}{
		{
			name:      "unevaluatedItems false union",
			schema:    `{"type":["array","string"],"unevaluatedItems":false}`,
			instances: []string{`[]`, `[1]`, `["a"]`, `"ok"`, `1`},
		},
		{
			name:      "unevaluatedItems schema union",
			schema:    `{"type":["array","string"],"unevaluatedItems":{"type":"string"}}`,
			instances: []string{`[]`, `[1]`, `["a"]`, `[1,"a"]`, `"ok"`},
		},
		{
			name:      "prefixItems with unevaluatedItems false",
			schema:    `{"type":["array","string"],"prefixItems":[{"type":"integer"}],"unevaluatedItems":false}`,
			instances: []string{`[]`, `[1]`, `[1,2]`, `["a"]`, `"ok"`},
		},
		{
			name:      "array unevaluatedItems false",
			schema:    `{"type":"array","unevaluatedItems":false}`,
			instances: []string{`[]`, `[1]`, `"ok"`},
		},
		{
			name:      "union with items and minLength",
			schema:    `{"type":["array","string"],"items":{"type":"integer"},"minLength":2,"description":"x"}`,
			instances: []string{`[]`, `[1,2]`, `["a"]`, `"ab"`, `"a"`},
		},
		{
			name:      "prefixItems with items false",
			schema:    `{"type":["array","string"],"prefixItems":[{"type":"integer"}],"items":false}`,
			instances: []string{`[]`, `[1]`, `[1,2]`, `"ok"`},
		},
		{
			name:      "properties named default and unevaluatedItems",
			schema:    `{"type":"object","properties":{"default":{"type":"array"},"enum":{"type":"array"},"const":{"type":"array"},"examples":{"type":"array"},"unevaluatedItems":{"type":"array"}}}`,
			instances: []string{`{}`, `{"default":[1,2]}`, `{"enum":[1]}`, `{"const":"x"}`, `{"examples":[]}`, `{"unevaluatedItems":[1]}`, `{"default":"x"}`},
		},
		{
			name:      "property named default with unevaluatedItems false",
			schema:    `{"type":"object","properties":{"default":{"type":"array","unevaluatedItems":false},"enum":{"type":"array"},"unevaluatedItems":{"type":"array"}}}`,
			instances: []string{`{}`, `{"default":[]}`, `{"default":[1]}`, `{"enum":[1,2]}`, `{"unevaluatedItems":[1]}`},
		},
		{
			name:      "independent sibling unevaluatedItems",
			schema:    `{"type":"object","properties":{"a":{"type":"array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"a":[]}`, `{"a":[1]}`, `{"b":[1,2]}`, `{"a":[],"b":[1]}`},
		},
		{
			name:      "local ref with unevaluatedItems false",
			schema:    `{"$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}`,
			instances: []string{`[]`, `[1]`, `"x"`},
		},
		{
			name:      "definitions ref with unevaluatedItems false",
			schema:    `{"definitions":{"a":{"type":["array","string"]}},"$ref":"#/definitions/a","unevaluatedItems":false}`,
			instances: []string{`[]`, `[1]`, `"ok"`, `1`},
		},
		{
			name:      "local ref under guarded branch",
			schema:    `{"$defs":{"a":{"type":"array"}},"allOf":[{"$ref":"#/$defs/a","unevaluatedItems":false}]}`,
			instances: []string{`[]`, `[1]`, `"x"`},
		},
		{
			name:      "local pointer into properties protected",
			schema:    `{"properties":{"x":{"type":"array"}},"allOf":[{"$ref":"#/properties/x","unevaluatedItems":false}]}`,
			instances: []string{`{}`, `{"x":[1]}`, `{"x":"s"}`},
		},
		{
			name:      "local ref without unevaluatedItems",
			schema:    `{"$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a"}`,
			instances: []string{`[]`, `[1,2]`, `"x"`},
		},
		{
			name:      "local ref chain with unevaluatedItems false",
			schema:    `{"$defs":{"a":{"$ref":"#/$defs/b"},"b":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}`,
			instances: []string{`[]`, `[1]`, `"x"`},
		},
		{
			name:      "properties refs",
			schema:    `{"type":["object","string"],"properties":{"a":{"type":"string"},"b":{"$ref":"#/properties/a"}}}`,
			instances: []string{`{}`, `{"a":"x"}`, `{"b":"y"}`, `{"b":1}`, `"ok"`},
		},
		{
			name:      "object union required",
			schema:    `{"type":["object","string"],"properties":{"a":{"type":"string"}},"required":["a"]}`,
			instances: []string{`{}`, `{"a":"x"}`, `"ok"`},
		},
		{
			name:      "nullable array items",
			schema:    `{"type":["array","null"],"items":{"type":"string"}}`,
			instances: []string{`[]`, `["a"]`, `[1]`, `null`},
		},
		{
			name:      "data keywords are not schemas",
			schema:    `{"type":"object","properties":{"a":{"type":"array"}},"default":{"unevaluatedItems":false},"enum":[{"type":"array"}],"const":{"unevaluatedItems":false},"examples":[{"unevaluatedItems":false}]}`,
			instances: []string{`{}`, `{"a":[1]}`, `{"a":"x"}`},
		},
		{
			name:      "prefixItems ref and union",
			schema:    `{"type":["array","string"],"prefixItems":[{"type":"array"}],"items":{"$ref":"#/prefixItems/0"}}`,
			instances: []string{`[]`, `[[1]]`, `[[1],"x"]`, `[[1],2]`, `"ok"`},
		},
		{
			name:      "dependencies schema value propagates unevaluatedItems guard",
			schema:    `{"$defs":{"A":{"type":"array"}},"dependencies":{"flag":{"properties":{"a":{"$ref":"#/$defs/A","unevaluatedItems":false}}}}}`,
			instances: []string{`{}`, `{"flag":true}`, `{"a":[1]}`, `{"flag":true,"a":[]}`, `{"flag":true,"a":[1]}`, `{"flag":true,"a":"s"}`},
		},
		{
			name:      "recursiveRef propagates unevaluatedItems guard",
			schema:    `{"$schema":"https://json-schema.org/draft/2019-09/schema","type":["object","array"],"properties":{"a":{"$recursiveRef":"#","unevaluatedItems":false}}}`,
			instances: []string{`{}`, `{"a":[]}`, `{"a":[1]}`, `[]`, `[1]`},
		},
		{
			name:      "recursiveAnchor resource stays guarded",
			schema:    `{"$schema":"https://json-schema.org/draft/2019-09/schema","$recursiveAnchor":true,"type":["object","array"],"properties":{"a":{"$recursiveRef":"#","unevaluatedItems":false}}}`,
			instances: []string{`{}`, `{"a":[]}`, `{"a":[1]}`, `[]`, `[1]`},
		},
		{
			name:      "local anchor resolves without over-guarding sibling",
			schema:    `{"properties":{"a":{"$anchor":"restricted","type":"array","unevaluatedItems":false},"b":{"type":"array"},"c":{"$ref":"#restricted"}}}`,
			instances: []string{`{}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"a":[]}`, `{"a":[1]}`, `{"c":[]}`, `{"c":[1]}`},
		},
		{
			name:      "dynamicAnchor propagates guard through dynamicRef",
			schema:    `{"$defs":{"base":{"$dynamicAnchor":"node","type":"array"}},"allOf":[{"$dynamicRef":"#node","unevaluatedItems":false}]}`,
			instances: []string{`[]`, `[1]`, `"x"`},
		},
		{
			name:      "anchor resolves within nested id resource",
			schema:    `{"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"$anchor":"target","type":"array"}},"allOf":[{"$ref":"#target","unevaluatedItems":false}]},"y":{"type":"array"}}}`,
			instances: []string{`{}`, `{"y":[1]}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`},
		},
		{
			name:      "nested id resource local ref under unevaluatedItems",
			schema:    `{"$defs":{"a":{"type":"array"}},"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a","unevaluatedItems":false}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`},
		},
		{
			name:      "nested id resource local pointer under unevaluatedItems",
			schema:    `{"properties":{"x":{"$id":"https://example.org/child","properties":{"y":{"type":"array"}},"$ref":"#/properties/y","unevaluatedItems":false}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`},
		},
		{
			name:      "nested id resource local ref without unevaluatedItems",
			schema:    `{"$defs":{"a":{"type":"array"}},"properties":{"x":{"$id":"https://example.org/child","$defs":{"a":{"type":"array"}},"$ref":"#/$defs/a"}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1,2]}`, `{"x":"s"}`},
		},
		{
			name:      "document resource ref with unevaluatedItems",
			schema:    `{"$id":"https://example.org/root","$defs":{"A":{"$id":"https://example.org/array","type":"array"}},"properties":{"a":{"$ref":"https://example.org/array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"b":[]}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"a":[]}`, `{"a":[1]}`, `{"a":"s"}`},
		},
		{
			name:      "rootless relative id resource ref with unevaluatedItems",
			schema:    `{"$defs":{"A":{"$id":"array","type":"array"}},"properties":{"a":{"$id":"child","$ref":"array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"b":[]}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"a":[]}`, `{"a":[1]}`, `{"a":"s"}`},
		},
		{
			name:      "rootless relative resource identities stay distinct",
			schema:    `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"../array","type":"array"}},"properties":{"a":{"$ref":"array","unevaluatedItems":false},"c":{"$ref":"../array","unevaluatedItems":false},"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"b":[]}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"a":[]}`, `{"a":[1]}`, `{"a":"s"}`, `{"c":[]}`, `{"c":[1]}`, `{"c":"s"}`, `{"a":[],"c":[],"b":[]}`},
		},
		{
			name:      "relative directory id keeps trailing slash for nested refs",
			schema:    `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"dir/.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`, `{"b":[]}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"x":[],"b":[]}`},
		},
		{
			name:      "relative double-slash directory id keeps empty segment for nested refs",
			schema:    `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"dir//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`, `{"b":[]}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"x":[],"b":[]}`},
		},
		{
			name:      "dot-double-slash directory id keeps empty segment for nested refs",
			schema:    `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":".//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`, `{"b":[]}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"x":[],"b":[]}`},
		},
		{
			name:      "dot-double-slash directory id resolves against absolute root",
			schema:    `{"$id":"https://example.org/tools/schema.json","$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":".//.","$defs":{"C":{"$id":"array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}},"allOf":[{"$ref":"#/$defs/B"}],"properties":{"b":{"type":"array"}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`, `{"b":[]}`, `{"b":[1,2]}`, `{"b":"x"}`, `{"x":[],"b":[]}`},
		},
		{
			name:      "rootless dot-double-slash ref targets sibling resource",
			schema:    `{"$defs":{"A":{"$id":"array","type":"array"},"B":{"$id":"/array","type":"array"}},"properties":{"x":{"$id":".//.","$ref":"../array","unevaluatedItems":false}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`},
		},
		{
			name:      "rootless aliasing parent and root-relative refs",
			schema:    `{"$defs":{"A":{"$id":"../array","type":"array"}},"properties":{"x":{"$ref":"../array","unevaluatedItems":false},"y":{"$ref":"/array","unevaluatedItems":false},"z":{"type":"array"}}}`,
			instances: []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`, `{"y":[]}`, `{"y":[1]}`, `{"y":"s"}`, `{"z":[]}`, `{"z":[1]}`, `{"x":[],"y":[],"z":[]}`},
		},
		{
			name:      "encoded path separator resource identities stay distinct",
			schema:    `{"$defs":{"A":{"$id":"a%2Fb","type":"array"},"B":{"$id":"a/b","type":"array"}},"properties":{"p":{"$ref":"a%2Fb","unevaluatedItems":false},"q":{"$ref":"a/b","unevaluatedItems":false},"s":{"type":"array"}}}`,
			instances: []string{`{}`, `{"p":[]}`, `{"p":[1]}`, `{"p":"x"}`, `{"q":[]}`, `{"q":[1]}`, `{"q":"x"}`, `{"s":[]}`, `{"s":[1]}`, `{"s":"x"}`, `{"p":[],"q":[],"s":[]}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := decodeToolSchema(t, tc.schema)
			normalized := NormalizeToolSchema(original)
			origValidator := compileToolSchema(t, original)
			normValidator := compileToolSchema(t, normalized)
			for _, raw := range tc.instances {
				var instance any
				if err := json.Unmarshal([]byte(raw), &instance); err != nil {
					t.Fatalf("decode instance %s: %v", raw, err)
				}
				origErr := origValidator.Validate(instance)
				normErr := normValidator.Validate(instance)
				if (origErr == nil) != (normErr == nil) {
					normalizedJSON, _ := json.Marshal(normalized)
					t.Fatalf("validation changed for %s (original err=%v, normalized err=%v)\nnormalized: %s", raw, origErr, normErr, normalizedJSON)
				}
			}
		})
	}
}

func compileToolSchema(t *testing.T, schema map[string]any) *jsonschema.Schema {
	t.Helper()
	compiled, err := tryCompileToolSchemaAt(t, schema, "https://example.org/tools/schema.json")
	if err != nil {
		raw, _ := json.Marshal(schema)
		t.Fatalf("compile schema %s: %v", raw, err)
	}
	return compiled
}

func tryCompileToolSchemaAt(t *testing.T, schema map[string]any, retrievalURI string) (*jsonschema.Schema, error) {
	t.Helper()
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(retrievalURI, doc); err != nil {
		return nil, err
	}
	return c.Compile(retrievalURI)
}

func TestNormalizeToolSchemaSyntheticDirectoryCollision(t *testing.T) {
	const schema = `{"$defs":{"A":{"$id":"../d3/array","type":"array"},"B":{"$id":"/array","type":"array"}},"properties":{"x":{"$ref":"array","unevaluatedItems":false}}}`
	for _, retrievalURI := range []string{
		"https://example.org/schema.json",
		"https://example.org/tools/schema.json",
	} {
		t.Run(retrievalURI, func(t *testing.T) {
			original := decodeToolSchema(t, schema)
			normalized := NormalizeToolSchema(original)
			origValidator, origCompileErr := tryCompileToolSchemaAt(t, original, retrievalURI)
			normValidator, normCompileErr := tryCompileToolSchemaAt(t, normalized, retrievalURI)
			if (origCompileErr == nil) != (normCompileErr == nil) {
				t.Fatalf("compile outcome changed: original err=%v normalized err=%v", origCompileErr, normCompileErr)
			}
			if origCompileErr != nil {
				// At depth 1 the relative reference has no embedded target; both
				// forms fail identically rather than validating divergently.
				return
			}
			for _, raw := range []string{`{}`, `{"x":[]}`, `{"x":[1]}`, `{"x":"s"}`} {
				var instance any
				if err := json.Unmarshal([]byte(raw), &instance); err != nil {
					t.Fatal(err)
				}
				origErr := origValidator.Validate(instance)
				normErr := normValidator.Validate(instance)
				if (origErr == nil) != (normErr == nil) {
					normalizedJSON, _ := json.Marshal(normalized)
					t.Fatalf("validation changed for %s (original err=%v, normalized err=%v)\nnormalized: %s", raw, origErr, normErr, normalizedJSON)
				}
				if raw == `{"x":[1]}` && normErr == nil {
					t.Fatalf("expected %s to be rejected at %s", raw, retrievalURI)
				}

			}
		})
	}
}

func TestNormalizeAnthropicCompatibleTools(t *testing.T) {
	compliant := `{"model":"x","tools":[{"name":"a","input_schema":{"type":"object","properties":{"x":{"type":"string"}}}},{"type":"server_tool","name":"s"}]}`
	out, err := NormalizeAnthropicCompatibleTools([]byte(compliant))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != compliant {
		t.Fatalf("compliant body changed: %s", out)
	}

	raw := `{"model":"x","tools":[{"name":"files","input_schema":{"type":"object","properties":{"paths":{"type":["array","string"]},"cursor":{"type":["string","null"]}}}}]}`
	out, err = NormalizeAnthropicCompatibleTools([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
	props := parsed.Tools[0].InputSchema["properties"].(map[string]any)
	paths := props["paths"].(map[string]any)
	if _, ok := paths["type"]; ok {
		t.Fatalf("type array retained: %#v", paths)
	}
	branches, ok := paths["anyOf"].([]any)
	if !ok || len(branches) != 2 {
		t.Fatalf("missing anyOf branches: %#v", paths)
	}
	arrayBranch := branches[0].(map[string]any)
	if arrayBranch["type"] != "array" || arrayBranch["items"] == nil {
		t.Fatalf("array branch missing items: %#v", arrayBranch)
	}
	cursor := props["cursor"].(map[string]any)
	if !reflect.DeepEqual(cursor["type"], []any{"string", "null"}) {
		t.Fatalf("nullable single type changed: %#v", cursor)
	}
	again, err := NormalizeAnthropicCompatibleTools(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(out) {
		t.Fatalf("normalized body not idempotent: %s", again)
	}
}

func TestNormalizeAnthropicCompatibleToolsPreservesNumbers(t *testing.T) {
	raw := `{"tools":[{"name":"x","input_schema":{"type":"object","properties":{"constraint":{"const":9007199254740993},"tags":{"type":["array","string"]}}}}]}`
	out, err := NormalizeAnthropicCompatibleTools([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("9007199254740993")) || bytes.Contains(out, []byte("9007199254740992")) {
		t.Fatalf("large integer lost precision: %s", out)
	}
}

func TestBridgeOpenAIChatNormalizesToolSchemas(t *testing.T) {
	ingress := IngressInfo{Protocol: config.ProtocolAnthropic, Family: config.FamilyGenerative}
	raw := `{"model":"claude","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"files","input_schema":{"type":"object","properties":{"constraint":{"const":9007199254740993},"paths":{"type":["array","string"]}}}}]}`
	body, _, err := NewBridge().BuildUpstreamBody(testCand(config.ProtocolOpenAIChat, "gpt-5"), ingress, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte("9007199254740993")) || bytes.Contains(body, []byte("9007199254740992")) {
		t.Fatalf("openai-chat bridge lost large integer precision: %s", body)
	}
	var payload struct {
		Tools []struct {
			Function struct {
				Name       string         `json:"name"`
				Parameters map[string]any `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	props := payload.Tools[0].Function.Parameters["properties"].(map[string]any)
	paths := props["paths"].(map[string]any)
	if _, ok := paths["type"]; ok {
		t.Fatalf("openai-chat bridge retained type array: %s", body)
	}
	branches, ok := paths["anyOf"].([]any)
	if !ok || len(branches) != 2 {
		t.Fatalf("openai-chat bridge missing anyOf branches: %#v", paths)
	}
	if branches[0].(map[string]any)["items"] == nil {
		t.Fatalf("openai-chat bridge array branch missing items: %#v", branches[0])
	}
}
