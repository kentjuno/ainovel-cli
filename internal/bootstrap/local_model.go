package bootstrap

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/voocel/agentcore"
	"github.com/voocel/agentcore/llm"
)

// maxLocalToolCallNudges là số lần gửi lại có thay đổi khi server local không trả
// về được lệnh gọi công cụ. Hết lượt thì trả lỗi cho vòng thử lại của agentcore.
const maxLocalToolCallNudges = 2

// Lượt hỏng nhanh (model vừa định gọi công cụ đầu tiên thì mất lệnh gọi) chỉ tốn một
// hai giây, nên được gửi lại thêm vài lần trước khi báo lỗi lên trên.
const (
	maxQuickToolCallNudges = 5
	quickToolCallBudget    = 20 * time.Second
)

// runawayChannelMarks là số lần ký hiệu mở kênh suy nghĩ của Gemma lọt vào phần suy
// nghĩ mà từ đó coi là model đang tự diễn. Lượt bình thường có nhiều nhất một; lần
// chạy thật có lượt lặp 264 lần, tự bịa kết quả công cụ cho 18 chương tới khi hết
// giới hạn đầu ra.
const (
	runawayChannelMark  = "<|channel>"
	runawayChannelMarks = 3
)

const (
	malformedToolCallNudge = "Lệnh gọi công cụ vừa rồi bị máy chủ từ chối vì tham số không phải JSON hợp lệ. Hãy gọi lại: mọi khóa và chuỗi đặt trong dấu nháy kép, dấu nháy kép và xuống dòng bên trong chuỗi phải được escape."
	missingToolCallNudge   = "Hệ thống chưa nhận được lệnh gọi công cụ của lượt này. Các lệnh gọi đã có kết quả ở trên vẫn còn nguyên hiệu lực, không làm lại từ đầu. Hãy nghĩ thật ngắn rồi gửi ngay lệnh gọi công cụ kế tiếp, đúng định dạng gọi công cụ, không viết tên công cụ thành văn."
	runawayThinkingNudge   = "Lượt vừa rồi bị dừng vì bạn tự tưởng tượng ra kết quả công cụ trong phần suy nghĩ. Chưa có công cụ nào chạy và chưa có gì được lưu ngoài những lệnh gọi đã có kết quả ở trên. Hãy gửi ngay một lệnh gọi công cụ kế tiếp rồi chờ kết quả thật."

	truncatedReplyNote    = "(Lượt này bị cắt vì chạm giới hạn độ dài đầu ra.)"
	truncatedToolCallNote = "(Lệnh gọi công cụ cuối cùng bị cắt vì chạm giới hạn độ dài đầu ra nên chưa được thực thi, nội dung của nó chưa được lưu. Cần gọi lại với nội dung ngắn hơn, không lặp lại.)"
)

// localModel bù cho những chỗ server tự chạy (Ollama, LM Studio...) xử lý lệnh gọi
// công cụ kém ổn định hơn cloud:
//   - server không phân tích được lệnh gọi, hoặc model chỉ suy nghĩ rồi dừng: gửi lại
//     request đã thay đổi, vì gửi y nguyên thường hỏng y như cũ;
//   - lệnh gọi bị cắt do hết giới hạn đầu ra: server tự đóng ngoặc JSON nên trông như
//     hợp lệ, phải bỏ đi để phần văn dở dang không bị lưu thành chương;
//   - tham số gần đúng schema: nắn lại chỗ đã rõ ý (repairToolArgs);
//   - lượt trả lời bị cắt không còn nội dung: Ollama từ chối lịch sử có content null.
type localModel struct {
	*llm.LiteLLMAdapter
}

func (m *localModel) Generate(ctx context.Context, messages []agentcore.Message, tools []agentcore.ToolSpec, opts ...agentcore.CallOption) (*agentcore.LLMResponse, error) {
	messages = fillEmptyAssistantTurns(messages)
	resp, err := m.LiteLLMAdapter.Generate(ctx, messages, tools, opts...)
	firstResp, firstErr := resp, err
	started := time.Now()
	for attempt := 1; canNudgeToolCall(attempt, started); attempt++ {
		var reply *agentcore.Message
		if resp != nil {
			reply = &resp.Message
		}
		nudge := toolCallNudge(tools, reply, err)
		if nudge == "" || ctx.Err() != nil {
			break
		}
		logToolCallNudge(m.Info().Name, attempt, reply, err)
		resp, err = m.LiteLLMAdapter.Generate(ctx, withNudge(messages, nudge), tools, withRaisedThinking(opts, attempt)...)
		if err != nil && !isMalformedToolCallError(err) {
			return firstResp, firstErr
		}
	}
	if resp != nil {
		resp.Message, _ = dropTruncatedToolCall(resp.Message)
		resp.Message = repairMessageToolArgs(tools, resp.Message)
	}
	return resp, err
}

