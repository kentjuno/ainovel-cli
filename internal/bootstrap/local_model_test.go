package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/voocel/agentcore"
)

const malformedToolCallBody = `{"error":{"message":"invalid arguments in call to tool \"novel_context\": invalid character 'c' looking for beginning of object key string\nrepair failed to produce valid JSON arguments","type":"api_error"}}`

var localTestTools = []agentcore.ToolSpec{{
	Name: "draft_chapter", Description: "test",
	Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
}}

type localReply struct {
	status int
	body   string
}

func sse(finish string, deltas ...string) localReply {
	var sb strings.Builder
	for _, delta := range deltas {
		fmt.Fprintf(&sb, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":%s}]}\n\n", delta)
	}
	fmt.Fprintf(&sb, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", finish)
	return localReply{status: http.StatusOK, body: sb.String()}
}

func toolDelta(index int, id, args string) string {
	raw, _ := json.Marshal(args)
	return fmt.Sprintf(`{"tool_calls":[{"index":%d,"id":%q,"type":"function","function":{"name":"draft_chapter","arguments":%s}}]}`, index, id, raw)
}

// newScriptedLocalModel trả lần lượt các reply; hết kịch bản thì lặp reply cuối.
func newScriptedLocalModel(t *testing.T, replies ...localReply) (agentcore.ChatModel, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		reply := replies[min(len(bodies), len(replies)-1)]
		bodies = append(bodies, body)
		mu.Unlock()
		if reply.status == http.StatusOK {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(reply.status)
		_, _ = io.WriteString(w, reply.body)
	}))
	t.Cleanup(srv.Close)
	model, err := createModelFromConfig("ollama", "gemma4", ProviderConfig{BaseURL: srv.URL}, 1024, map[string]agentcore.ChatModel{})
	if err != nil {
		t.Fatal(err)
	}
	return model, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return bodies
	}
}

