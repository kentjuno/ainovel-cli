package host

import (
	"strings"
	"sync"
	"testing"

	"github.com/voocel/agentcore"
	"github.com/voocel/agentcore/subagent"
	"github.com/voocel/ainovel-cli/internal/domain"
	"github.com/voocel/ainovel-cli/internal/flow"
	storepkg "github.com/voocel/ainovel-cli/internal/store"
)

// 首派和补齐缺项都要带用户原文；实测补齐任务没有原文时，规划师另编了一份大纲。
func TestEngine_ArchitectAlwaysReceivesOriginalRequirement(t *testing.T) {
	const brief = "Lâm Phong không phải Trọng Thủy.\nChương 8: bia khắc tên Lâm Phong."
	st := storepkg.NewStore(t.TempDir())
	if err := st.Init(); err != nil {
		t.Fatal(err)
	}
	if err := st.Progress.Init(0); err != nil {
		t.Fatal(err)
	}
	if err := st.RunMeta.SetStartPrompt(brief); err != nil {
		t.Fatal(err)
	}
	if err := st.RunMeta.SetPlanningTier(domain.PlanningTierLong); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var tasks []string
	architect := subagent.Config{
		Name: "architect_long", Description: "planner", SystemPrompt: "test", MaxTurns: 3,
		Model: &scriptedChatModel{fn: func(msgs []agentcore.Message) agentcore.Message {
			mu.Lock()
			defer mu.Unlock()
			tasks = append(tasks, msgs[len(msgs)-1].TextContent())
			return testTextMsg("xong")
		}},
	}
	arb := &scriptedChatModel{fn: func([]agentcore.Message) agentcore.Message {
		return testTextMsg(`{"action":"abort","dispatch":null,"reason":"dừng"}`)
	}}
	e, events, done := newTestEngine(t, st, subagent.NewRunner(architect), arb)
	if !e.start(&flow.Instruction{Agent: "architect_long", Task: "Quy hoạch truyện dài"}) {
		t.Fatal("engine start")
	}
	waitEngineDone(t, done)

	mu.Lock()
	defer mu.Unlock()
	if len(tasks) < 2 || !strings.Contains(tasks[1], "补齐基础设定") || !strings.Contains(tasks[1], "layered_outline") {
		t.Fatalf("tasks = %q", tasks)
	}
	for i, task := range tasks {
		if !strings.Contains(task, brief) || !strings.Contains(task, "以原文为准") {
			t.Errorf("第 %d 次派发缺少需求原文: %q", i+1, task)
		}
	}
	for _, ev := range *events {
		if strings.Contains(ev.Summary+ev.Detail, brief) {
			t.Errorf("原文不应进入界面事件: %+v", ev)
		}
	}
}

func TestEngine_WorkerTaskPriorityAndScope(t *testing.T) {
	st := storepkg.NewStore(t.TempDir())
	if err := st.Init(); err != nil {
		t.Fatal(err)
	}
	if err := st.Progress.Init(3); err != nil {
		t.Fatal(err)
	}
	e := &engine{store: st}
	arc := &flow.Instruction{Agent: "architect_long", Task: "扩弧"}
	if task, err := e.workerTask(arc); err != nil || task != "扩弧" {
		t.Fatalf("没有原始需求的旧书不应变化: %q %v", task, err)
	}
	if err := st.RunMeta.SetStartPrompt("kết cục buồn"); err != nil {
		t.Fatal(err)
	}
	if err := st.Progress.UpdatePhase(domain.PhaseWriting); err != nil {
		t.Fatal(err)
	}
	task, err := e.workerTask(arc)
	if err != nil || !strings.Contains(task, "kết cục buồn") || strings.Contains(task, "以原文为准") || !strings.Contains(task, "以它们为准") {
		t.Fatalf("写作期应让后来的设定优先: %q %v", task, err)
	}
	if task, err := e.workerTask(&flow.Instruction{Agent: "writer", Task: "写第 1 章"}); err != nil || task != "写第 1 章" {
		t.Fatalf("writer 任务不应变化: %q %v", task, err)
	}
}
