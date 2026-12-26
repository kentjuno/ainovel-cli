package revision

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/voocel/ainovel-cli/internal/chapterfacts"
	"github.com/voocel/ainovel-cli/internal/domain"
)

const recoveredForeshadowPrefix = "legacy-ch"

// renamePlaceholderForeshadow 给旧版放行的占位 id（"new"、"tbd" 等）换上唯一 id。
// 旧版不校验占位 id，模型常把每条新伏笔都写成 "new"：账本只收下第一条，其余被静默
// 丢弃，但各章记录里仍有完整描述。因此逐条改名，而不是合并成同一个 id：
//   - 每条 plant 按种植章得到 legacy-chNN-M；描述相同视为同一条伏笔的重复埋设。
//   - advance/resolve 指向账本里的那一条，因为旧版引擎和模型能看到的只有它；账本
//     没有时指向该占位 id 在记录里的第一条埋设。找不到任何埋设的操作无从还原，丢弃。
//   - 被旧版丢掉的伏笔补进账本，使账本与章节记录重放的结果一致。
//
// records 必须按章节升序，原地修改；返回改动过的章节、新账本以及账本是否变化。
// 已改名的条目按描述认回原 id，所以中途崩溃后重跑结果不变。
func renamePlaceholderForeshadow(records []domain.ChapterRecord, ledger []domain.ForeshadowEntry) (map[int]bool, []domain.ForeshadowEntry, bool) {
	r := foreshadowRenamer{used: make(map[string]bool), byDescription: make(map[string]string)}
	for _, entry := range ledger {
		r.observe(entry.ID, entry.Description)
	}
	for _, record := range records {
		for _, update := range record.Facts.ForeshadowUpdates {
			if update.Action == "plant" {
				r.observe(update.ID, update.Description)
			}
		}
	}

	type target struct {
		id        string
		plantedAt int
	}
	ledger = append([]domain.ForeshadowEntry(nil), ledger...)
	inLedger := make(map[string]int, len(ledger))
	targets := make(map[string][]target)
	ledgerChanged := false
	for i, entry := range ledger {
		if chapterfacts.IsPlaceholderForeshadowID(entry.ID) {
			ledger[i].ID = r.assign(entry.PlantedAt, entry.Description)
			targets[entry.ID] = append(targets[entry.ID], target{ledger[i].ID, entry.PlantedAt})
			ledgerChanged = true
		}
		inLedger[ledger[i].ID] = i
	}
	original := len(ledger)

	changed := make(map[int]bool)
	firstPlant := make(map[string]string)
	for i := range records {
		chapter := records[i].Chapter
		updates := make([]domain.ForeshadowUpdate, 0, len(records[i].Facts.ForeshadowUpdates))
		for _, update := range records[i].Facts.ForeshadowUpdates {
			if raw := update.ID; chapterfacts.IsPlaceholderForeshadowID(raw) {
				changed[chapter] = true
				if update.Action == "plant" {
					update.ID = r.assign(chapter, update.Description)
					if firstPlant[raw] == "" {
						firstPlant[raw] = update.ID
					}
				} else {
					update.ID = firstPlant[raw]
					for _, candidate := range targets[raw] {
						if candidate.plantedAt <= chapter {
							update.ID = candidate.id
						}
					}
				}
				if update.ID == "" {
					slog.Warn("占位伏笔 id 找不到对应的埋设，已忽略该操作", "module", "migration", "chapter", chapter, "id", raw, "action", update.Action)
					continue
				}
			}
			updates = append(updates, update)

			// 上次升级中途崩溃时，记录可能已改名而账本还没写，所以按新 id 补账，
			// 不限于本次改名的操作。账本原有条目的状态已由旧版写好，不再推演。
			if !strings.HasPrefix(update.ID, recoveredForeshadowPrefix) {
				continue
			}
			at, ok := inLedger[update.ID]
			switch {
			case !ok && update.Action == "plant":
				inLedger[update.ID] = len(ledger)
				ledger = append(ledger, domain.ForeshadowEntry{
					ID: update.ID, Description: update.Description, PlantedAt: chapter, Status: "planted",
				})
				ledgerChanged = true
			case ok && at >= original && update.Action == "advance":
				ledger[at].Status = "advanced"
			case ok && at >= original && update.Action == "resolve":
				ledger[at].Status, ledger[at].ResolvedAt = "resolved", chapter
			}
		}
		if changed[chapter] {
			records[i].Facts.ForeshadowUpdates = updates
		}
	}
	if len(changed) > 0 || ledgerChanged {
		slog.Warn("已为旧版占位伏笔 id 改名", "module", "migration", "chapters", len(changed), "recovered", len(ledger)-original)
	}
	return changed, ledger, ledgerChanged
}

type foreshadowRenamer struct {
	used          map[string]bool
	byDescription map[string]string
}

func (r *foreshadowRenamer) observe(id, description string) {
	r.used[id] = true
	if key := strings.TrimSpace(description); key != "" && strings.HasPrefix(id, recoveredForeshadowPrefix) {
		r.byDescription[key] = id
	}
}

func (r *foreshadowRenamer) assign(chapter int, description string) string {
	key := strings.TrimSpace(description)
	if id := r.byDescription[key]; key != "" && id != "" {
		return id
	}
	for n := 1; ; n++ {
		id := fmt.Sprintf("%s%02d-%d", recoveredForeshadowPrefix, chapter, n)
		if !r.used[id] {
			r.observe(id, description)
			return id
		}
	}
}
