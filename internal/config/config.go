package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	AppName            = "git-ai-commit"
	ConfigFileName     = "config.json"
	ProjectConfigName  = ".git-ai-commit.json"
	DefaultBaseURL     = "https://api.openai.com/v1"
	DefaultModel       = "gpt-4o-mini"
	DefaultLanguage    = "zh"
	DefaultMaxDiff     = 12000
	DefaultTimeoutSec  = 60
	DefaultTemperature = 0.3
)

// Config 保存最终生效的运行时配置。
type Config struct {
	BaseURL      string  `json:"base_url"`
	APIKey       string  `json:"api_key"`
	Model        string  `json:"model"`
	Language     string  `json:"language"`
	MaxDiffChars int     `json:"max_diff_chars"`
	TimeoutSec   int     `json:"timeout_sec"`
	Temperature  float64 `json:"temperature"`
	OneLine      bool    `json:"one_line"`
	ExtraPrompt  string  `json:"extra_prompt"`
}

// FileConfig 使用指针区分“未配置”和“显式设置为零值”。
type FileConfig struct {
	BaseURL      *string  `json:"base_url,omitempty"`
	APIKey       *string  `json:"api_key,omitempty"`
	Model        *string  `json:"model,omitempty"`
	Language     *string  `json:"language,omitempty"`
	MaxDiffChars *int     `json:"max_diff_chars,omitempty"`
	TimeoutSec   *int     `json:"timeout_sec,omitempty"`
	Temperature  *float64 `json:"temperature,omitempty"`
	OneLine      *bool    `json:"one_line,omitempty"`
	ExtraPrompt  *string  `json:"extra_prompt,omitempty"`
}

// Overrides 表示来自命令行参数的临时覆盖项。
type Overrides struct {
	BaseURL      string
	APIKey       string
	Model        string
	Language     string
	MaxDiffChars int
	TimeoutSec   int
	OneLine      bool
	HasOneLine   bool
}

// LoadResult 保存加载后的配置与来源路径信息。
type LoadResult struct {
	Config            Config
	UserConfigPath    string
	UserConfigFound   bool
	ProjectConfigPath string
	ProjectFound      bool
}

// DefaultConfig 返回默认配置。
func DefaultConfig() Config {
	return Config{
		BaseURL:      DefaultBaseURL,
		APIKey:       "",
		Model:        DefaultModel,
		Language:     DefaultLanguage,
		MaxDiffChars: DefaultMaxDiff,
		TimeoutSec:   DefaultTimeoutSec,
		Temperature:  DefaultTemperature,
		OneLine:      false,
		ExtraPrompt:  "",
	}
}

// UserConfigPath 返回用户级配置文件路径（Windows 下位于 %APPDATA%\git-ai-commit\config.json）。
func UserConfigPath() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("GIT_AI_COMMIT_CONFIG")); custom != "" {
		return custom, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("无法获取用户配置目录: %w", err)
	}
	return filepath.Join(dir, AppName, ConfigFileName), nil
}

// Load 按以下优先级合并配置（后者覆盖前者）：
// 默认值 -> 用户全局配置 -> 仓库局部配置(.git-ai-commit.json) -> 环境变量 -> 命令行参数。
func Load(repoRoot string, overrides Overrides) (LoadResult, error) {
	res := LoadResult{
		Config: DefaultConfig(),
	}

	userPath, err := UserConfigPath()
	if err != nil {
		return res, err
	}
	res.UserConfigPath = userPath

	if fc, found, err := readFileConfig(userPath); err != nil {
		return res, fmt.Errorf("读取用户配置文件失败 (%s): %w", userPath, err)
	} else if found {
		res.UserConfigFound = true
		applyFileConfig(&res.Config, fc)
	}

	if strings.TrimSpace(repoRoot) != "" {
		projectPath := filepath.Join(repoRoot, ProjectConfigName)
		res.ProjectConfigPath = projectPath
		if fc, found, err := readFileConfig(projectPath); err != nil {
			return res, fmt.Errorf("读取项目配置文件失败 (%s): %w", projectPath, err)
		} else if found {
			res.ProjectFound = true
			applyFileConfig(&res.Config, fc)
		}
	}

	applyEnv(&res.Config)
	applyOverrides(&res.Config, overrides)
	normalize(&res.Config)

	return res, nil
}