func runLocalStream(t *testing.T, model agentcore.ChatModel, messages []agentcore.Message, opts ...agentcore.CallOption) (last agentcore.StreamEvent, completed int) {
	t.Helper()
	stream, err := model.GenerateStream(context.Background(), messages, localTestTools, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for ev := range stream {
		if ev.CompletedToolCall != nil {
			completed++
		}
		last = ev
	}
	return last, completed
}

func requestMessages(body map[string]any) []any {
	messages, _ := body["messages"].([]any)
	return messages
}

func TestLocalModelChangesRequestAfterMalformedToolCall(t *testing.T) {
	model, bodies := newScriptedLocalModel(t,
		localReply{http.StatusInternalServerError, malformedToolCallBody},
		sse("tool_calls", toolDelta(0, "call_1", `{"chapter":1}`)))
	history := []agentcore.Message{agentcore.UserMsg("viết chương 1")}

	last, completed := runLocalStream(t, model, history, agentcore.WithThinking(agentcore.ThinkingOff))
	if last.Type != agentcore.StreamEventDone || completed != 1 {
		t.Fatalf("last=%+v completed=%d", last, completed)
	}
	sent := bodies()
	if len(sent) != 2 {
		t.Fatalf("requests=%d, want 2", len(sent))
	}
	if sent[0]["reasoning_effort"] != "none" || sent[1]["reasoning_effort"] != "low" {
		t.Fatalf("reasoning_effort = %v, %v", sent[0]["reasoning_effort"], sent[1]["reasoning_effort"])
	}
	if len(requestMessages(sent[1])) != 2 || len(history) != 1 {
		t.Fatalf("lời nhắc phải nằm trong request gửi lại và không lọt vào lịch sử")
	}
}

func TestLocalModelGivesUpOnRepeatedMalformedToolCall(t *testing.T) {
	model, bodies := newScriptedLocalModel(t, localReply{http.StatusInternalServerError, malformedToolCallBody})
	last, _ := runLocalStream(t, model, []agentcore.Message{agentcore.UserMsg("x")})
	if !isMalformedToolCallError(last.Err) {
		t.Fatalf("last=%+v", last)
	}
	if n := len(bodies()); n != 1+maxQuickToolCallNudges {
		t.Fatalf("requests=%d", n)
	}
}

// Model không hỗ trợ suy luận từ chối request đã nâng mức: phải giữ lỗi gốc, vì lỗi
// 400 sẽ làm agentcore bỏ cuộc thay vì thử lại.
func TestLocalModelKeepsOriginalErrorWhenAdjustedRequestIsRejected(t *testing.T) {
	model, _ := newScriptedLocalModel(t,
		localReply{http.StatusInternalServerError, malformedToolCallBody},
		localReply{http.StatusBadRequest, `{"error":{"message":"model does not support thinking"}}`})
	last, _ := runLocalStream(t, model, []agentcore.Message{agentcore.UserMsg("x")}, agentcore.WithThinking(agentcore.ThinkingOff))
	if !isMalformedToolCallError(last.Err) {
		t.Fatalf("last=%+v", last)
	}
}

func TestLocalModelLeavesOtherErrorsAlone(t *testing.T) {
	model, bodies := newScriptedLocalModel(t, localReply{http.StatusInternalServerError, `{"error":{"message":"out of memory"}}`})
	stream, err := model.GenerateStream(context.Background(), []agentcore.Message{agentcore.UserMsg("x")}, localTestTools)
	if err == nil {
		for ev := range stream {
			err = ev.Err
		}
	}
	if err == nil || len(bodies()) != 1 {
		t.Fatalf("err=%v requests=%d", err, len(bodies()))
	}
}

func TestLocalModelAsksAgainWhenOnlyThinking(t *testing.T) {
	model, bodies := newScriptedLocalModel(t,
		sse("stop", `{"reasoning":"Tôi sẽ gọi novel_context."}`),
		sse("tool_calls", toolDelta(0, "call_1", `{"chapter":8}`)))
	last, completed := runLocalStream(t, model, []agentcore.Message{agentcore.UserMsg("viết chương 8")})
	if completed != 1 || len(last.Message.ToolCalls()) != 1 || len(bodies()) != 2 {
		t.Fatalf("last=%+v completed=%d requests=%d", last, completed, len(bodies()))
	}
}

func TestLocalModelDropsToolCallCutByOutputLimit(t *testing.T) {
	model, bodies := newScriptedLocalModel(t, sse("length",
		toolDelta(0, "call_1", `{"chapter":3}`),
		toolDelta(1, "call_2", `{"chapter":4,"content":"văn dở dang"}`)))
	last, completed := runLocalStream(t, model, []agentcore.Message{agentcore.UserMsg("x")})
	calls := last.Message.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "call_1" || completed != 1 {
		t.Fatalf("calls=%+v completed=%d", calls, completed)
	}
	if !strings.Contains(last.Message.TextContent(), "chưa được thực thi") || len(bodies()) != 1 {
		t.Fatalf("text=%q requests=%d", last.Message.TextContent(), len(bodies()))
	}
}

// Ollama trả 400 "invalid message content type: <nil>" khi lịch sử có lượt trả lời bị
// cắt mà chỉ còn phần suy nghĩ.
func TestLocalModelNeverSendsAssistantTurnWithoutContent(t *testing.T) {
	model, bodies := newScriptedLocalModel(t, sse("stop", `{"content":"ok"}`))
	history := []agentcore.Message{
		agentcore.UserMsg("viết tiếp"),
		{Role: agentcore.RoleAssistant, StopReason: agentcore.StopReasonLength,
			Content: []agentcore.ContentBlock{agentcore.ThinkingBlock("đang nghĩ")}},
		agentcore.UserMsg("Output token limit hit."),
	}
	runLocalStream(t, model, history)
	sent := requestMessages(bodies()[0])
	if len(sent) != 3 {
		t.Fatalf("messages=%v", sent)
	}
	for _, raw := range sent {
		if message := raw.(map[string]any); message["content"] == nil {
			t.Fatalf("message thiếu content: %v", message)
		}
	}
	if len(history[1].Content) != 1 {
		t.Fatal("không được sửa lịch sử dùng chung")
	}
}

// Chạy qua vòng lặp thật của agentcore: lệnh gọi bị cắt không được thực thi, model được
// nhắc viết ngắn lại, và lịch sử gửi lên vẫn hợp lệ.
func TestLocalModelRecoversFromTruncatedDraftInAgentLoop(t *testing.T) {
	model, bodies := newScriptedLocalModel(t,
		sse("length", `{"reasoning":"viết cả chương"}`, toolDelta(0, "call_1", `{"content":"lặp lặp lặp"}`)),
		sse("tool_calls", toolDelta(0, "call_2", `{"content":"gọn"}`)),
		sse("stop", `{"content":"xong"}`))
	var executed []string
	tool := agentcore.NewFuncTool("draft_chapter", "test", map[string]any{"type": "object", "properties": map[string]any{}},
		func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
			executed = append(executed, string(args))
			return json.RawMessage(`"ok"`), nil
		})
	for ev := range agentcore.AgentLoop(context.Background(), []agentcore.AgentMessage{agentcore.UserMsg("viết")},
		agentcore.AgentContext{Tools: []agentcore.Tool{tool}}, agentcore.LoopConfig{Model: model, MaxTurns: 5}) {
		if ev.Type == agentcore.EventError {
			t.Fatal(ev.Err)
		}
	}
	if len(executed) != 1 || !strings.Contains(executed[0], "gọn") {
		t.Fatalf("executed=%v", executed)
	}
	for i, body := range bodies() {
		for _, raw := range requestMessages(body) {
			message := raw.(map[string]any)
			if message["content"] == nil && message["tool_calls"] == nil {
				t.Fatalf("request %d có message rỗng: %v", i, message)
			}
		}
	}
}

