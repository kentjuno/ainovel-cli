package tools

import (
	"fmt"
	"slices"
	"strings"

	"github.com/voocel/ainovel-cli/internal/domain"
	"github.com/voocel/ainovel-cli/internal/errs"
)

// save_foundation 按整份工件覆盖。小模型按审查意见修正时却常常只传改动的那一项：
// 实测 gemma4 为补一个角色提交了单元素数组，12 个角色只剩 1 个，工具还回报保存成功；
// 随后只传第 2-5 卷，第 1 卷的详细章节也没了，规划因此重来。
//
// 条目数不到原有一半时视为局部提交，并入已有内容并在结果里说明；确实要删减时传
// replace=true。

func isPartialSubmission(submitted, existing int) bool {
	return submitted > 0 && submitted*2 < existing
}

// mergeByKey 用同 key 的新条目替换旧条目，其余旧条目保持原位，新 key 追加在后。
func mergeByKey[T any](existing, submitted []T, key func(T) string) []T {
	merged := slices.Clone(existing)
	for _, item := range submitted {
		i := slices.IndexFunc(merged, func(old T) bool { return key(old) == key(item) })
		if i < 0 {
			merged = append(merged, item)
		} else {
			merged[i] = item
		}
	}
	return merged
}

func foundationKey(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

func characterKey(c domain.Character) string { return foundationKey(c.Name) }
func worldRuleKey(r domain.WorldRule) string { return foundationKey(r.Rule) }

// mergePartialVolumes 处理缺了开头几卷的分层大纲：序号从 2 或更后开始、严格递增，
// 且前面的卷已经落盘，说明模型只传了要改的卷。序号在落盘时会按位置重排，直接保存
// 等于把第 2 卷变成第 1 卷。其他情况原样返回。
func mergePartialVolumes(existing, submitted []domain.VolumeOutline) ([]domain.VolumeOutline, bool) {
	if len(submitted) == 0 || submitted[0].Index < 2 || submitted[0].Index > len(existing)+1 {
		return submitted, false
	}
	for i := 1; i < len(submitted); i++ {
		if submitted[i].Index != submitted[i-1].Index+1 {
			return submitted, false
		}
	}
	first := submitted[0].Index - 1
	merged := append(slices.Clone(existing[:first]), submitted...)
	if after := first + len(submitted); after < len(existing) {
		merged = append(merged, existing[after:]...)
	}
	return merged, true
}

// requireOpeningChapters 拒绝没有任何详细章节的分层大纲。照存只会让 remaining 一直
// 剩 outline，而结果写着保存成功，模型看不出缺什么，只能原样重发。
func requireOpeningChapters(volumes []domain.VolumeOutline) error {
	if len(domain.FlattenOutline(volumes)) > 0 {
		return nil
	}
	return fmt.Errorf("分层大纲没有任何详细章节，未保存。请提交从第 1 卷开始的完整大纲，且第 1 卷第 1 弧必须带 chapters 数组（每章含 title、core_event、hook、scenes），其余弧可只写 estimated_chapters: %w", errs.ErrToolArgs)
}
