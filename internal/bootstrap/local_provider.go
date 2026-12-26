package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/voocel/agentcore/llm"
	"github.com/voocel/litellm"
	"github.com/voocel/litellm/provider/compat"
)

// ProviderTypeLocal là giao thức cho server tự chạy tương thích OpenAI
// (LM Studio, llama.cpp, vLLM...). Khác "openai" ở chỗ: tham số lạ trong
// extra_body được chuyển nguyên văn, và tắt được suy luận với mọi tên model.
const ProviderTypeLocal = "local"

const (
	// DefaultLocalContextWindow dùng khi server local chưa khai báo context_window.
	// Tên model không nói lên server đang cấp bao nhiêu context, nên không tra
	// registry và cũng không lấy mức 200k của cloud: đoán cao thì server âm thầm
	// cắt mất phần đầu prompt, đoán thấp chỉ khiến nén sớm hơn.
	DefaultLocalContextWindow = 32768

	// MinRecommendedContextWindow là mức dưới đó một lượt viết chương khó vừa.
	MinRecommendedContextWindow = 32768

	defaultMaxOutputTokens         = 65536
	defaultLocalStreamIdleTimeout  = 15 * time.Minute
	localContextProbeTimeout       = 3 * time.Second
	localOutputShareOfWindow       = 4 // đầu ra mặc định = 1/4 cửa sổ ngữ cảnh
	explicitOutputMaxShareOfWindow = 2 // phần chừa cho đầu ra không quá 1/2 cửa sổ
)

// IsLocalProvider cho biết provider có phải server tự chạy hay không.
func IsLocalProvider(name string, pc ProviderConfig) bool {
	providerType := pc.Type
	if providerType == "" {
		providerType = name
	}
	switch strings.ToLower(strings.TrimSpace(providerType)) {
	case "ollama", ProviderTypeLocal:
		return true
	}
	return false
}

// ResolveMaxOutputTokens trả về giới hạn đầu ra gửi kèm mỗi request:
// max_output_tokens của model, nếu không có thì 65536; riêng server local bị
// chặn ở 1/4 cửa sổ ngữ cảnh để prompt và đầu ra cùng nằm vừa.
func (c Config) ResolveMaxOutputTokens(provider, modelName string) int {
	pc := c.Providers[strings.TrimSpace(provider)]
	if model, ok := pc.ModelConfig(modelName); ok && model.MaxOutputTokens > 0 {
		return model.MaxOutputTokens
	}
	if !IsLocalProvider(provider, pc) {
		return defaultMaxOutputTokens
	}
	window, _ := c.ResolveContextWindow(provider, modelName)
	return min(defaultMaxOutputTokens, window/localOutputShareOfWindow)
}

// ResolveCompactReserve trả về phần cửa sổ chừa lại khi nén ngữ cảnh. Server
// chặt như vLLM từ chối request có prompt + max_tokens vượt cửa sổ, nên với
// server local hoặc model khai báo max_output_tokens, phần chừa phải đủ cho đầu ra.
func (c Config) ResolveCompactReserve(provider, modelName string) int {
	window, _ := c.ResolveContextWindow(provider, modelName)
	reserve := CompactReserveTokens(window)
	pc := c.Providers[strings.TrimSpace(provider)]
	model, _ := pc.ModelConfig(modelName)
	if model.MaxOutputTokens <= 0 && !IsLocalProvider(provider, pc) {
		return reserve
	}
	output := min(c.ResolveMaxOutputTokens(provider, modelName), window/explicitOutputMaxShareOfWindow)
	return max(reserve, output)
}

// ContextWindowWarning trả về lời nhắc khi cửa sổ ngữ cảnh quá nhỏ để viết truyện;
// chuỗi rỗng nghĩa là đủ dùng hoặc để tự động.
func ContextWindowWarning(window int) string {
	if window <= 0 || window >= MinRecommendedContextWindow {
		return ""
	}
	return fmt.Sprintf("Context %d token quá nhỏ để viết truyện dài, nên cấp ít nhất %d. Hãy tăng context ở server (Ollama: biến OLLAMA_CONTEXT_LENGTH) rồi sửa lại số này trong /config.", window, MinRecommendedContextWindow)
}

