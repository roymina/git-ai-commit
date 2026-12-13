package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseConflictResolutionTagsAndThink(t *testing.T) {
	raw := `<think>
比较两边改动，本地增加了日志，远端修复了空指针。
</think>
<explanation>
保留本地日志记录，同时采纳远端的空指针校验逻辑。
</explanation>
<resolved_content>
func handle(x *int) int {
	if x == nil {
		return 0
	}
	return *x
}
</resolved_content>`

	res, err := ParseConflictResolution(raw)
	if err != nil {
		t.Fatalf("ParseConflictResolution 失败: %v", err)
	}
	if !strings.Contains(res.Explanation, "空指针校验") {
		t.Errorf("Explanation 解析不符: %q", res.Explanation)
	}
	if !strings.Contains(res.Content, "if x == nil") || strings.Contains(res.Content, "<think>") {
		t.Errorf("Content 解析不符:\n%q", res.Content)
	}
}

func TestParseConflictResolutionJSONAndFenceFallback(t *testing.T) {
	jsonRaw := "```json\n{\"explanation\":\"采用远端配置\",\"resolved_content\":\"port = 8080\\n\"}\n```"
	res, err := ParseConflictResolution(jsonRaw)
	if err != nil {
		t.Fatalf("JSON 回退解析失败: %v", err)
	}
	if res.Explanation != "采用远端配置" || res.Content != "port = 8080\n" {
		t.Errorf("JSON 解析结果不符: %+v", res)
	}

	fenceRaw := "保留两边改动。\n```go\npackage p\nconst X = 1\n```"
	res2, err := ParseConflictResolution(fenceRaw)
	if err != nil {
		t.Fatalf("代码围栏回退解析失败: %v", err)
	}
	if res2.Content != "package p\nconst X = 1" {
		t.Errorf("围栏代码提取不符: %q", res2.Content)
	}
}

func TestCompleteRawPreservesIndentation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{"message": {"content": "<explanation>\n合并缩进\n</explanation>\n<resolved_content>\n\tif true {\n\t\treturn\n\t}\n</resolved_content>"}}],
			"usage": {"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70}
		}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "sk-test", "deepseek-chat", 0.2, 10)
	res, err := c.CompleteRaw(context.Background(), []Message{{Role: "user", Content: "resolve"}})
	if err != nil {
		t.Fatalf("CompleteRaw 失败: %v", err)
	}
	parsed, err := ParseConflictResolution(res.Content)
	if err != nil {
		t.Fatalf("ParseConflictResolution 失败: %v", err)
	}
	if !strings.HasPrefix(parsed.Content, "\tif true {") {
		t.Errorf("CompleteRaw 应保留首行缩进，实际: %q", parsed.Content)
	}
}