// LoadUserFile 读取用户级配置文件内容；如果文件不存在则返回默认配置。
func LoadUserFile() (Config, string, bool, error) {
	cfg := DefaultConfig()
	path, err := UserConfigPath()
	if err != nil {
		return cfg, "", false, err
	}
	fc, found, err := readFileConfig(path)
	if err != nil {
		return cfg, path, false, err
	}
	if found {
		applyFileConfig(&cfg, fc)
	}
	normalize(&cfg)
	return cfg, path, found, nil
}

// SaveUserFile 将配置写入用户级配置文件。
func SaveUserFile(cfg Config) (string, error) {
	path, err := UserConfigPath()
	if err != nil {
		return "", err
	}
	normalize(&cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return path, fmt.Errorf("创建配置目录失败: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return path, fmt.Errorf("序列化配置失败: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return path, fmt.Errorf("写入配置文件失败: %w", err)
	}
	return path, nil
}

// SetKey 修改单个配置项并校验合法性。
func SetKey(cfg *Config, key, value string) error {
	k := strings.ToLower(strings.TrimSpace(key))
	v := strings.TrimSpace(value)

	switch k {
	case "base-url", "base_url", "baseurl", "url":
		if v == "" {
			return errors.New("base-url 不能为空")
		}
		if _, err := validateURL(v); err != nil {
			return err
		}
		cfg.BaseURL = strings.TrimRight(v, "/")
	case "api-key", "api_key", "apikey", "key":
		cfg.APIKey = v
	case "model":
		if v == "" {
			return errors.New("model 不能为空")
		}
		cfg.Model = v
	case "lang", "language":
		lang, err := NormalizeLanguage(v)
		if err != nil {
			return err
		}
		cfg.Language = lang
	case "max-diff", "max_diff", "max-diff-chars", "max_diff_chars":
		n, err := strconv.Atoi(v)
		if err != nil || n < 500 {
			return errors.New("max-diff 必须是大于等于 500 的整数")
		}
		cfg.MaxDiffChars = n
	case "timeout", "timeout-sec", "timeout_sec":
		n, err := strconv.Atoi(v)
		if err != nil || n < 5 {
			return errors.New("timeout 必须是大于等于 5 的整数（秒）")
		}
		cfg.TimeoutSec = n
	case "temperature", "temp":
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 || f > 2 {
			return errors.New("temperature 必须是 0 到 2 之间的数字")
		}
		cfg.Temperature = f
	case "one-line", "one_line", "oneline":
		b, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("one-line 必须是 true 或 false")
		}
		cfg.OneLine = b
	case "extra-prompt", "extra_prompt":
		cfg.ExtraPrompt = v
	default:
		return fmt.Errorf("未知配置项 %q，支持: base-url, api-key, model, lang, max-diff, timeout, temperature, one-line, extra-prompt", key)
	}
	return nil
}

// Validate 检查配置是否满足调用大模型的基本要求。
func (c Config) Validate() error {
	if strings.TrimSpace(c.BaseURL) == "" {
		return errors.New("未配置 Base URL，请先运行 `git-ai-commit config init` 或设置环境变量 OPENAI_BASE_URL")
	}
	u, err := validateURL(c.BaseURL)
	if err != nil {
		return err
	}
	if strings.TrimSpace(c.Model) == "" {
		return errors.New("未配置模型名称，请先运行 `git-ai-commit config init` 或通过 --model 指定")
	}
	if strings.TrimSpace(c.APIKey) == "" && !isLocalHost(u.Hostname()) {
		return errors.New("未配置 API Key，请运行 `git-ai-commit config init`、`git-ai-commit config set api-key <KEY>` 或设置环境变量 OPENAI_API_KEY")
	}
	if _, err := NormalizeLanguage(c.Language); err != nil {
		return err
	}
	return nil
}

// MaskAPIKey 对 API Key 做脱敏展示。
func MaskAPIKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return "(未设置)"
	}
	if len(k) <= 8 {
		return strings.Repeat("*", len(k))
	}
	return k[:4] + strings.Repeat("*", len(k)-8) + k[len(k)-4:]
}

// NormalizeLanguage 规范化语言选项。
func NormalizeLanguage(lang string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "", "zh", "zh-cn", "cn", "chinese", "中文":
		return "zh", nil
	case "en", "en-us", "english", "英文":
		return "en", nil
	default:
		return "", fmt.Errorf("不支持的语言 %q，目前支持 zh 或 en", lang)
	}
}

