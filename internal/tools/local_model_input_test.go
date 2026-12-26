package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/voocel/ainovel-cli/internal/domain"
	"github.com/voocel/ainovel-cli/internal/store"
)

func newChapterInputStore(t *testing.T) *store.Store {
	t.Helper()
	s := store.NewStore(t.TempDir())
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	if err := s.Progress.Init(2); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []domain.Phase{domain.PhasePremise, domain.PhaseOutline, domain.PhaseWriting} {
		if err := s.Progress.UpdatePhase(phase); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Outline.SaveOutline([]domain.OutlineEntry{
		{Chapter: 1, Title: "Rừng có tiếng ong", CoreEvent: "Gặp Độc Phong"},
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func execTool(t *testing.T, tool interface {
	Execute(context.Context, json.RawMessage) (json.RawMessage, error)
}, args map[string]any) (json.RawMessage, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.Execute(context.Background(), raw)
}

func TestDraftChapterWithoutMode(t *testing.T) {
	s := newChapterInputStore(t)
	tool := NewDraftChapterTool(s)
	if required, _ := tool.Schema()["required"].([]string); strings.Contains(strings.Join(required, ","), "mode") {
		t.Fatalf("mode vẫn bắt buộc: %v", required)
	}
	long := strings.Repeat("Rừng già im lặng. ", 40)
	if _, err := execTool(t, tool, map[string]any{"chapter": 1, "content": long}); err != nil {
		t.Fatal(err)
	}
	if _, err := execTool(t, tool, map[string]any{"chapter": 1, "content": "Phần viết tiếp."}); err == nil {
		t.Fatal("ghi đè bản nháp dài bằng đoạn ngắn phải bị chặn khi thiếu mode")
	}
	if got, _ := s.Drafts.LoadDraft(1); got != long {
		t.Fatalf("bản nháp bị thay đổi: %q", got)
	}
	if _, err := execTool(t, tool, map[string]any{"chapter": 1, "content": "Ngắn.", "mode": "write"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Drafts.LoadDraft(1); got != "Ngắn." {
		t.Fatalf("draft=%q", got)
	}
}

func TestDraftChapterRemovesLeftoverEscapes(t *testing.T) {
	s := newChapterInputStore(t)
	if _, err := execTool(t, NewDraftChapterTool(s), map[string]any{
		"chapter": 1, "mode": "write", "content": "\\\"Đi thẳng,\\\" ta đáp.\n\nHắn gật đầu.",
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Drafts.LoadDraft(1); got != "\"Đi thẳng,\" ta đáp.\n\nHắn gật đầu." {
		t.Fatalf("draft=%q", got)
	}
}

func TestUnescapeProseKeepsDeliberateBackslashes(t *testing.T) {
	for _, text := range []string{
		`Hắn gõ "echo \"xin chào\"" rồi dừng.`,
		"Dòng một\nđường dẫn C:\\new",
		"Không có gì.",
	} {
		if got := unescapeProse(text); got != text {
			t.Errorf("%q -> %q", text, got)
		}
	}
	if got := unescapeProse(`Một.\n\nHai.`); got != "Một.\n\nHai." {
		t.Errorf("got %q", got)
	}
}

func TestPlanChapterFillsTitleAndGoalFromOutline(t *testing.T) {
	s := newChapterInputStore(t)
	tool := NewPlanChapterTool(s)
	if _, err := execTool(t, tool, map[string]any{"chapter": 1, "conflict": "c", "hook": "h"}); err != nil {
		t.Fatal(err)
	}
	plan, err := s.Drafts.LoadChapterPlan(1)
	if err != nil || plan == nil || plan.Title != "Rừng có tiếng ong" || plan.Goal != "Gặp Độc Phong" {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	if _, err := execTool(t, tool, map[string]any{"chapter": 2, "conflict": "c", "hook": "h"}); err == nil {
		t.Fatal("không có đại cương thì vẫn phải báo thiếu title/goal")
	}
}

func TestChapterContextCarriesOriginalRequirement(t *testing.T) {
	s := newChapterInputStore(t)
	const brief = "Độc Phong là ong độc khổng lồ, không phải người."
	if err := s.RunMeta.SetStartPrompt(brief); err != nil {
		t.Fatal(err)
	}
	raw, err := execTool(t, NewContextTool(s, References{}, "default", NewStyleStatsIndex(s)), map[string]any{"chapter": 1})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Working struct {
			Requirement struct {
				Text string `json:"text"`
			} `json:"user_requirement"`
		} `json:"working_memory"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.Working.Requirement.Text != brief {
		t.Fatalf("requirement=%+v err=%v", got, err)
	}
	clipped := clipUserRequirement("ĐẦU" + strings.Repeat("x", 2*maxUserRequirementRunes) + "CUỐI")
	if !strings.HasPrefix(clipped, "ĐẦU") || !strings.HasSuffix(clipped, "CUỐI") || len([]rune(clipped)) > maxUserRequirementRunes+100 {
		t.Fatalf("clip sai, dài %d", len([]rune(clipped)))
	}
}

func TestDraftChapterDropsLeakedModeArgument(t *testing.T) {
	const prose = "Tuyết vẫn rơi.\n\n\"Đi thôi,\" hắn nói."
	for _, tail := range []string{`","mode":"write"`, "\n\n\",mode=\"write\"", `", "mode": "write"}`} {
		s := newChapterInputStore(t)
		if _, err := execTool(t, NewDraftChapterTool(s), map[string]any{"chapter": 1, "content": prose + tail}); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Drafts.LoadDraft(1); got != prose {
			t.Errorf("tail %q: draft=%q", tail, got)
		}
	}
	if text, mode := cutDraftModeResidue("Hắn hỏi: mode, write là gì?"); mode != "" || text != "Hắn hỏi: mode, write là gì?" {
		t.Errorf("text=%q mode=%q", text, mode)
	}
}

func TestUnescapeProseHandlesMixedQuotes(t *testing.T) {
	got := unescapeProse(`"Cổ xưa," nàng nói khẽ. \"Không ai giữ được.\"`)
	if want := `"Cổ xưa," nàng nói khẽ. "Không ai giữ được."`; got != want {
		t.Errorf("got %q", got)
	}
}

// Tái hiện lần chạy gemma4: sửa một nhân vật thì mất mười một người còn lại, gửi lại
// tập 2 thì mất chương chi tiết của tập 1.
func TestSaveFoundationMergesPartialSubmission(t *testing.T) {
	s := store.NewStore(t.TempDir())
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	tool := NewSaveFoundationTool(s)
	save := func(args map[string]any) string {
		t.Helper()
		args["scale"] = "long"
		out, err := execTool(t, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		return string(raw)
	}
	character := func(name, role string) map[string]any {
		return map[string]any{"name": name, "role": role, "description": "d", "arc": "a", "traits": []string{"t"}}
	}
	save(map[string]any{"type": "characters", "content": []any{character("A", "cũ"), character("B", "b"), character("C", "c"), character("D", "d"), character("E", "e")}})
	save(map[string]any{"type": "characters", "content": []any{character("a", "mới"), character("F", "f")}})
	got, err := s.Characters.Load()
	if err != nil || len(got) != 6 || got[0].Role != "mới" {
		t.Fatalf("characters=%+v err=%v", got, err)
	}
	save(map[string]any{"type": "characters", "replace": true, "content": []any{character("A", "a")}})
	if got, _ := s.Characters.Load(); len(got) != 1 {
		t.Fatalf("replace=true phải thay toàn bộ, còn %d", len(got))
	}

	rule := func(text, boundary string) map[string]any {
		return map[string]any{"category": "c", "rule": text, "boundary": boundary}
	}
	save(map[string]any{"type": "world_rules", "content": []any{rule("r1", ""), rule("r2", ""), rule("r3", "")}})
	save(map[string]any{"type": "world_rules", "content": []any{rule("r2", "giới hạn")}})
	if rules, _ := s.World.LoadWorldRules(); len(rules) != 3 || rules[1].Boundary != "giới hạn" {
		t.Fatalf("rules=%+v", rules)
	}

	skeleton := func(index int, title string) map[string]any {
		return map[string]any{"index": index, "title": title, "theme": "t", "arcs": []any{map[string]any{"index": 1, "title": "a", "goal": "g", "estimated_chapters": 8}}}
	}
	opening := map[string]any{"index": 1, "title": "Tập 1", "theme": "t", "arcs": []any{map[string]any{"index": 1, "title": "a", "goal": "g",
		"chapters": []any{map[string]any{"title": "Mở", "core_event": "e", "hook": "h", "scenes": []string{"s"}}}}}}
	if _, err := execTool(t, tool, map[string]any{"type": "layered_outline", "scale": "long", "content": []any{skeleton(1, "Tập 1")}}); err == nil || !strings.Contains(err.Error(), "chapters") {
		t.Fatalf("dàn ý không có chương chi tiết phải bị từ chối kèm cách sửa, err=%v", err)
	}
	save(map[string]any{"type": "layered_outline", "content": []any{opening, skeleton(2, "Tập 2"), skeleton(3, "Tập 3")}})
	save(map[string]any{"type": "layered_outline", "content": []any{skeleton(2, "Tập 2 sửa")}})
	volumes, _ := s.Outline.LoadLayeredOutline()
	if len(volumes) != 3 || volumes[1].Title != "Tập 2 sửa" || len(volumes[0].Arcs[0].Chapters) != 1 {
		t.Fatalf("volumes=%+v", volumes)
	}
}
