package bootstrap

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/voocel/agentcore"
)

// repairToolArgs nắn tham số do model local viết theo schema của công cụ, ở những chỗ
// ý định đã rõ: hằng số sai hoa thường, trường cho phép null nhưng bị bỏ sót, ghi giá
// trị ngoài danh mục, hoặc gửi object rỗng. Server local không ép schema như cloud, nên
// để nguyên thì cả lệnh nộp chương bị từ chối chỉ vì "Quest" viết hoa.
//
// Schema gốc không bị nới: cloud vẫn cần bản chặt. Không có gì phải nắn thì trả về
// đúng các byte ban đầu.
func repairToolArgs(tools []agentcore.ToolSpec, call agentcore.ToolCall) agentcore.ToolCall {
	i := slices.IndexFunc(tools, func(tool agentcore.ToolSpec) bool { return tool.Name == call.Name })
	if i < 0 || call.ArgsInvalid {
		return call
	}
	schema, ok := tools[i].Parameters.(map[string]any)
	if !ok {
		return call
	}
	decoder := json.NewDecoder(bytes.NewReader(call.Args))
	decoder.UseNumber()
	var args map[string]any
	if decoder.Decode(&args) != nil || args == nil || !repairObject(schema, args) {
		return call
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(args) != nil {
		return call
	}
	call.Args = bytes.TrimSpace(out.Bytes())
	return call
}

// repairObject sửa trực tiếp trên value, trả về true nếu có thay đổi.
func repairObject(schema, value map[string]any) bool {
	properties, _ := schema["properties"].(map[string]any)
	required := schemaStrings(schema["required"])
	changed := false
	for name, raw := range properties {
		property, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		current, present := value[name]
		if !present {
			if slices.Contains(required, name) && schemaNullable(property) {
				value[name] = nil
				changed = true
			}
			continue
		}
		if fixed, ok := repairValue(property, current); ok {
			value[name] = fixed
			changed = true
		}
	}
	return changed
}

func repairValue(schema map[string]any, value any) (any, bool) {
	switch v := value.(type) {
	case string:
		options := schemaStrings(schema["enum"])
		if len(options) == 0 || slices.Contains(options, v) {
			return nil, false
		}
		for _, option := range options {
			if strings.EqualFold(option, strings.TrimSpace(v)) {
				return option, true
			}
		}
		return nil, schemaNullable(schema)
	case map[string]any:
		if schemaNullable(schema) && blankObject(v) {
			return nil, true
		}
		return v, repairObject(schema, v)
	case []any:
		items, ok := schema["items"].(map[string]any)
		if !ok {
			return nil, false
		}
		changed := false
		for i := range v {
			if fixed, ok := repairValue(items, v[i]); ok {
				v[i] = fixed
				changed = true
			}
		}
		return v, changed
	}
	return nil, false
}

func blankObject(value map[string]any) bool {
	for _, field := range value {
		text, isText := field.(string)
		if field != nil && (!isText || strings.TrimSpace(text) != "") {
			return false
		}
	}
	return true
}

func schemaNullable(schema map[string]any) bool {
	return slices.Contains(schemaStrings(schema["type"]), "null")
}

func schemaStrings(raw any) []string {
	switch values := raw.(type) {
	case []string:
		return values
	case []any:
		var out []string
		for _, value := range values {
			if text, ok := value.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}
