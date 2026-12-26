package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/voocel/ainovel-cli/internal/errs"
)

// 本地小模型调用 save_foundation 时有几类稳定复现、含义却毫无歧义的格式偏差：
// 漏传 type、把内容多包一层、把字符串数组写成一个字符串。实测 gemma4:12b 收到
// 报错后会原样重发，直到 StopGuard 终止整轮规划，所以这里直接按含义接收。
// 有歧义的一律报错，不猜。

// foundationWrapperKeys 是模型给 content 多包一层时会用的键。
var foundationWrapperKeys = map[string]string{
	"premise": "premise", "outline": "outline", "layered_outline": "layered_outline",
	"characters": "characters", "world_rules": "world_rules",
	"compass": "update_compass", "update_compass": "update_compass",
}

// resolveFoundationInput 归一化 type 与 content。append_volume / complete_book 会改变
// 全书走向，从不推断，必须显式声明。
func resolveFoundationInput(typ, content string) (string, string, error) {
	typ = strings.TrimSpace(typ)
	if typ == "compass" {
		typ = "update_compass"
	}

	var value any
	if json.Unmarshal([]byte(content), &value) != nil {
		if typ == "" && strings.HasPrefix(strings.TrimSpace(content), "# ") {
			return "premise", content, nil
		}
		return requireFoundationType(typ, content)
	}
	if object, ok := value.(map[string]any); ok && len(object) == 1 {
		for key := range object {
			wrapped, known := foundationWrapperKeys[key]
			if !known || (typ != "" && typ != wrapped) {
				break
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal([]byte(content), &raw); err != nil {
				return "", "", fmt.Errorf("unwrap content: %w: %w", errs.ErrToolArgs, err)
			}
			inner, err := normalizeFoundationContent(raw[key])
			if err != nil {
				return "", "", err
			}
			return wrapped, inner, nil
		}
	}

	inferred := inferFoundationType(value)
	switch {
	case typ == "":
		return requireFoundationType(inferred, content)
	case typ == "outline" && inferred == "layered_outline":
		return inferred, content, nil
	}
	return typ, content, nil
}

func requireFoundationType(typ, content string) (string, string, error) {
	if typ == "" {
		return "", "", fmt.Errorf(`缺少 type，且无法从 content 判断要保存什么。每次调用只保存一项，type 与 content 并列，`+
			`例如 {"type":"characters","content":[...]}；type 可选 premise / outline / layered_outline / characters / world_rules / update_compass / append_volume / complete_book: %w`, errs.ErrToolArgs)
	}
	return typ, content, nil
}

// inferFoundationType 按各类型独有的字段判断；看不出来返回空串。
func inferFoundationType(value any) string {
	if object, ok := value.(map[string]any); ok {
		if _, ok := object["ending_direction"]; ok {
			return "update_compass"
		}
		return ""
	}
	items, _ := value.([]any)
	inferred := ""
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			return ""
		}
		has := func(key string) bool { _, ok := object[key]; return ok }
		current := ""
		switch {
		case has("arcs"):
			current = "layered_outline"
		case has("core_event"):
			current = "outline"
		case has("rule"):
			current = "world_rules"
		case has("name") && (has("role") || has("traits") || has("description")):
			current = "characters"
		}
		if current == "" || (inferred != "" && inferred != current) {
			return ""
		}
		inferred = current
	}
	return inferred
}

// foundationListFields 是设定里的字符串数组字段。值为 true 的是短词列表，可按逗号
// 拆分；其余是整句，句内逗号不是分隔符，只按换行和分号拆。
var foundationListFields = map[string]bool{
	"traits": true, "aliases": true, "scenes": false, "open_threads": false,
}

// coerceStringLists 把写成单个字符串的数组字段还原成数组；没有可还原的返回 false。
func coerceStringLists(content string) (string, bool) {
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", false
	}
	changed := false
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case []any:
			for _, item := range node {
				walk(item)
			}
		case map[string]any:
			for key, child := range node {
				commas, isList := foundationListFields[key]
				if text, ok := child.(string); ok && isList {
					node[key] = splitStringList(text, commas)
					changed = true
					continue
				}
				walk(child)
			}
		}
	}
	walk(value)
	if !changed {
		return "", false
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", false
	}
	return out.String(), true
}

func splitStringList(text string, commas bool) []string {
	var list []string
	if json.Unmarshal([]byte(text), &list) == nil {
		return list
	}
	separators := "\n;；"
	if commas {
		separators += ",，、"
	}
	list = []string{}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(separators, r) }) {
		part = strings.TrimFunc(part, func(r rune) bool { return unicode.IsSpace(r) || r == '-' || r == '•' })
		if part != "" {
			list = append(list, part)
		}
	}
	return list
}

// decodeFoundationJSON 解析 save_foundation 的 content 字段，失败时指出具体位置或字段，
// 让 LLM 下一次重试能直接定位而不是盲猜。
func decodeFoundationJSON(typeName, content string, out any) error {
	err := json.Unmarshal([]byte(content), out)
	if err == nil {
		return nil
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		if coerced, ok := coerceStringLists(content); ok {
			if err = json.Unmarshal([]byte(coerced), out); err == nil {
				return nil
			}
		}
		if errors.As(err, &typeErr) {
			return fmt.Errorf("parse %s JSON: %w: %w — JSON 语法没有问题，是字段类型不对：%s 需要 %s，收到的是 %s。只改这个字段再提交",
				typeName, errs.ErrToolArgs, err, fieldLabel(typeErr.Field), jsonKindLabel(typeErr.Type.Kind().String()), jsonKindLabel(typeErr.Value))
		}
	}
	hint := `常见原因：字符串值中的双引号未转义为 \", 换行未转义为 \n, 或对象字段间漏了逗号。请整段重新生成一次。`
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		line, col := offsetToLineCol(content, int(syntaxErr.Offset))
		return fmt.Errorf("parse %s JSON (line %d col %d): %w: %w — %s", typeName, line, col, errs.ErrToolArgs, err, hint)
	}
	return fmt.Errorf("parse %s JSON: %w: %w — %s", typeName, errs.ErrToolArgs, err, hint)
}

func fieldLabel(field string) string {
	if field = strings.Trim(field, "."); field == "" {
		return "content"
	}
	return field
}

func jsonKindLabel(kind string) string {
	switch kind {
	case "slice", "array":
		return `数组（如 ["a","b"]）`
	case "struct", "map", "object":
		return "对象"
	case "string":
		return "字符串"
	case "int", "number":
		return "数字"
	case "bool":
		return "布尔值"
	}
	return kind
}
