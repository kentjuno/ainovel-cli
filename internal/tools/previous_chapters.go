package tools

import (
	"strings"

	"github.com/voocel/ainovel-cli/internal/store"
)

// previousChapters 读取紧邻的前几章终稿，供"新章是否照抄上一章"比对。
// 单章读失败或为空一律跳过：这是补充度量，不能让它拖垮提交或上下文读取。
func previousChapters(st *store.Store, chapter int) []string {
	const lookback = 2
	var out []string
	for ch := chapter - 1; ch >= 1 && ch >= chapter-lookback; ch-- {
		text, err := st.Drafts.LoadChapterText(ch)
		if err != nil || strings.TrimSpace(text) == "" {
			continue
		}
		out = append(out, text)
	}
	return out
}
