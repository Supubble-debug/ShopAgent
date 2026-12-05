package domain

import (
	"encoding/json"
	"testing"
)

func TestProductDetailInputPresence(t *testing.T) {
	for _, field := range []string{"attributes", "suitable_for", "not_suitable_for"} {
		t.Run(field, func(t *testing.T) {
			var omitted ProductUpsertInput
			if err := json.Unmarshal([]byte(`{"name":"旧客户端"}`), &omitted); err != nil || omitted.Attributes != nil || omitted.SuitableFor != nil || omitted.NotSuitableFor != nil || omitted.ValidateDetails() != nil {
				t.Fatal("omission lost compatibility", omitted, err)
			}
			var empty ProductUpsertInput
			if err := json.Unmarshal([]byte(`{"`+field+`":[]}`), &empty); err != nil || empty.ValidateDetails() != nil {
				t.Fatal("explicit [] rejected", empty, err)
			}
			encoded, err := json.Marshal(empty)
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &raw); err != nil || string(raw[field]) != "[]" {
				t.Fatal("explicit [] lost during round trip", string(encoded), err)
			}
			for _, value := range []string{"null", `{}`, `""`, `[null]`, `[""]`} {
				var invalid ProductUpsertInput
				err := json.Unmarshal([]byte(`{"`+field+`":`+value+`}`), &invalid)
				if err == nil && invalid.ValidateDetails() == nil {
					t.Fatalf("accepted invalid %s: %s", field, value)
				}
			}
		})
	}
	// Programmatic callers cannot pass a pointer to a nil slice as a clear.
	var attributes []ProductAttribute
	var people []string
	for _, input := range []ProductUpsertInput{{Attributes: &attributes}, {SuitableFor: &people}, {NotSuitableFor: &people}} {
		if input.ValidateDetails() == nil {
			t.Fatal("nil array pointer accepted")
		}
	}
	var valid ProductUpsertInput
	if err := json.Unmarshal([]byte(`{"attributes":[{"key":"连接方式","value":"蓝牙"},{"key":"重量","value":"88","unit":"g"}],"suitable_for":["办公"],"not_suitable_for":["有线用户"]}`), &valid); err != nil || valid.ValidateDetails() != nil {
		t.Fatal("valid details rejected", valid, err)
	}
}
