package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/voocel/agentcore/llm"
	"github.com/voocel/litellm"
	"github.com/voocel/litellm/provider/compat"
	"github.com/voocel/litellm/provider/ollama"
)

// localStreamErrorTransport đưa lỗi mà server local báo giữa stream ra thành lỗi thật.
//
// Khi đã gửi được phần suy nghĩ rồi mới hỏng (thường là không đọc nổi lệnh gọi công cụ
// model vừa viết), Ollama không đổi được mã HTTP nữa nên chèn {"error":...} vào stream.
// litellm bỏ qua đoạn này vì nó không có choices, và lượt trả lời trông như model chỉ
// suy nghĩ rồi dừng: lý do thật mất hẳn, lời nhắc gửi lại cũng sai theo.
type localStreamErrorTransport struct{}

func (localStreamErrorTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		resp.Body = &localStreamBody{source: resp.Body, reader: bufio.NewReader(resp.Body)}
	}
	return resp, nil
}

type localStreamBody struct {
	source io.Closer
	reader *bufio.Reader
	line   []byte
	err    error
}

func (b *localStreamBody) Read(p []byte) (int, error) {
	if len(b.line) == 0 {
		if b.err != nil {
			return 0, b.err
		}
		b.line, b.err = b.reader.ReadBytes('\n')
		if message := streamErrorMessage(b.line); message != "" {
			b.line, b.err = nil, &localStreamError{message: message}
		}
		if len(b.line) == 0 {
			return 0, b.err
		}
	}
	n := copy(p, b.line)
	b.line = b.line[n:]
	return n, nil
}

func (b *localStreamBody) Close() error { return b.source.Close() }

// localStreamError là lỗi server gửi giữa stream, giữ nguyên văn thông báo.
type localStreamError struct{ message string }

func (e *localStreamError) Error() string { return e.message }

// streamErrorMessage lấy thông báo lỗi từ một dòng stream; chuỗi rỗng nghĩa là dòng
// dữ liệu bình thường.
func streamErrorMessage(line []byte) string {
	data := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
	if !bytes.HasPrefix(data, []byte("{")) || !bytes.Contains(data, []byte(`"error"`)) {
		return ""
	}
	var chunk struct {
		Error   json.RawMessage   `json:"error"`
		Choices []json.RawMessage `json:"choices"`
	}
	if json.Unmarshal(data, &chunk) != nil || len(chunk.Choices) > 0 || len(chunk.Error) == 0 || string(chunk.Error) == "null" {
		return ""
	}
	var detail struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(chunk.Error, &detail) == nil && detail.Message != "" {
		return detail.Message
	}
	var text string
	if json.Unmarshal(chunk.Error, &text) == nil && text != "" {
		return text
	}
	return string(chunk.Error)
}

// ollamaProvider là provider Ollama của litellm kèm extra_body. llm.NewModel không cho
// gắn transport riêng nên client phải tự dựng ở đây.
type ollamaProvider struct {
	*compat.Provider
	extraBody map[string]any
}

func (p *ollamaProvider) Chat(ctx context.Context, req *litellm.Request) (*litellm.Response, error) {
	return p.Provider.Chat(ctx, p.withExtraBody(req))
}

func (p *ollamaProvider) Stream(ctx context.Context, req *litellm.Request) (litellm.Stream, error) {
	return p.Provider.Stream(ctx, p.withExtraBody(req))
}

func (p *ollamaProvider) withExtraBody(req *litellm.Request) *litellm.Request {
	if len(p.extraBody) == 0 {
		return req
	}
	options := make(litellm.ProviderOptions, len(p.extraBody)+len(req.ProviderOptions))
	maps.Copy(options, p.extraBody)
	maps.Copy(options, req.ProviderOptions)
	merged := *req
	merged.ProviderOptions = options
	return &merged
}

func newOllamaModel(model string, pc ProviderConfig, streamIdle time.Duration, opts ...litellm.ClientOption) (*llm.LiteLLMAdapter, error) {
	userAgent, _ := pc.Extra["user_agent"].(string)
	provider, err := ollama.New(compat.Config{
		APIKey:                      pc.APIKey,
		BaseURL:                     pc.BaseURL,
		Transport:                   localStreamErrorTransport{},
		UserAgent:                   userAgent,
		Headers:                     stringHeaders(pc.Extra),
		AllowUnknownProviderOptions: true,
	})
	if err != nil {
		return nil, err
	}
	client, err := litellm.New(&ollamaProvider{Provider: provider, extraBody: pc.ExtraBody},
		append(opts, litellm.WithStreamIdleTimeout(streamIdle))...)
	if err != nil {
		return nil, err
	}
	return llm.NewLiteLLMAdapter(model, client), nil
}