// newLocalModel tạo client cho giao thức "local".
func newLocalModel(model string, pc ProviderConfig, streamIdle time.Duration, opts ...litellm.ClientOption) (*llm.LiteLLMAdapter, error) {
	if strings.TrimSpace(pc.BaseURL) == "" {
		return nil, fmt.Errorf("giao thức local cần base_url, ví dụ http://localhost:1234/v1")
	}
	provider, err := compat.New(compat.Config{
		APIKey:                      pc.APIKey,
		BaseURL:                     pc.BaseURL,
		Transport:                   localStreamErrorTransport{},
		Headers:                     stringHeaders(pc.Extra),
		AllowUnknownProviderOptions: true,
	}, compat.Spec{
		Name: ProviderTypeLocal,
		Request: compat.RequestSpec{
			Thinking: localThinkingFields,
			ProviderOptions: func(_ litellm.ProviderOptions, body map[string]any, _ *litellm.Request) error {
				mergeLocalExtraBody(body, pc.ExtraBody)
				return nil
			},
		},
		Response: compat.ResponseSpec{
			ModelFromResponse: true,
			ReasoningFields:   []string{"reasoning_content", "reasoning"},
		},
		Stream: compat.StreamSpec{
			ReasoningFields: []string{"reasoning_content", "reasoning"},
		},
		Capabilities: func(_ string, caps litellm.Capabilities) litellm.Capabilities {
			caps.Thinking.Supported = litellm.SupportPartial
			caps.Thinking.Disable = litellm.SupportPartial
			caps.Thinking.Efforts = []string{"low", "medium", "high"}
			caps.Thinking.BudgetTokens = litellm.SupportNo
			return caps
		},
	})
	if err != nil {
		return nil, err
	}
	client, err := litellm.New(provider, append(opts, litellm.WithStreamIdleTimeout(streamIdle))...)
	if err != nil {
		return nil, err
	}
	return llm.NewLiteLLMAdapter(model, client), nil
}

// localThinkingFields gửi cả hai cách bật/tắt suy luận: reasoning_effort (vLLM,
// llama.cpp bản mới) và enable_thinking (chat template của Qwen, Gemma...).
func localThinkingFields(thinking *litellm.Thinking, _ string) (map[string]any, error) {
	enabled := thinking.Mode == litellm.ThinkingEnabled
	effort := "none"
	if enabled {
		effort = strings.ToLower(strings.TrimSpace(thinking.Effort))
		if effort == "" {
			effort = "high"
		}
	}
	return map[string]any{
		"reasoning_effort":     effort,
		"chat_template_kwargs": map[string]any{"enable_thinking": enabled},
	}, nil
}

// mergeLocalExtraBody gộp extra_body của người dùng vào request; giá trị người
// dùng luôn thắng, riêng chat_template_kwargs được gộp theo từng khóa.
func mergeLocalExtraBody(body, extra map[string]any) {
	for key, value := range extra {
		if key == "chat_template_kwargs" {
			generated, okGenerated := body[key].(map[string]any)
			custom, okCustom := value.(map[string]any)
			if okGenerated && okCustom {
				merged := maps.Clone(generated)
				maps.Copy(merged, custom)
				body[key] = merged
				continue
			}
		}
		body[key] = value
	}
}

func stringHeaders(extra map[string]any) map[string]string {
	raw, _ := extra["headers"].(map[string]any)
	headers := make(map[string]string, len(raw))
	for key, value := range raw {
		if text, ok := value.(string); ok {
			headers[key] = text
		}
	}
	return headers
}

