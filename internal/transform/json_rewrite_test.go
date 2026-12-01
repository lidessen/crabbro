package transform

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func decodeRewriteObject(t *testing.T, input string) map[string]any {
	t.Helper()
	var obj map[string]any
	dec := json.NewDecoder(strings.NewReader(input))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestJSONRewritesApplyInOrder(t *testing.T) {
	params := decodeRewriteObject(t, `{"edits":[
	  {"select":"$.messages[*]","where":{"role":"system","active":true},
	   "set":{"role":"user","cache":{"ttl":"5m"}},"remove":["clear_at","absent"]},
	  {"select":"$.messages[0].cache","set":{"ttl":"1h"}},
	  {"select":"$.messages[1]","where":{"role":"user"},"set":{"nullable":null}},
	  {"select":"$.messages[3]","where":{"nullable":null},"set":{"unexpected":true}},
	  {"select":"$.messages[9]","set":{"unexpected":true}},
	  {"select":"$.missing[*]","set":{"unexpected":true}},
	  {"select":"$","where":{"limit":9007199254740993},"set":{"done":true}}
	]}`)
	edits, err := ParseJSONRewrites(params)
	if err != nil {
		t.Fatal(err)
	}
	obj := decodeRewriteObject(t, `{"messages":[
	  {"role":"system","active":true,"clear_at":"next"},
	  {"role":"system","active":true},
	  {"role":"system","active":"true","clear_at":"keep"},
	  {"role":"assistant"}
	],"limit":9007199254740993}`)
	changed, err := ApplyJSONRewrites(obj, edits, 1024)
	if err != nil || !changed {
		t.Fatalf("changed=%v, error=%v", changed, err)
	}
	want := decodeRewriteObject(t, `{"messages":[
	  {"role":"user","active":true,"cache":{"ttl":"1h"}},
	  {"role":"user","active":true,"cache":{"ttl":"5m"},"nullable":null},
	  {"role":"system","active":"true","clear_at":"keep"},
	  {"role":"assistant"}
	],"limit":9007199254740993,"done":true}`)
	if !reflect.DeepEqual(obj, want) {
		t.Fatalf("got %#v, want %#v", obj, want)
	}
	changed, err = ApplyJSONRewrites(obj, edits, 0)
	if err != nil || changed {
		t.Fatalf("idempotent replay: changed=%v, error=%v", changed, err)
	}
}

func TestJSONRewriteRejectsGrowth(t *testing.T) {
	params := decodeRewriteObject(t, `{"edits":[
	  {"select":"$.items[*]","set":{"added":"0123456789"}}
	]}`)
	edits, err := ParseJSONRewrites(params)
	if err != nil {
		t.Fatal(err)
	}
	obj := decodeRewriteObject(t, `{"items":[{},{}]}`)
	if _, err := ApplyJSONRewrites(obj, edits, 24); err == nil {
		t.Fatal("accepted a rewrite that grows beyond the available budget")
	}
}

func TestParseJSONRewritesRejectsInvalidEdits(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"legacy", `{"path":"messages.*.role","from":"system","to":"user"}`},
		{"empty", `{"edits":[]}`},
		{"nested where", `{"edits":[{"select":"$","where":{"role":{}},"remove":["a"]}]}`},
		{"no change", `{"edits":[{"select":"$","where":{"a":null}}]}`},
		{"conflicting fields", `{"edits":[{"select":"$","set":{"a":true},"remove":["a"]}]}`},
		{"invalid selector", `{"edits":[{"select":"$.items[?@.role]","remove":["a"]}]}`},
		{"invalid field", `{"edits":[{"select":"$","set":{"a.b":"value"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseJSONRewrites(decodeRewriteObject(t, tc.input)); err == nil {
				t.Fatal("accepted invalid edit parameters")
			}
		})
	}
}
