package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadPrecedence(t *testing.T) {
	tmpDir := t.TempDir()
	userCfgPath := filepath.Join(tmpDir, "user-config.json")
	repoDir := filepath.Join(tmpDir, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	projectCfgPath := filepath.Join(repoDir, ProjectConfigName)

	// 1. 用户配置
	if err := os.WriteFile(userCfgPath, []byte(`{
		"base_url": "https://user.example.com/v1",
		"api_key": "sk-user-key",
		"model": "user-model",
		"language": "en",
		"one_line": true
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. 项目配置覆盖 model 和 one_line=false
	if err := os.WriteFile(projectCfgPath, []byte(`{
		"model": "project-model",
		"one_line": false
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GIT_AI_COMMIT_CONFIG", userCfgPath)
	t.Setenv("GIT_AI_COMMIT_BASE_URL", "https://env.example.com/v1/")
	t.Setenv("GIT_AI_COMMIT_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("GIT_AI_COMMIT_MODEL", "")
	t.Setenv("OPENAI_MODEL", "")
	t.Setenv("GIT_AI_COMMIT_LANG", "")

	res, err := Load(repoDir, Overrides{
		Model: "cli-model",
	})
	if err != nil {
		t.Fatalf("Load 返回错误: %v", err)
	}

	if res.Config.BaseURL != "https://env.example.com/v1" {
		t.Errorf("BaseURL 期望来自环境变量并去除尾斜杠，实际: %q", res.Config.BaseURL)
	}
	if res.Config.APIKey != "sk-user-key" {
		t.Errorf("APIKey 期望继承用户配置，实际: %q", res.Config.APIKey)
	}
	if res.Config.Model != "cli-model" {
		t.Errorf("Model 期望来自命令行覆盖，实际: %q", res.Config.Model)
	}
	if res.Config.Language != "en" {
		t.Errorf("Language 期望继承用户配置 en，实际: %q", res.Config.Language)
	}
	if res.Config.OneLine != false {
		t.Errorf("OneLine 期望被项目配置显式覆盖为 false，实际: %v", res.Config.OneLine)
	}
}

func TestValidateLocalhostAllowsEmptyAPIKey(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BaseURL = "http://localhost:11434/v1"
	cfg.APIKey = ""
	cfg.Model = "qwen2.5-coder:7b"

	if err := cfg.Validate(); err != nil {
		t.Fatalf("本地 Ollama 地址允许空 API Key，不应报错: %v", err)
	}

	cfg.BaseURL = "https://api.deepseek.com/v1"
	if err := cfg.Validate(); err == nil {
		t.Fatal("远程地址缺少 API Key 时应返回校验错误")
	}
}

func TestMaskAPIKey(t *testing.T) {
	if got := MaskAPIKey(""); got != "(未设置)" {
		t.Errorf("空 key 期望 (未设置)，实际 %q", got)
	}
	if got := MaskAPIKey("short"); got != "*****" {
		t.Errorf("短 key 期望 *****，实际 %q", got)
	}
	if got := MaskAPIKey("sk-1234567890abcd"); got != "sk-1*********abcd" {
		t.Errorf("长 key 脱敏结果不符: %q", got)
	}
}

func TestSetKey(t *testing.T) {
	cfg := DefaultConfig()
	if err := SetKey(&cfg, "base-url", "https://api.deepseek.com/v1/"); err != nil {
		t.Fatal(err)
	}
	if cfg.BaseURL != "https://api.deepseek.com/v1" {
		t.Errorf("unexpected BaseURL: %q", cfg.BaseURL)
	}
	if err := SetKey(&cfg, "lang", "english"); err != nil {
		t.Fatal(err)
	}
	if cfg.Language != "en" {
		t.Errorf("unexpected Language: %q", cfg.Language)
	}
	if err := SetKey(&cfg, "base-url", "not-a-url"); err == nil {
		t.Error("无效 URL 应返回错误")
	}
}
