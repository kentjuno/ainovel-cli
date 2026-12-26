package tools

import "strings"

// unescapeProse gỡ lớp escape JSON bị thừa mà model local đôi khi để lại trong văn:
// \" thay cho dấu nháy, \n thay cho xuống dòng. Chỉ gỡ khi cả đoạn đều bị escape;
// đoạn có lẫn dấu nháy hoặc xuống dòng thật thì ký tự \ có thể là chủ ý.
func unescapeProse(text string) string {
	if n := strings.Count(text, `\"`); n > 0 && n == strings.Count(text, `"`) {
		text = strings.ReplaceAll(text, `\"`, `"`)
	}
	if strings.Contains(text, `\n`) && !strings.Contains(text, "\n") {
		text = strings.ReplaceAll(text, `\n`, "\n")
	}
	return text
}