func (m *localModel) GenerateStream(ctx context.Context, messages []agentcore.Message, tools []agentcore.ToolSpec, opts ...agentcore.CallOption) (<-chan agentcore.StreamEvent, error) {
	messages = fillEmptyAssistantTurns(messages)
	started := time.Now()
	streamCtx, cancel := context.WithCancel(ctx)
	source, err := m.LiteLLMAdapter.GenerateStream(streamCtx, messages, tools, opts...)
	if err != nil && toolCallNudge(tools, nil, err) == "" {
		cancel()
		return nil, err
	}

	out := make(chan agentcore.StreamEvent, 100)
	go func() {
		defer close(out)
		last := forwardLocalStream(source, err, tools, cancel, out)
		first := last
		for attempt := 1; canNudgeToolCall(attempt, started); attempt++ {
			var reply *agentcore.Message
			if last.Type == agentcore.StreamEventDone {
				reply = &last.Message
			}
			nudge := toolCallNudge(tools, reply, last.Err)
			if nudge == "" || ctx.Err() != nil {
				break
			}
			logToolCallNudge(m.Info().Name, attempt, reply, last.Err)
			streamCtx, cancel := context.WithCancel(ctx)
			source, err := m.LiteLLMAdapter.GenerateStream(streamCtx, withNudge(messages, nudge), tools, withRaisedThinking(opts, attempt)...)
			last = forwardLocalStream(source, err, tools, cancel, out)
			if last.Err != nil && !isMalformedToolCallError(last.Err) {
				// Bản request đã sửa hỏng vì lý do khác (ví dụ model không nhận mức
				// suy luận mới): kết quả gốc mới là sự thật cần báo lên trên.
				last = first
				break
			}
		}
		if last.Type != "" {
			out <- last
		}
	}()
	return out, nil
}

// forwardLocalStream chuyển tiếp mọi sự kiện trừ sự kiện kết thúc, trả sự kiện đó về
// cho bên gọi quyết định. Sự kiện hoàn tất lệnh gọi công cụ được giữ lại tới khi biết
// lượt trả lời có bị cắt hay không. Stream đóng mà không có kết thúc thì trả về rỗng.
// Model tự diễn trong phần suy nghĩ thì hủy request ngay, không chờ hết giới hạn đầu ra.
func forwardLocalStream(source <-chan agentcore.StreamEvent, err error, tools []agentcore.ToolSpec, cancel context.CancelFunc, out chan<- agentcore.StreamEvent) agentcore.StreamEvent {
	defer cancel()
	if err != nil {
		return agentcore.StreamEvent{Type: agentcore.StreamEventError, Err: err}
	}
	var completed []agentcore.StreamEvent
	var thinking strings.Builder
	for ev := range source {
		switch ev.Type {
		case agentcore.StreamEventToolCallEnd:
			completed = append(completed, ev)
		case agentcore.StreamEventError:
			return ev
		case agentcore.StreamEventDone:
			message, dropped := dropTruncatedToolCall(ev.Message)
			ev.Message = message
			if dropped && len(completed) > 0 {
				completed = completed[:len(completed)-1]
			}
			ev.Message = repairMessageToolArgs(tools, ev.Message)
			for _, call := range completed {
				repaired := repairToolArgs(tools, *call.CompletedToolCall)
				call.CompletedToolCall = &repaired
				out <- call
			}
			return ev
		case agentcore.StreamEventThinkingDelta:
			out <- ev
			thinking.WriteString(ev.Delta)
			if strings.Contains(ev.Delta, ">") && isRunawayThinking(thinking.String()) {
				cancel()
				for range source {
				}
				return agentcore.StreamEvent{Type: agentcore.StreamEventDone, StopReason: agentcore.StopReasonStop, Message: agentcore.Message{
					Role: agentcore.RoleAssistant, StopReason: agentcore.StopReasonStop,
					Content: []agentcore.ContentBlock{agentcore.ThinkingBlock(thinking.String())},
				}}
			}
		default:
			out <- ev
		}
	}
	return agentcore.StreamEvent{}
}

// toolCallNudge trả về lời nhắc cần gửi kèm khi lượt trả lời hỏng ở khâu gọi công cụ;
// chuỗi rỗng nghĩa là không phải trường hợp đó.
func toolCallNudge(tools []agentcore.ToolSpec, reply *agentcore.Message, err error) string {
	if len(tools) == 0 {
		return ""
	}
	if err != nil {
		if isMalformedToolCallError(err) {
			return malformedToolCallNudge + "\nMáy chủ báo: " + clipRunes(err.Error(), 300)
		}
		return ""
	}
	if reply != nil && reply.StopReason == agentcore.StopReasonStop && !hasVisibleContent(*reply) {
		if isRunawayThinking(thinkingText(*reply)) {
			return runawayThinkingNudge
		}
		return missingToolCallNudge
	}
	return ""
}

// isMalformedToolCallError nhận diện lỗi Ollama không đọc được lệnh gọi do model viết
// ra. Server chỉ trả HTTP 500 kèm văn bản, không có mã lỗi riêng.
func isMalformedToolCallError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "invalid arguments in call to tool") ||
		strings.Contains(text, "tool call parsing failed") ||
		strings.Contains(text, "error parsing tool call")
}