// Ollama đã gửi phần suy nghĩ rồi mới báo không đọc được lệnh gọi: lỗi nằm giữa stream
// với HTTP 200, phải được nhận ra chứ không coi là model chỉ suy nghĩ rồi dừng.
func TestLocalModelReadsErrorSentInsideStream(t *testing.T) {
	for _, tail := range []string{"", "data: [DONE]\n\n"} {
		broken := localReply{http.StatusOK, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"Gọi novel_context.\"}}]}\n\n" +
			"data: " + malformedToolCallBody + "\n\n" + tail}
		model, bodies := newScriptedLocalModel(t, broken, sse("tool_calls", toolDelta(0, "call_1", `{"chapter":8}`)))
		last, completed := runLocalStream(t, model, []agentcore.Message{agentcore.UserMsg("viết chương 8")})
		if completed != 1 || last.Type != agentcore.StreamEventDone {
			t.Fatalf("last=%+v completed=%d", last, completed)
		}
		sent := requestMessages(bodies()[1])
		nudge, _ := sent[len(sent)-1].(map[string]any)["content"].(string)
		if !strings.Contains(nudge, "invalid character 'c'") {
			t.Fatalf("lời nhắc phải kèm lý do thật của máy chủ, nhận %q", nudge)
		}
	}
}

func TestLocalModelStopsRunawayThinking(t *testing.T) {
	var deltas []string
	for range 50 {
		deltas = append(deltas, `{"reasoning":"I have the context.<|channel>"}`, `{"reasoning":"thought\\n"}`)
	}
	model, bodies := newScriptedLocalModel(t, sse("length", deltas...), sse("tool_calls", toolDelta(0, "call_1", `{"chapter":3}`)))
	stream, err := model.GenerateStream(context.Background(), []agentcore.Message{agentcore.UserMsg("viết chương 3")}, localTestTools)
	if err != nil {
		t.Fatal(err)
	}
	thinking, completed := 0, 0
	for ev := range stream {
		if ev.Type == agentcore.StreamEventThinkingDelta {
			thinking++
		}
		if ev.CompletedToolCall != nil {
			completed++
		}
	}
	if completed != 1 || thinking >= 10 || len(bodies()) != 2 {
		t.Fatalf("completed=%d thinking=%d requests=%d", completed, thinking, len(bodies()))
	}
	if raw, _ := json.Marshal(bodies()[1]); !strings.Contains(string(raw), "tưởng tượng") {
		t.Fatalf("thiếu lời nhắc: %s", raw)
	}
}

func TestOllamaProviderSendsExtraBody(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse("stop", `{"content":"ok"}`).body)
	}))
	t.Cleanup(srv.Close)
	model, err := createModelFromConfig("ollama", "gemma4", ProviderConfig{BaseURL: srv.URL, ExtraBody: map[string]any{"min_p": 0.05}}, 1024, map[string]agentcore.ChatModel{})
	if err != nil {
		t.Fatal(err)
	}
	runLocalStream(t, model, []agentcore.Message{agentcore.UserMsg("x")})
	if body["min_p"] != 0.05 {
		t.Fatalf("body=%v", body)
	}
}

func TestRepairToolArgsFollowsSchema(t *testing.T) {
	nullable := func(typ string, extra map[string]any) map[string]any {
		out := map[string]any{"type": []string{typ, "null"}}
		maps.Copy(out, extra)
		return out
	}
	text := map[string]any{"type": "string"}
	tools := []agentcore.ToolSpec{{Name: "commit_chapter", Parameters: map[string]any{
		"type": "object", "required": []string{"chapter", "action", "hook_type", "feedback"},
		"properties": map[string]any{
			"chapter":   map[string]any{"type": "integer"},
			"action":    map[string]any{"type": "string", "enum": []string{"plant", "resolve"}},
			"hook_type": nullable("string", map[string]any{"enum": []any{"mystery", "choice", nil}}),
			"feedback": nullable("object", map[string]any{
				"required": []string{"deviation"}, "properties": map[string]any{"deviation": text}}),
		},
	}}}
	for name, tt := range map[string]struct{ in, want string }{
		"sai hoa thường":         {`{"chapter":3,"action":"Plant","hook_type":"Mystery","feedback":{}}`, `{"action":"plant","chapter":3,"feedback":null,"hook_type":"mystery"}`},
		"văn tự do và ô trống":   {`{"chapter":3,"action":"plant","hook_type":"Ai đứng sau <cửa>?","feedback":{"deviation":""}}`, `{"action":"plant","chapter":3,"feedback":null,"hook_type":null}`},
		"bỏ sót trường":          {`{"chapter":3,"action":"plant"}`, `{"action":"plant","chapter":3,"feedback":null,"hook_type":null}`},
		"đúng rồi thì để nguyên": {`{"chapter": 3, "action":"plant","hook_type":null,"feedback":{"deviation":"lệch"}}`, `{"chapter": 3, "action":"plant","hook_type":null,"feedback":{"deviation":"lệch"}}`},
		"sai mà không rõ ý":      {`{"chapter":3,"action":"grow","hook_type":null,"feedback":null}`, `{"chapter":3,"action":"grow","hook_type":null,"feedback":null}`},
	} {
		got := repairToolArgs(tools, agentcore.ToolCall{Name: "commit_chapter", Args: json.RawMessage(tt.in)})
		if string(got.Args) != tt.want {
			t.Errorf("%s: got %s want %s", name, got.Args, tt.want)
		}
	}
}
