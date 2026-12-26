package revision

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/voocel/ainovel-cli/internal/domain"
	"github.com/voocel/ainovel-cli/internal/store"
)

func acceptForeshadowChapters(t *testing.T, st *store.Store, total int, updates map[int][]domain.ForeshadowUpdate) {
	t.Helper()
	for ch := 1; ch <= total; ch++ {
		acceptTestChapter(t, st, ch, fmt.Sprintf("正文%d", ch), domain.ChapterFacts{
			Title: fmt.Sprintf("第%d章", ch), Summary: "摘要", KeyEvents: []string{"事件"}, ForeshadowUpdates: updates[ch],
		})
	}
}

func foreshadowState(t *testing.T, st *store.Store, total int) (map[int][]domain.ForeshadowUpdate, []domain.ForeshadowEntry) {
	t.Helper()
	updates := make(map[int][]domain.ForeshadowUpdate)
	var records []domain.ChapterRecord
	for ch := 1; ch <= total; ch++ {
		record, err := st.ChapterRecords.Load(ch)
		if err != nil || record == nil {
			t.Fatalf("record %d = %+v, err = %v", ch, record, err)
		}
		records = append(records, *record)
		if len(record.Facts.ForeshadowUpdates) > 0 {
			updates[ch] = record.Facts.ForeshadowUpdates
		}
	}
	ledger, err := st.World.LoadForeshadowLedger()
	if err != nil {
		t.Fatal(err)
	}
	projected, err := NewProjector(st).build(records)
	if err != nil {
		t.Fatalf("升级后的记录无法重放: %v", err)
	}
	if id, ok := mismatchedKey(ledger, projected.foreshadow, func(e domain.ForeshadowEntry) string { return e.ID }); ok {
		t.Fatalf("伏笔 %q 的账本与重放结果不一致:\nledger    %+v\nprojected %+v", id, ledger, projected.foreshadow)
	}
	return updates, ledger
}