func readFileConfig(path string) (FileConfig, bool, error) {
	var fc FileConfig
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fc, false, nil
		}
		return fc, false, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return fc, true, nil
	}
	if err := json.Unmarshal(data, &fc); err != nil {
		return fc, true, fmt.Errorf("JSON 格式错误: %w", err)
	}
	return fc, true, nil
}

func applyFileConfig(dst *Config, fc FileConfig) {
	if fc.BaseURL != nil && strings.TrimSpace(*fc.BaseURL) != "" {
		dst.BaseURL = strings.TrimSpace(*fc.BaseURL)
	}
	if fc.APIKey != nil {
		dst.APIKey = strings.TrimSpace(*fc.APIKey)
	}
	if fc.Model != nil && strings.TrimSpace(*fc.Model) != "" {
		dst.Model = strings.TrimSpace(*fc.Model)
	}
	if fc.Language != nil && strings.TrimSpace(*fc.Language) != "" {
		dst.Language = strings.TrimSpace(*fc.Language)
	}
	if fc.MaxDiffChars != nil && *fc.MaxDiffChars > 0 {
		dst.MaxDiffChars = *fc.MaxDiffChars
	}
	if fc.TimeoutSec != nil && *fc.TimeoutSec > 0 {
		dst.TimeoutSec = *fc.TimeoutSec
	}
	if fc.Temperature != nil && *fc.Temperature >= 0 {
		dst.Temperature = *fc.Temperature
	}
	if fc.OneLine != nil {
		dst.OneLine = *fc.OneLine
	}
	if fc.ExtraPrompt != nil {
		dst.ExtraPrompt = strings.TrimSpace(*fc.ExtraPrompt)
	}
}

func applyEnv(dst *Config) {
	if v := firstNonEmptyEnv("GIT_AI_COMMIT_BASE_URL", "OPENAI_BASE_URL", "OPENAI_API_BASE"); v != "" {
		dst.BaseURL = v
	}
	if v := firstNonEmptyEnv("GIT_AI_COMMIT_API_KEY", "OPENAI_API_KEY"); v != "" {
		dst.APIKey = v
	}
	if v := firstNonEmptyEnv("GIT_AI_COMMIT_MODEL", "OPENAI_MODEL"); v != "" {
		dst.Model = v
	}
	if v := firstNonEmptyEnv("GIT_AI_COMMIT_LANG"); v != "" {
		dst.Language = v
	}
	if v := firstNonEmptyEnv("GIT_AI_COMMIT_MAX_DIFF"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 500 {
			dst.MaxDiffChars = n
		}
	}
	if v := firstNonEmptyEnv("GIT_AI_COMMIT_TIMEOUT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 5 {
			dst.TimeoutSec = n
		}
	}
}

func applyOverrides(dst *Config, o Overrides) {
	if v := strings.TrimSpace(o.BaseURL); v != "" {
		dst.BaseURL = v
	}
	if v := strings.TrimSpace(o.APIKey); v != "" {
		dst.APIKey = v
	}
	if v := strings.TrimSpace(o.Model); v != "" {
		dst.Model = v
	}
	if v := strings.TrimSpace(o.Language); v != "" {
		dst.Language = v
	}
	if o.MaxDiffChars > 0 {
		dst.MaxDiffChars = o.MaxDiffChars
	}
	if o.TimeoutSec > 0 {
		dst.TimeoutSec = o.TimeoutSec
	}
	if o.HasOneLine {
		dst.OneLine = o.OneLine
	}
}

func normalize(cfg *Config) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.Model = strings.TrimSpace(cfg.Model)
	if lang, err := NormalizeLanguage(cfg.Language); err == nil {
		cfg.Language = lang
	}
	if cfg.MaxDiffChars <= 0 {
		cfg.MaxDiffChars = DefaultMaxDiff
	}
	if cfg.TimeoutSec <= 0 {
		cfg.TimeoutSec = DefaultTimeoutSec
	}
	if cfg.Temperature < 0 || cfg.Temperature > 2 {
		cfg.Temperature = DefaultTemperature
	}
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func validateURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("无效的 Base URL %q，需要包含 http:// 或 https:// 以及有效主机名", raw)
	}
	return u, nil
}

func isLocalHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}