// DetectLocalContextWindow hỏi server local xem model đang được cấp bao nhiêu
// context. Trả về 0 nếu server không trả lời hoặc không cho biết; đây chỉ là gợi
// ý điền sẵn khi cài đặt nên mọi lỗi đều bỏ qua.
func DetectLocalContextWindow(ctx context.Context, pc ProviderConfig, model string) int {
	base := strings.TrimRight(strings.TrimSpace(pc.BaseURL), "/")
	if base == "" {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, localContextProbeTimeout)
	defer cancel()
	root := strings.TrimSuffix(base, "/v1")
	probe := localProbe{ctx: ctx, apiKey: pc.APIKey}
	for _, detect := range []func(string, string) int{
		probe.ollama, probe.lmStudio, probe.llamaCPP, probe.vllm,
	} {
		if window := detect(root, model); window > 0 {
			return window
		}
	}
	return 0
}

type localProbe struct {
	ctx    context.Context
	apiKey string
}

func (p localProbe) fetch(method, url, body string, out any) bool {
	req, err := http.NewRequestWithContext(p.ctx, method, url, strings.NewReader(body))
	if err != nil {
		return false
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(out) == nil
}

// ollama: ưu tiên context của model đang chạy, sau đó num_ctx trong Modelfile.
func (p localProbe) ollama(root, model string) int {
	var running struct {
		Models []struct {
			Name          string `json:"name"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if p.fetch(http.MethodGet, root+"/api/ps", "", &running) {
		for _, item := range running.Models {
			if strings.TrimSuffix(item.Name, ":latest") == strings.TrimSuffix(model, ":latest") && item.ContextLength > 0 {
				return item.ContextLength
			}
		}
	}
	payload, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return 0
	}
	var shown struct {
		Parameters string `json:"parameters"`
	}
	if !p.fetch(http.MethodPost, root+"/api/show", string(payload), &shown) {
		return 0
	}
	for _, line := range strings.Split(shown.Parameters, "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "num_ctx" {
			if window, err := strconv.Atoi(fields[1]); err == nil {
				return window
			}
		}
	}
	return 0
}

func (p localProbe) lmStudio(root, model string) int {
	var listed struct {
		Models []struct {
			Key             string `json:"key"`
			LoadedInstances []struct {
				ID     string `json:"id"`
				Config struct {
					ContextLength int `json:"context_length"`
				} `json:"config"`
			} `json:"loaded_instances"`
		} `json:"models"`
	}
	if !p.fetch(http.MethodGet, root+"/api/v1/models", "", &listed) {
		return 0
	}
	for _, item := range listed.Models {
		for _, instance := range item.LoadedInstances {
			if item.Key == model || instance.ID == model {
				return instance.Config.ContextLength
			}
		}
	}
	return 0
}

func (p localProbe) llamaCPP(root, _ string) int {
	var props struct {
		Settings struct {
			ContextSize int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if !p.fetch(http.MethodGet, root+"/props", "", &props) {
		return 0
	}
	return props.Settings.ContextSize
}

func (p localProbe) vllm(root, model string) int {
	var listed struct {
		Data []struct {
			ID          string `json:"id"`
			MaxModelLen int    `json:"max_model_len"`
		} `json:"data"`
	}
	if !p.fetch(http.MethodGet, root+"/v1/models", "", &listed) {
		return 0
	}
	for _, item := range listed.Data {
		if item.ID == model {
			return item.MaxModelLen
		}
	}
	return 0
}

// ParseTokenCount đọc số token người dùng nhập: số nguyên, "128K", "1M";
// để trống, "0" hoặc "auto" trả về 0 (tự động).
func ParseTokenCount(input string) (int, error) {
	value := strings.ToLower(strings.TrimSpace(input))
	if value == "" || value == "0" || value == "auto" {
		return 0, nil
	}
	multiplier := float64(1)
	if strings.HasSuffix(value, "k") {
		multiplier = 1000
		value = strings.TrimSpace(strings.TrimSuffix(value, "k"))
	} else if strings.HasSuffix(value, "m") {
		multiplier = 1_000_000
		value = strings.TrimSpace(strings.TrimSuffix(value, "m"))
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("số token phải là số nguyên dương, dạng 128K, 1M hoặc để trống để tự động")
	}
	result := number * multiplier
	if result > float64(math.MaxInt) || math.Trunc(result) != result {
		return 0, fmt.Errorf("số token vượt quá giới hạn số nguyên")
	}
	return int(result), nil
}