// 旧版放行占位 id：每条新伏笔都叫 "new"，账本只收下第一条。
func TestMigrateLegacyBaselineRenamesPlaceholderForeshadowIDs(t *testing.T) {
	st := newRevisionTestStore(t, 6)
	acceptForeshadowChapters(t, st, 6, map[int][]domain.ForeshadowUpdate{
		1: {{ID: "sword", Action: "plant", Description: "断剑"}},
		2: {{ID: "new", Action: "plant", Description: "玉佩"}},
		3: {{ID: "new", Action: "plant", Description: "黑衣人"}, {ID: "New", Action: "plant", Description: "密信"}},
		4: {{ID: "new", Action: "advance"}, {ID: "sword", Action: "advance"}},
		5: {{ID: "new", Action: "plant", Description: "黑衣人"}},
		6: {{ID: "new", Action: "resolve"}},
	})
	if err := st.World.SaveForeshadowLedger([]domain.ForeshadowEntry{
		{ID: "sword", Description: "断剑", PlantedAt: 1, Status: "advanced"},
		{ID: "new", Description: "玉佩", PlantedAt: 2, Status: "resolved", ResolvedAt: 6},
		{ID: "New", Description: "密信", PlantedAt: 3, Status: "planted"},
	}); err != nil {
		t.Fatal(err)
	}
	untouched, err := st.ChapterRecords.Load(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyBaseline(st); err != nil {
		t.Fatalf("占位 id 不应挡住升级: %v", err)
	}

	updates, ledger := foreshadowState(t, st, 6)
	// 第 3 章的「密信」先由账本取号，「黑衣人」随后取号。
	wantUpdates := map[int][]domain.ForeshadowUpdate{
		1: {{ID: "sword", Action: "plant", Description: "断剑"}},
		2: {{ID: "legacy-ch02-1", Action: "plant", Description: "玉佩"}},
		3: {{ID: "legacy-ch03-2", Action: "plant", Description: "黑衣人"}, {ID: "legacy-ch03-1", Action: "plant", Description: "密信"}},
		4: {{ID: "legacy-ch02-1", Action: "advance"}, {ID: "sword", Action: "advance"}},
		5: {{ID: "legacy-ch03-2", Action: "plant", Description: "黑衣人"}},
		6: {{ID: "legacy-ch02-1", Action: "resolve"}},
	}
	if !reflect.DeepEqual(updates, wantUpdates) {
		t.Fatalf("updates = %+v", updates)
	}
	if len(ledger) != 4 {
		t.Fatalf("ledger = %+v", ledger)
	}
	if after, err := st.ChapterRecords.Load(1); err != nil || !reflect.DeepEqual(after, untouched) {
		t.Fatalf("没有占位 id 的记录被改动: %+v err=%v", after, err)
	}

	if err := MigrateLegacyBaseline(st); err != nil {
		t.Fatal(err)
	}
	again, ledgerAgain := foreshadowState(t, st, 6)
	if !reflect.DeepEqual(again, updates) || !reflect.DeepEqual(ledgerAgain, ledger) {
		t.Fatalf("重复升级结果不同: %+v %+v", again, ledgerAgain)
	}
}

// 任意一次写入后崩溃，重跑都要得到与一次完成相同的结果。
func TestMigrateLegacyBaselinePlaceholderRenameSurvivesCrash(t *testing.T) {
	updates := map[int][]domain.ForeshadowUpdate{
		1: {{ID: "new", Action: "plant", Description: "玉佩"}, {ID: "tbd", Action: "plant", Description: "密信"}},
		2: {{ID: "new", Action: "plant", Description: "黑衣人"}},
		3: {{ID: "new", Action: "advance"}},
	}
	setup := func() *store.Store {
		st := newRevisionTestStore(t, 3)
		acceptForeshadowChapters(t, st, 3, updates)
		if err := st.World.SaveForeshadowLedger([]domain.ForeshadowEntry{
			{ID: "new", Description: "玉佩", PlantedAt: 1, Status: "advanced"},
			{ID: "tbd", Description: "密信", PlantedAt: 1, Status: "planted"},
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	done := setup()
	if err := MigrateLegacyBaseline(done); err != nil {
		t.Fatal(err)
	}
	wantUpdates, wantLedger := foreshadowState(t, done, 3)

	for mask := 1; mask < 8; mask++ {
		st := setup()
		for ch := 1; ch <= 3; ch++ {
			if mask&(1<<(ch-1)) == 0 {
				continue
			}
			record, err := done.ChapterRecords.Load(ch)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.ChapterRecords.Save(*record); err != nil {
				t.Fatal(err)
			}
		}
		if err := MigrateLegacyBaseline(st); err != nil {
			t.Fatalf("mask %b: %v", mask, err)
		}
		gotUpdates, gotLedger := foreshadowState(t, st, 3)
		if !reflect.DeepEqual(gotUpdates, wantUpdates) || !reflect.DeepEqual(gotLedger, wantLedger) {
			t.Fatalf("mask %b:\nupdates %+v\nledger  %+v", mask, gotUpdates, gotLedger)
		}
	}
}

func TestMigrateLegacyBaselinePlaceholderEdgeCases(t *testing.T) {
	t.Run("返工丢掉的占位埋设从账本补回", func(t *testing.T) {
		st := newRevisionTestStore(t, 3)
		acceptForeshadowChapters(t, st, 3, map[int][]domain.ForeshadowUpdate{
			2: {{ID: "new", Action: "plant", Description: "黑衣人"}},
			3: {{ID: "new", Action: "advance"}},
		})
		if err := st.World.SaveForeshadowLedger([]domain.ForeshadowEntry{{ID: "new", Description: "玉佩", PlantedAt: 1, Status: "advanced"}}); err != nil {
			t.Fatal(err)
		}
		if err := MigrateLegacyBaseline(st); err != nil {
			t.Fatal(err)
		}
		updates, _ := foreshadowState(t, st, 3)
		if len(updates[1]) != 1 || updates[1][0].Description != "玉佩" || updates[3][0].ID != updates[1][0].ID {
			t.Fatalf("updates = %+v", updates)
		}
	})
	t.Run("没有埋设的占位操作被忽略", func(t *testing.T) {
		st := newRevisionTestStore(t, 1)
		acceptForeshadowChapters(t, st, 1, map[int][]domain.ForeshadowUpdate{1: {{ID: "new", Action: "advance"}}})
		if err := MigrateLegacyBaseline(st); err != nil {
			t.Fatal(err)
		}
		if updates, ledger := foreshadowState(t, st, 1); len(updates) != 0 || len(ledger) != 0 {
			t.Fatalf("updates = %+v ledger = %+v", updates, ledger)
		}
	})
	t.Run("缺少章节记录时由改名后的账本生成", func(t *testing.T) {
		st := newRevisionTestStore(t, 2)
		legacy := domain.ChapterFacts{Title: "第1章", Summary: "摘要", KeyEvents: []string{"事件"},
			ForeshadowUpdates: []domain.ForeshadowUpdate{{ID: "new", Action: "plant", Description: "玉佩"}}}
		saveLegacyChapter(t, st, 1, "正文1", "正文1", legacy)
		acceptTestChapter(t, st, 2, "正文2", domain.ChapterFacts{Title: "第2章", Summary: "摘要", KeyEvents: []string{"事件"},
			ForeshadowUpdates: []domain.ForeshadowUpdate{{ID: "new", Action: "plant", Description: "黑衣人"}}})
		if err := MigrateLegacyBaseline(st); err != nil {
			t.Fatal(err)
		}
		updates, ledger := foreshadowState(t, st, 2)
		if len(ledger) != 2 || updates[1][0].ID != "legacy-ch01-1" || updates[2][0].ID != "legacy-ch02-1" {
			t.Fatalf("updates = %+v ledger = %+v", updates, ledger)
		}
	})
}
