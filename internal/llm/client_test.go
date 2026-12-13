package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBuildChatCompletionsURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://api.openai.com/v1", "https://api.openai.com/v1/chat/completions"},
		{"https://api.openai.com/v1/", "https://api.openai.com/v1/chat/completions"},
		{"https://api.deepseek.com/v1/chat/completions", "https://api.deepseek.com/v1/chat/completions"},
		{"http://localhost:11434/v1/", "http://localhost:11434/v1/chat/completions"},
	}
	for _, tc := range cases {
		if got := BuildChatCompletionsURL(tc.in); got != tc.want {
			t.Errorf("BuildChatCompletionsURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCleanCommitMessage(t *testing.T) {
	raw := "<think>\n分析代码改动...\n</think>\n\n```gitcommit\nfeat(cli): 支持自定义大模型配置\r\n\r\n- 支持自定义 base_url、api_key 与 model\r\n```\n"
	want := "feat(cli): 支持自定义大模型配置\n\n- 支持自定义 base_url、api_key 与 model"
	if got := CleanCommitMessage(raw); got != want {
		t.Errorf("CleanCommitMessage 结果不符:\n期望:\n%q\n实际:\n%q", want, got)
	}

	single := "`fix(git): 修复中文路径转义问题`"
	if got := CleanCommitMessage(single); got != "fix(git): 修复中文路径转义问题" {
		t.Errorf("单行清理结果不符: %q", got)
	}
}

func TestClientCompleteSuccessAndAuthHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test-123" {
			t.Errorf("unexpected Authorization header: %q", got)
		}

		var req map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request failed: %v", err)
		}
		if req["model"] != "deepseek-chat" {
			t.Errorf("unexpected model: %v", req["model"])
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "feat(api): 支持自定义 OpenAI 兼容端点"}}],
			"usage": {"prompt_tokens": 120, "completion_tokens": 18, "total_tokens": 138}
		}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "sk-test-123", "deepseek-chat", 0.3, 10)
	res, err := c.Complete(context.Background(), []Message{{Role: "user", Content: "diff"}})
	if err != nil {
		t.Fatalf("Complete 失败: %v", err)
	}
	if res.Content != "feat(api): 支持自定义 OpenAI 兼容端点" {
		t.Errorf("unexpected content: %q", res.Content)
	}
	if res.TotalTokens != 138 {
		t.Errorf("unexpected TotalTokens: %d", res.TotalTokens)
	}
}

func TestClientRetryWithoutTemperature(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		var req map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&req)

		if n == 1 {
			if _, ok := req["temperature"]; !ok {
				t.Error("首次请求应包含 temperature")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error": {"message": "Unsupported parameter: temperature is not supported for this model"}}`))
			return
		}
		if _, ok := req["temperature"]; ok {
			t.Error("重试请求不应包含 temperature")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices": [{"message": {"content": "refactor(llm): 兼容推理模型参数"}}]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "", "o3-mini", 0.3, 10)
	res, err := c.Complete(context.Background(), []Message{{Role: "user", Content: "diff"}})
	if err != nil {
		t.Fatalf("预期自动重试后成功，实际报错: %v", err)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Errorf("期望调用 2 次，实际 %d 次", calls)
	}
	if !strings.Contains(res.Content, "refactor(llm)") {
		t.Errorf("unexpected content: %q", res.Content)
	}
}
