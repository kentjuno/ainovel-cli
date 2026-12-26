package tools

import (
	"regexp"
	"strings"
)

// draftModeResidue nhận ra phần đuôi của lệnh gọi draft_chapter lọt vào chính văn khi
// model đóng chuỗi content sai: `","mode":"write"` hoặc `",mode="write"`.
var draftModeResidue = regexp.MustCompile(`\s*\\?"?\s*,\s*\\?"?mode\\?"?\s*[:=]\s*\\?"?(write|append)\\?"?\s*\}?\s*$`)

// cutDraftModeResidue bỏ phần đuôi đó và trả về mode ghi trong nó.
func cutDraftModeResidue(text string) (string, string) {
	match := draftModeResidue.FindStringSubmatchIndex(text)
	if match == nil {
		return text, ""
	}
	return text[:match[0]], text[match[2]:match[3]]
}

// unescapeProse gỡ lớp escape JSON bị thừa mà model local đôi khi để lại trong văn:
// \" thay cho dấu nháy, \n thay cho xuống dòng. \" nằm bên trong một cặp nháy đang mở
// (nhân vật đọc hay gõ một đoạn mã) có thể là chủ ý nên giữ nguyên; \n chỉ gỡ khi cả
// đoạn không có lấy một lần xuống dòng thật.
func unescapeProse(text string) string {
	if strings.Contains(text, `\n`) && !strings.Contains(text, "\n") {
		text = strings.ReplaceAll(text, `\n`, "\n")
	}
	if !strings.Contains(text, `\"`) {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		before, _, found := strings.Cut(line, `\"`)
		if found && strings.Count(before, `"`)%2 == 0 {
			lines[i] = strings.ReplaceAll(line, `\"`, `"`)
		}
	}
	return strings.Join(lines, "\n")
}
