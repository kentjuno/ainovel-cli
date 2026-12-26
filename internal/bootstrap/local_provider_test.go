package bootstrap

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/voocel/agentcore"
)

func localConfig(pc ProviderConfig, model string) Config {
	return Config{Provider: "local-box", ModelName: model, Providers: map[string]ProviderConfig{"local-box": pc}}
}

// sendLocal gửi một request qua giao thức local và trả về body server nhận được.
func sendLocal(t *testing.T, pc ProviderConfig, opts ...agentcore.CallOption) map[string]any {
	t.Helper()
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body không phải JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	pc.Type = ProviderTypeLocal
	pc.BaseURL = srv.URL + "/v1"
	models, err := NewModelSet(localConfig(pc, "qwen3.8-27b"))
	if err != nil {
		t.Fatalf("NewModelSet: %v", err)
	}
	if _, err := models.Default.Generate(context.Background(), []agentcore.Message{agentcore.UserMsg("hi")}, nil, opts...); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return body
}

func TestLocalProviderPassesExtraBodyAndDisablesThinking(t *testing.T) {
	body := sendLocal(t, ProviderConfig{ExtraBody: map[string]any{
		"min_p":                0.05,
		"chat_template_kwargs": map[string]any{"custom": "x"},
	}}, agentcore.WithThinking(agentcore.ThinkingOff))

	if body["min_p"] != 0.05 {
		t.Errorf("min_p phải được chuyển nguyên văn: %v", body)
	}
	if body["reasoning_effort"] != "none" {
		t.Errorf("tắt suy luận phải gửi reasoning_effort=none: %v", body)
	}
	kwargs, _ := body["chat_template_kwargs"].(map[string]any)
	if kwargs["enable_thinking"] != false || kwargs["custom"] != "x" {
		t.Errorf("chat_template_kwargs phải gộp cả hai nguồn: %v", kwargs)
	}
	// 32768 / 4: chưa khai báo context_window thì vẫn không xin 65536.
	if body["max_tokens"] != float64(8192) {
		t.Errorf("max_tokens = %v, cần 8192", body["max_tokens"])
	}
}

func TestLocalProviderLeavesThinkingAloneByDefault(t *testing.T) {
	body := sendLocal(t, ProviderConfig{})
	if _, ok := body["reasoning_effort"]; ok {
		t.Errorf("không cấu hình thì không gửi reasoning_effort: %v", body)
	}
	if _, ok := body["chat_template_kwargs"]; ok {
		t.Errorf("không cấu hình thì không gửi chat_template_kwargs: %v", body)
	}
}

func TestLocalProviderUserExtraBodyWins(t *testing.T) {
	body := sendLocal(t, ProviderConfig{ExtraBody: map[string]any{"reasoning_effort": "low"}},
		agentcore.WithThinking(agentcore.ThinkingOff))
	if body["reasoning_effort"] != "low" {
		t.Errorf("extra_body của người dùng phải thắng: %v", body)
	}
}

func TestLocalProviderRequiresBaseURL(t *testing.T) {
	cfg := localConfig(ProviderConfig{Type: ProviderTypeLocal}, "m")
	if err := cfg.ValidateBase(); err == nil {
		t.Fatal("giao thức local thiếu base_url phải báo lỗi")
	}
}

func TestLocalWindowAndOutputLimits(t *testing.T) {
	model := func(window, output int) ProviderConfig {
		return ProviderConfig{Type: ProviderTypeLocal, Models: []ModelConfig{{Name: "m", ContextWindow: window, MaxOutputTokens: output}}}
	}
	cloud := model(65536, 0)
	cloud.Type = "openai"
	cases := []struct {
		name                    string
		pc                      ProviderConfig
		window, output, reserve int
	}{
		{"chưa khai báo", ProviderConfig{Type: ProviderTypeLocal}, 32768, 8192, 8192},
		{"cửa sổ 64K", model(65536, 0), 65536, 16384, 16384},
		{"cửa sổ rất lớn vẫn chặn 65536", model(1_000_000, 0), 1_000_000, 65536, 150000},
		{"đầu ra tự đặt", model(65536, 20000), 65536, 20000, 20000},
		{"đầu ra quá lớn không nuốt hết cửa sổ", model(32768, 60000), 32768, 60000, 16384},
		{"cloud giữ nguyên", cloud, 65536, 65536, CompactReserveTokens(65536)},
	}
	for _, c := range cases {
		cfg := localConfig(c.pc, "m")
		window, _ := cfg.ResolveContextWindow("local-box", "m")
		output := cfg.ResolveMaxOutputTokens("local-box", "m")
		reserve := cfg.ResolveCompactReserve("local-box", "m")
		if window != c.window || output != c.output || reserve != c.reserve {
			t.Errorf("%s: window/output/reserve = %d/%d/%d, cần %d/%d/%d", c.name, window, output, reserve, c.window, c.output, c.reserve)
		}
	}
}

func TestOllamaUsesLocalDefaults(t *testing.T) {
	cfg := Config{Providers: map[string]ProviderConfig{"ollama": {}}}
	if window, source := cfg.ResolveContextWindow("ollama", "gpt-oss-20b"); window != DefaultLocalContextWindow || source != CtxWindowLocal {
		t.Fatalf("Ollama không được lấy cửa sổ từ registry: %d %s", window, source)
	}
	cfg.ContextWindow = 65536
	if window, source := cfg.ResolveContextWindow("ollama", "gpt-oss-20b"); window != 65536 || source != CtxWindowConfig {
		t.Fatalf("context_window cấp cao nhất vẫn phải có hiệu lực: %d %s", window, source)
	}
}

func TestDetectLocalContextWindow(t *testing.T) {
	cases := []struct {
		name   string
		routes map[string]string
		want   int
	}{
		{"ollama đang chạy", map[string]string{
			"/api/ps":   `{"models":[{"name":"m:latest","context_length":4096}]}`,
			"/api/show": `{"parameters":"num_ctx 65536"}`,
		}, 4096},
		{"ollama chưa nạp", map[string]string{
			"/api/ps":   `{"models":[]}`,
			"/api/show": `{"parameters":"stop    \"x\"\nnum_ctx                        65536"}`,
		}, 65536},
		{"lm studio", map[string]string{
			"/api/v1/models": `{"models":[{"key":"m","max_context_length":262144,"loaded_instances":[{"id":"m","config":{"context_length":16384}}]}]}`,
		}, 16384},
		{"llama.cpp", map[string]string{"/props": `{"default_generation_settings":{"n_ctx":40960}}`}, 40960},
		{"vllm", map[string]string{"/v1/models": `{"data":[{"id":"m","max_model_len":50000}]}`}, 50000},
		{"không biết", map[string]string{"/v1/models": `{"data":[{"id":"m"}]}`}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, ok := c.routes[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			if got := DetectLocalContextWindow(context.Background(), ProviderConfig{BaseURL: srv.URL + "/v1/"}, "m"); got != c.want {
				t.Errorf("window = %d, cần %d", got, c.want)
			}
		})
	}
}

func TestMergeConfigKeepsStreamIdleTimeout(t *testing.T) {
	merged := mergeConfig(Config{}, Config{Providers: map[string]ProviderConfig{"ollama": {StreamIdleTimeout: "15m"}}})
	if got := merged.Providers["ollama"].StreamIdleTimeout; got != "15m" {
		t.Fatalf("stream_idle_timeout ở cấu hình dự án bị bỏ mất: %q", got)
	}
}
