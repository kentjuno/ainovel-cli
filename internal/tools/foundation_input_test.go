package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/voocel/ainovel-cli/internal/domain"
	"github.com/voocel/ainovel-cli/internal/store"
)

func newFoundationTool(t *testing.T) (*SaveFoundationTool, *store.Store) {
	t.Helper()
	st := store.NewStore(t.TempDir())
	if err := st.Init(); err != nil {
		t.Fatal(err)
	}
	if err := st.Progress.Init(0); err != nil {
		t.Fatal(err)
	}
	return NewSaveFoundationTool(st), st
}

// gemma4:12b 实测：traits 写成一个字符串，报错后连续 7 次原样重发。
func TestSaveFoundationAcceptsStringTraits(t *testing.T) {
	tool, st := newFoundationTool(t)
	args := `{"type":"characters","scale":"long","content":[{"name":"Lâm Phong","aliases":"Kiếm khách","role":"Nhân vật chính","description":"a, b","arc":"c","traits":"Ít lời, cẩn trọng, trọng lời hứa","tier":"core"}]}`
	if _, err := tool.Execute(context.Background(), json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	got, err := st.Characters.Load()
	if err != nil || len(got) != 1 {
		t.Fatalf("characters = %+v err=%v", got, err)
	}
	want := domain.Character{Name: "Lâm Phong", Aliases: []string{"Kiếm khách"}, Role: "Nhân vật chính", Description: "a, b", Arc: "c",
		Traits: []string{"Ít lời", "cẩn trọng", "trọng lời hứa"}, Tier: "core"}
	if !reflect.DeepEqual(got[0], want) {
		t.Fatalf("character = %+v", got[0])
	}
}

func TestResolveFoundationInput(t *testing.T) {
	characters := `[{"name":"A","role":"x","traits":["b"]}]`
	layered := `[{"title":"T","arcs":[{"title":"c","goal":"g","estimated_chapters":8}]}]`
	for _, tc := range []struct{ name, typ, content, wantType, wantContent string }{
		{"漏传 type 的角色", "", characters, "characters", characters},
		{"漏传 type 的分层大纲", "", layered, "layered_outline", layered},
		{"漏传 type 的扁平大纲", "", `[{"title":"T","core_event":"e"}]`, "outline", ""},
		{"漏传 type 的世界规则", "", `[{"category":"c","rule":"r"}]`, "world_rules", ""},
		{"漏传 type 的指南针", "", `{"ending_direction":"vá"}`, "update_compass", ""},
		{"漏传 type 的前提", "", "# Tiền đề\n\nabc", "premise", ""},
		{"compass 别名", "compass", `{"ending_direction":"vá"}`, "update_compass", ""},
		{"内容多包一层", "characters", `{"characters":` + characters + `}`, "characters", characters},
		{"多包一层且漏 type", "", `{"layered_outline":` + layered + `}`, "layered_outline", layered},
		{"分层大纲标成 outline", "outline", layered, "layered_outline", layered},
		{"明确的 type 不改", "world_rules", characters, "world_rules", characters},
		{"追加卷不改", "append_volume", `{"title":"T","arcs":[]}`, "append_volume", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ, content, err := resolveFoundationInput(tc.typ, tc.content)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantContent == "" {
				tc.wantContent = tc.content
			}
			if typ != tc.wantType || content != tc.wantContent {
				t.Fatalf("got %q %s", typ, content)
			}
		})
	}
}

// 有歧义或会改变全书走向的调用必须报错，不能猜。
func TestResolveFoundationInputRefusesToGuess(t *testing.T) {
	for _, content := range []string{
		`{}`, `[]`, `"abc"`, `abc`, `{"title":"T","arcs":[]}`,
		`{"characters":[],"layered_outline":[]}`,
		`[{"name":"A","role":"x"},{"rule":"r"}]`,
	} {
		if typ, _, err := resolveFoundationInput("", content); err == nil || !strings.Contains(err.Error(), `"type":"characters"`) {
			t.Errorf("content %s: type=%q err=%v", content, typ, err)
		}
	}
}

func TestDecodeFoundationJSONExplainsWrongFieldType(t *testing.T) {
	var chars []domain.Character
	err := decodeFoundationJSON("characters", `[{"name":"A","arc":{"start":"x"}}]`, &chars)
	if err == nil || !strings.Contains(err.Error(), "arc 需要 字符串，收到的是 对象") || strings.Contains(err.Error(), "双引号未转义") {
		t.Fatalf("err = %v", err)
	}
}

func TestSplitStringListKeepsSentences(t *testing.T) {
	if got := splitStringList("Linh Nhi khóc, ta nhìn\n- Lông ngỗng hóa đá", false); !reflect.DeepEqual(got, []string{"Linh Nhi khóc, ta nhìn", "Lông ngỗng hóa đá"}) {
		t.Fatalf("scenes = %q", got)
	}
	if got := splitStringList(`["a, b","c"]`, true); !reflect.DeepEqual(got, []string{"a, b", "c"}) {
		t.Fatalf("json list = %q", got)
	}
}
