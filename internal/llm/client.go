package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Message 表示 OpenAI Chat Completions 协议中的单条消息。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Client 是兼容 OpenAI Chat Completions 接口的 HTTP 客户端。
type Client struct {
	BaseURL     string
	APIKey      string
	Model       string
	Temperature float64
	HTTPClient  *http.Client
}

type chatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature *float64  `json:"temperature,omitempty"`
	MaxTokens   *int      `json:"max_tokens,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Index        int    `json:"index"`
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
	Error *apiErrorBody `json:"error,omitempty"`
}

type apiErrorWrapper struct {
	Error *apiErrorBody `json:"error,omitempty"`
}

type apiErrorBody struct {
	Message string      `json:"message"`
	Type    string      `json:"type"`
	Code    interface{} `json:"code"`
}

// Result 保存一次生成的清理后文本与 token 用量（若后端返回）。
type Result struct {
	Content          string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}

var thinkTagRegexp = regexp.MustCompile(`(?is)<think>.*?</think>`)

// NewClient 创建一个新的 OpenAI 兼容客户端。
func NewClient(baseURL, apiKey, model string, temperature float64, timeoutSec int) *Client {
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	return &Client{
		BaseURL:     strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:      strings.TrimSpace(apiKey),
		Model:       strings.TrimSpace(model),
		Temperature: temperature,
		HTTPClient: &http.Client{
			Timeout: time.Duration(timeoutSec) * time.Second,
		},
	}
}

// BuildChatCompletionsURL 将用户配置的 Base URL 规范化为 chat/completions 接口地址。
func BuildChatCompletionsURL(baseURL string) string {
	clean := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(strings.ToLower(clean), "/chat/completions") {
		return clean
	}
	return clean + "/chat/completions"
}

// Complete 发送对话消息并返回清洗后的文本结果（适用于 Commit Message）。
func (c *Client) Complete(ctx context.Context, messages []Message) (Result, error) {
	res, err := c.CompleteRaw(ctx, messages)
	if err != nil {
		return Result{}, err
	}
	res.Content = CleanCommitMessage(res.Content)
	if res.Content == "" {
		return Result{}, errors.New("大模型返回了空的 commit message，请检查模型配置或重试")
	}
	return res, nil
}

// CompleteRaw 发送对话消息并返回保留原始代码格式的文本（仅剥离推理模型的 <think> 标签）。
func (c *Client) CompleteRaw(ctx context.Context, messages []Message) (Result, error) {
	temp := c.Temperature
	req := chatRequest{
		Model:       c.Model,
		Messages:    messages,
		Temperature: &temp,
	}
	res, statusCode, rawErr, err := c.doChat(ctx, req)
	if err != nil {
		// 兼容部分推理模型（如 o1/o3/GPT-5 系列）不支持自定义 temperature 参数的情况
		if statusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(rawErr), "temperature") {
			req.Temperature = nil
			res, _, _, err = c.doChat(ctx, req)
		}
		if err != nil {
			return Result{}, err
		}
	}
	res.Content = StripThinkTags(res.Content)
	if strings.TrimSpace(res.Content) == "" {
		return Result{}, errors.New("大模型返回了空内容，请检查模型配置或重试")
	}
	return res, nil
}

// StripThinkTags 剥离推理模型输出的 <think>...</think> 思考块，保留代码内容缩进与换行。
func StripThinkTags(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = thinkTagRegexp.ReplaceAllString(s, "")
	return s
}

// TestConnection 发送一条极简请求，用于验证 Base URL、API Key 与模型是否可用。
func (c *Client) TestConnection(ctx context.Context) (Result, error) {
	maxTokens := 16
	req := chatRequest{
		Model: c.Model,
		Messages: []Message{
			{Role: "user", Content: "Reply with OK only."},
		},
		MaxTokens: &maxTokens,
	}
	res, statusCode, rawErr, err := c.doChat(ctx, req)
	if err != nil {
		// 兼容部分模型要求 max_completion_tokens 而拒绝 max_tokens 的情况
		if statusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(rawErr), "max_tokens") {
			req.MaxTokens = nil
			res, _, _, err = c.doChat(ctx, req)
		}
		if err != nil {
			return Result{}, err
		}
	}
	res.Content = CleanCommitMessage(res.Content)
	return res, nil
}

func (c *Client) doChat(ctx context.Context, payload chatRequest) (Result, int, string, error) {
	endpoint := BuildChatCompletionsURL(c.BaseURL)
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Result{}, 0, "", fmt.Errorf("编码请求体失败: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return Result{}, 0, "", fmt.Errorf("创建 HTTP 请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return Result{}, 0, "", fmt.Errorf("请求大模型接口失败 (%s): %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return Result{}, resp.StatusCode, "", fmt.Errorf("读取大模型响应失败: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errDetail := extractAPIError(respBytes)
		hint := statusHint(resp.StatusCode)
		if hint != "" {
			return Result{}, resp.StatusCode, errDetail, fmt.Errorf("大模型接口返回 HTTP %d（%s）: %s", resp.StatusCode, hint, errDetail)
		}
		return Result{}, resp.StatusCode, errDetail, fmt.Errorf("大模型接口返回 HTTP %d: %s", resp.StatusCode, errDetail)
	}

	var parsed chatResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		snippet := string(respBytes)
		if len(snippet) > 200 {
			snippet = snippet[:200] + "..."
		}
		return Result{}, resp.StatusCode, snippet, fmt.Errorf("解析大模型 JSON 响应失败（请检查 Base URL 是否正确）: %w\n原始返回片段: %s", err, snippet)
	}

	if parsed.Error != nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return Result{}, resp.StatusCode, parsed.Error.Message, fmt.Errorf("大模型接口报错: %s", parsed.Error.Message)
	}

	if len(parsed.Choices) == 0 {
		return Result{}, resp.StatusCode, "", errors.New("大模型响应中未包含 choices 内容")
	}

	content := parsed.Choices[0].Message.Content
	if strings.TrimSpace(content) == "" {
		reason := parsed.Choices[0].FinishReason
		if reason != "" {
			return Result{}, resp.StatusCode, "", fmt.Errorf("大模型返回内容为空（finish_reason=%s）", reason)
		}
		return Result{}, resp.StatusCode, "", errors.New("大模型返回内容为空")
	}

	return Result{
		Content:          content,
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		TotalTokens:      parsed.Usage.TotalTokens,
	}, resp.StatusCode, "", nil
}

// CleanCommitMessage 清洗模型输出中的思考标签、Markdown 代码块与多余空白。
func CleanCommitMessage(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = thinkTagRegexp.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)

	// 剥离最外层的 Markdown 代码块 ```xxx ... ```
	if strings.HasPrefix(s, "```") {
		lines := strings.Split(s, "\n")
		if len(lines) >= 2 && strings.HasPrefix(strings.TrimSpace(lines[0]), "```") {
			end := len(lines) - 1
			for end > 0 && strings.TrimSpace(lines[end]) == "" {
				end--
			}
			if strings.TrimSpace(lines[end]) == "```" {
				s = strings.Join(lines[1:end], "\n")
			} else {
				s = strings.Join(lines[1:], "\n")
			}
		}
	}

	s = strings.TrimSpace(s)

	// 剥离单行首尾多余的反引号或双引号
	if !strings.Contains(s, "\n") && len(s) >= 2 {
		if (s[0] == '`' && s[len(s)-1] == '`') || (s[0] == '"' && s[len(s)-1] == '"') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}

	// 去掉每行末尾多余空格
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func extractAPIError(body []byte) string {
	var wrapped apiErrorWrapper
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Error != nil && strings.TrimSpace(wrapped.Error.Message) != "" {
		return strings.TrimSpace(wrapped.Error.Message)
	}
	text := strings.TrimSpace(string(body))
	if text == "" {
		return "空响应体"
	}
	if len(text) > 300 {
		return text[:300] + "..."
	}
	return text
}

func statusHint(code int) string {
	switch code {
	case http.StatusUnauthorized:
		return "认证失败，请检查 API Key"
	case http.StatusForbidden:
		return "无访问权限，请检查 API Key 或模型权限"
	case http.StatusNotFound:
		return "接口或模型不存在，请检查 Base URL（通常需含 /v1）与 Model 名称"
	case http.StatusTooManyRequests:
		return "请求频率受限或额度不足"
	default:
		if code >= 500 {
			return "服务端内部错误"
		}
		return ""
	}
}
