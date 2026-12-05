package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// UnmarshalJSON rejects explicit null for optional detail arrays, so it cannot
// accidentally turn into either an omitted field or a destructive clear.
func (input *ProductUpsertInput) UnmarshalJSON(data []byte) error {
	type plain ProductUpsertInput
	var next plain
	request := struct {
		*plain
		Attributes     json.RawMessage `json:"attributes"`
		SuitableFor    json.RawMessage `json:"suitable_for"`
		NotSuitableFor json.RawMessage `json:"not_suitable_for"`
	}{plain: &next}
	if err := json.Unmarshal(data, &request); err != nil {
		return err
	}
	for _, field := range []struct {
		name   string
		raw    json.RawMessage
		target any
	}{
		{"attributes", request.Attributes, &next.Attributes},
		{"suitable_for", request.SuitableFor, &next.SuitableFor},
		{"not_suitable_for", request.NotSuitableFor, &next.NotSuitableFor},
	} {
		if len(field.raw) == 0 {
			continue
		}
		if bytes.Equal(bytes.TrimSpace(field.raw), []byte("null")) {
			return fmt.Errorf("%s 必须为数组，清空请提交 []", field.name)
		}
		if err := json.Unmarshal(field.raw, field.target); err != nil {
			return err
		}
	}
	*input = ProductUpsertInput(next)
	return nil
}

// ValidateDetails only validates submitted fields; existing catalog data and
// clients omitting these fields keep their previous behavior.
func (input ProductUpsertInput) ValidateDetails() error {
	if input.Attributes != nil {
		if *input.Attributes == nil {
			return fmt.Errorf("详细参数必须为数组，清空请提交 []")
		}
		for _, attribute := range *input.Attributes {
			if strings.TrimSpace(attribute.Key) == "" || strings.TrimSpace(attribute.Value) == "" {
				return fmt.Errorf("详细参数的名称和值不能为空")
			}
		}
	}
	for _, field := range []struct {
		name   string
		values *[]string
	}{{"适用人群", input.SuitableFor}, {"不适用人群", input.NotSuitableFor}} {
		if field.values == nil {
			continue
		}
		if *field.values == nil {
			return fmt.Errorf("%s必须为数组，清空请提交 []", field.name)
		}
		for _, value := range *field.values {
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("%s的内容不能为空", field.name)
			}
		}
	}
	return nil
}
