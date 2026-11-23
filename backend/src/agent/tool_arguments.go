package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Shared strict JSON/object and scalar decoder for all Agent tools.
type toolArgumentObject struct {
	fields map[string]json.RawMessage
	err    *toolArgumentError
	path   string
}

func (o *toolArgumentObject) fail(code, field, reason string) {
	if o.err == nil {
		if o.path != "" {
			if field == "$" {
				field = o.path
			} else {
				field = o.path + "." + field
			}
		}
		o.err = &toolArgumentError{Code: code, Field: field, Reason: reason}
	}
}

func decodeToolArgumentObject(raw json.RawMessage, allowed []string, allowMissing bool, path string) *toolArgumentObject {
	o := &toolArgumentObject{fields: make(map[string]json.RawMessage), path: path}
	if len(raw) == 0 {
		if !allowMissing {
			o.fail("missing_field", "$", "必须提供 arguments JSON 对象")
		}
		return o
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		o.fail("invalid_json", "$", "arguments 必须是完整合法的 UTF-8 JSON，不能包含尾随数据")
		return o
	}
	raw = bytes.TrimSpace(raw)
	if bytes.Equal(raw, []byte("null")) {
		o.fail("null_not_allowed", "$", "arguments 不能为 null，请提供 JSON 对象")
		return o
	}
	if raw[0] != '{' {
		code := "expected_object"
		if path != "" {
			code = "invalid_type"
		}
		o.fail(code, "$", "arguments 必须是 JSON 对象")
		return o
	}
	// Decode field by field to retain presence/null and reject duplicates. json.Valid
	// above guarantees the whole document is valid before any values are examined.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		o.fail("invalid_json", "$", "无法解码 arguments 对象")
		return o
	}
	keys := []string{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			o.fail("invalid_json", "$", "无法解码字段名")
			return o
		}
		key, ok := token.(string)
		if !ok {
			o.fail("invalid_json", "$", "字段名必须是字符串")
			return o
		}
		if _, exists := o.fields[key]; exists {
			o.fail("duplicate_field", key, "字段不能重复提供")
			return o
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			o.fail("invalid_json", key, "无法解码字段值")
			return o
		}
		o.fields[key] = value
		keys = append(keys, key)
	}
	if _, err := decoder.Token(); err != nil {
		o.fail("invalid_json", "$", "arguments 对象不完整")
		return o
	}
	for _, key := range keys {
		if !containsString(allowed, key) {
			o.fail("unknown_field", key, "工具不接受此字段；仅允许："+strings.Join(allowed, ", "))
			return o
		}
	}
	return o
}

func (o *toolArgumentObject) field(name string, required bool) (json.RawMessage, bool) {
	if o.err != nil {
		return nil, false
	}
	raw, exists := o.fields[name]
	if !exists {
		if required {
			o.fail("missing_field", name, "必填字段缺失")
		}
		return nil, false
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		o.fail("null_not_allowed", name, "字段不能为 null；可选字段请省略，必填字段请提供合法值")
		return nil, false
	}
	return raw, true
}

func (o *toolArgumentObject) stringField(name string, required bool, fallback string, minChars, maxChars int) string {
	raw, exists := o.field(name, required)
	if !exists {
		if o.err != nil {
			return ""
		}
		return fallback
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		o.fail("invalid_type", name, "必须是字符串")
		return ""
	}
	value = strings.TrimSpace(value)
	length := utf8.RuneCountInString(value)
	if length < minChars {
		o.fail("invalid_value", name, "去除首尾空白后不能为空")
	}
	if maxChars > 0 && length > maxChars {
		o.fail("invalid_value", name, fmt.Sprintf("去除首尾空白后不能超过 %d 字符", maxChars))
	}
	return value
}

func (o *toolArgumentObject) intField(name string, required bool, minValue, maxValue int64) *int {
	value := o.int64Field(name, required, minValue, maxValue)
	if value == nil {
		return nil
	}
	result := int(*value)
	return &result
}

func (o *toolArgumentObject) int64Field(name string, required bool, minValue, maxValue int64) *int64 {
	raw, exists := o.field(name, required)
	if !exists {
		return nil
	}
	text := string(raw)
	// JSON validity is checked first; this rejects decimal/exponent notation as well
	// as strings/bools/objects, while classifying overflowing integer literals as values.
	for i, char := range text {
		if char == '-' && i == 0 {
			continue
		}
		if char < '0' || char > '9' {
			o.fail("invalid_type", name, "必须是 JSON 整数，不能是字符串、小数或指数形式")
			return nil
		}
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value < minValue || value > maxValue {
		o.fail("invalid_value", name, fmt.Sprintf("整数范围必须为 %d..%d", minValue, maxValue))
		return nil
	}
	return &value
}

func (o *toolArgumentObject) boolField(name string) *bool {
	raw, exists := o.field(name, false)
	if !exists {
		return nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		o.fail("invalid_type", name, "必须是 boolean（true 或 false）")
		return nil
	}
	return &value
}