func isRunawayThinking(text string) bool {
	return strings.Count(text, runawayChannelMark) >= runawayChannelMarks
}

func thinkingText(message agentcore.Message) string {
	var sb strings.Builder
	for _, block := range message.Content {
		sb.WriteString(block.Thinking)
	}
	return sb.String()
}

func clipRunes(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

// repairMessageToolArgs áp dụng repairToolArgs cho mọi lệnh gọi trong tin nhắn.
func repairMessageToolArgs(tools []agentcore.ToolSpec, message agentcore.Message) agentcore.Message {
	message.Content = slices.Clone(message.Content)
	for i, block := range message.Content {
		if block.Type == agentcore.ContentToolCall && block.ToolCall != nil {
			repaired := repairToolArgs(tools, *block.ToolCall)
			message.Content[i].ToolCall = &repaired
		}
	}
	return message
}

func canNudgeToolCall(attempt int, started time.Time) bool {
	return attempt <= maxLocalToolCallNudges ||
		attempt <= maxQuickToolCallNudges && time.Since(started) < quickToolCallBudget
}

func withNudge(messages []agentcore.Message, nudge string) []agentcore.Message {
	return append(slices.Clone(messages), agentcore.UserMsg(nudge))
}

// withRaisedThinking tăng mức suy luận theo số lần gửi lại. Gemma 4 trên Ollama gọi
// công cụ hỏng liên tục khi tắt suy luận và chạy được từ mức low. Mức do model tự
// chọn thì giữ nguyên.
func withRaisedThinking(opts []agentcore.CallOption, attempt int) []agentcore.CallOption {
	levels := []agentcore.ThinkingLevel{agentcore.ThinkingOff, agentcore.ThinkingLow, agentcore.ThinkingMedium}
	current := slices.Index(levels, agentcore.ResolveCallConfig(opts).ThinkingLevel)
	if current < 0 {
		return opts
	}
	next := levels[min(current+attempt, len(levels)-1)]
	return append(slices.Clone(opts), agentcore.WithThinking(next))
}

func hasVisibleContent(message agentcore.Message) bool {
	return slices.ContainsFunc(message.Content, func(block agentcore.ContentBlock) bool {
		switch block.Type {
		case agentcore.ContentThinking:
			return false
		case agentcore.ContentText:
			return strings.TrimSpace(block.Text) != ""
		}
		return true
	})
}

// dropTruncatedToolCall bỏ lệnh gọi cuối của lượt trả lời bị cắt vì hết giới hạn đầu ra.
func dropTruncatedToolCall(message agentcore.Message) (agentcore.Message, bool) {
	if message.StopReason != agentcore.StopReasonLength {
		return message, false
	}
	for i := len(message.Content) - 1; i >= 0; i-- {
		if message.Content[i].Type != agentcore.ContentToolCall {
			continue
		}
		content := slices.Delete(slices.Clone(message.Content), i, i+1)
		message.Content = slices.Insert(content, i, agentcore.TextBlock(truncatedToolCallNote))
		return message, true
	}
	return message, false
}

// fillEmptyAssistantTurns thêm ghi chú vào lượt trả lời không còn nội dung nào gửi đi
// được. Lượt dừng bình thường mà chỉ có suy nghĩ đã được agentcore lược bỏ sẵn.
func fillEmptyAssistantTurns(messages []agentcore.Message) []agentcore.Message {
	var filled []agentcore.Message
	for i, message := range messages {
		if message.Role != agentcore.RoleAssistant || message.StopReason == agentcore.StopReasonStop || hasVisibleContent(message) {
			continue
		}
		if filled == nil {
			filled = slices.Clone(messages)
		}
		filled[i].Content = append(slices.Clone(message.Content), agentcore.TextBlock(truncatedReplyNote))
	}
	if filled == nil {
		return messages
	}
	return filled
}

func logToolCallNudge(model string, attempt int, reply *agentcore.Message, err error) {
	attrs := []any{"module", "model", "model", model, "attempt", attempt}
	switch {
	case err != nil:
		attrs = append(attrs, "reason", err.Error())
	case reply != nil:
		reason := "chỉ có suy nghĩ, không có lệnh gọi công cụ"
		if isRunawayThinking(thinkingText(*reply)) {
			reason = "tự bịa kết quả công cụ trong phần suy nghĩ, đã dừng sớm"
		}
		attrs = append(attrs, "reason", reason, "thinking_chars", len([]rune(thinkingText(*reply))))
		// Số token lớn hơn hẳn phần suy nghĩ nghĩa là server làm mất lệnh gọi đã viết.
		if reply.Usage != nil {
			attrs = append(attrs, "output_tokens", reply.Usage.Output)
		} else {
			attrs = append(attrs, "output_tokens", "server không báo")
		}
	}
	slog.Warn("model local không gọi được công cụ, gửi lại có điều chỉnh", attrs...)
}
