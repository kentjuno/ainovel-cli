package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/voocel/ainovel-cli/internal/domain"
	"github.com/voocel/ainovel-cli/internal/errs"
	"github.com/voocel/ainovel-cli/internal/rules"
	"github.com/voocel/ainovel-cli/internal/store"
)

// Bản cuối của truyện tiếng Việt không được dính nhãn "第 N 章", và số chương theo số thật.
func TestCommitChapterVietnameseHeading(t *testing.T) {
	s := store.NewStore(t.TempDir())
	s.SetLanguage("vi")
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	if err := s.Progress.Init(5); err != nil {
		t.Fatal(err)
	}
	if err := s.Progress.UpdatePhase(domain.PhaseWriting); err != nil {
		t.Fatal(err)
	}
	if err := s.Drafts.SaveDraft(1, "**Chương 20: Đêm Trắng**\n\nĐêm ấy cả thôn đều thức."); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{
		"chapter": 1, "title": "Chương 20: Đêm Trắng", "summary": "Đêm trắng",
		"characters": []string{"Lâm"}, "key_events": []string{"Thức trắng"},
	})
	if _, err := newTestCommitChapterTool(s).Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	final, err := s.Drafts.LoadChapterText(1)
	if err != nil {
		t.Fatal(err)
	}
	if want := "# Chương 1: Đêm Trắng\n\nĐêm ấy cả thôn đều thức."; final != want {
		t.Fatalf("final = %q, want %q", final, want)
	}
	if body := domain.ChapterBody(final, "Chương 20: Đêm Trắng"); body != "Đêm ấy cả thôn đều thức." {
		t.Fatalf("ChapterBody không gỡ được tiêu đề tiếng Việt: %q", body)
	}
}

// Trần 8 chương mỗi cung phải còn hiệu lực trên công cụ khai triển cung mới của upstream.
func TestExpandNextArcRejectsOversizedArc(t *testing.T) {
	chapters := make([]map[string]any, 9)
	for i := range chapters {
		chapters[i] = map[string]any{"title": "t", "core_event": "e", "hook": "h", "scenes": []string{}}
	}
	args, _ := json.Marshal(map[string]any{"title": "Cung", "goal": "Mục tiêu", "chapters": chapters})
	_, err := NewExpandNextArcTool(store.NewStore(t.TempDir())).Execute(context.Background(), args)
	if !errors.Is(err, errs.ErrToolArgs) || !strings.Contains(err.Error(), "上限 8 章") {
		t.Fatalf("cung 9 chương phải bị chặn, got %v", err)
	}
}

// Editor phải thấy vi phạm "chép chương trước" qua novel_context, vốn nay tính tại chỗ.
func TestRuleViolationsIncludeCopiedPreviousChapter(t *testing.T) {
	s := store.NewStore(t.TempDir())
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, w := range strings.Fields("sương núi trăng gió lửa kiếm đao thôn suối rừng mây tuyết") {
		b.WriteString("Lâm An bước qua " + w + " rồi dừng lại lắng nghe tiếng " + w + " vọng về từ phía bên kia thung lũng vắng.\n\n")
	}
	text := b.String()
	if err := s.Drafts.SaveFinalChapter(1, text); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChapterRecords.Accept(2, domain.ChapterOriginGenerated, text, domain.ChapterFacts{Title: "Hai", Summary: "x"}, domain.StyleDelta{}); err != nil {
		t.Fatal(err)
	}
	snap := rules.BuildSnapshot([]rules.Candidate{rules.SystemDefaults()})
	result := map[string]any{}
	(&ContextTool{store: s}).buildRuleViolations(result, 2, &snap, &contextReads{})
	got, _ := json.Marshal(result["rule_violations"])
	if !strings.Contains(string(got), "copied_previous_chapter") {
		t.Fatalf("thiếu copied_previous_chapter: %s", got)
	}
}
