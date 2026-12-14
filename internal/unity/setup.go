package unity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"git-ai-commit/internal/gitutil"
)

// SetupOptions 控制 Unity CLI 一键配置的行为。
type SetupOptions struct {
	FixProjectSettings bool `json:"fix_project_settings"`
}

// SetupStep 记录一键配置过程中的单个步骤结果。
type SetupStep struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail"`
	Warning string `json:"warning,omitempty"`
}

// SetupResult 返回一键配置的完整执行摘要与最新探测状态。
type SetupResult struct {
	OK       bool        `json:"ok"`
	Steps    []SetupStep `json:"steps"`
	Warnings []string    `json:"warnings,omitempty"`
	Status   Status      `json:"status"`
}

// SetupWithCLI 使用 Unity CLI 一键完成仓库局部 Git Smart Merge 配置并顺带修复 ProjectSettings。
func SetupWithCLI(ctx context.Context, repo *gitutil.Repo, opts SetupOptions) (SetupResult, error) {
	var res SetupResult
	if repo == nil {
		return res, errors.New("未提供有效的 Git 仓库")
	}

	st := Detect(ctx, repo)
	if !st.IsUnityProject {
		return res, errors.New("当前仓库未检测到 Unity 工程目录（需包含 Assets 与 ProjectSettings）")
	}
	if !st.CLIInstalled || st.CLIPath == "" {
		return res, errors.New("未检测到 Unity CLI（unity），请先安装 Unity CLI 或按分步引导手动配置")
	}

	repoRoot, err := repo.Root()
	if err != nil {
		return res, err
	}
	repoRoot = filepath.Clean(filepath.FromSlash(repoRoot))

	// 步骤 1：运行官方 `unity vcs merge-setup`
	cliArgs := []string{"vcs", "merge-setup", "--non-interactive", "--format", "json", "--no-banner"}
	if st.ProjectRelPath != "" && st.ProjectRelPath != "." {
		cliArgs = append(cliArgs, "--project-path", st.ProjectRoot)
	}
	// 如果项目版本未精确安装但找到了兼容版本，显式传入 --editor-version 避免 CLI 找不到精确版本报错
	if st.MatchedEditorVersion != "" && !strings.EqualFold(st.MatchedEditorVersion, st.EditorVersion) {
		cliArgs = append(cliArgs, "--editor-version", st.MatchedEditorVersion)
	}

	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, st.CLIPath, cliArgs...)
	cmd.Dir = st.ProjectRoot
	configureHiddenCmd(cmd)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	cliErr := cmd.Run()
	if cliErr != nil {
		// 如果带有测试合并的默认执行失败，记录警告并继续用已定位的 UnityYAMLMerge 补齐仓库局部配置
		detail := firstNonEmptyLine(errBuf.String())
		if detail == "" {
			detail = firstNonEmptyLine(outBuf.String())
		}
		if detail == "" {
			detail = cliErr.Error()
		}
		res.Steps = append(res.Steps, SetupStep{
			Name:    "unity vcs merge-setup",
			OK:      false,
			Detail:  "官方 CLI merge-setup 返回非零状态，已回退至 Gix 本地配置补齐",
			Warning: detail,
		})
		res.Warnings = append(res.Warnings, "unity vcs merge-setup 未完全通过："+detail)
	} else {
		res.Steps = append(res.Steps, SetupStep{
			Name:   "unity vcs merge-setup",
			OK:     true,
			Detail: "已通过 Unity CLI 自动配置合并驱动并完成验证",
		})
	}

	// 重新探测一次，获取 merge-setup 可能写入的新路径
	midStatus := Detect(ctx, repo)
	ymPath := midStatus.YAMLMergePath
	if ymPath == "" {
		ymPath = st.YAMLMergePath
	}
	if ymPath == "" {
		res.Status = midStatus
		return res, errors.New("未能在本机定位到 UnityYAMLMerge 可执行文件，请确认已通过 Unity Hub 安装对应版本的 Unity Editor")
	}

	// 步骤 2：确保仓库局部 .git/config 完整写入 merge driver 与 mergetool（不污染全局 ~/.gitconfig）
	slashYM := filepath.ToSlash(filepath.Clean(ymPath))
	driverCmd := fmt.Sprintf("'%s' merge -h -p --force --fallback none %%O %%B %%A %%A", slashYM)
	mergetoolCmd := fmt.Sprintf("'%s' merge -p \"$BASE\" \"$REMOTE\" \"$LOCAL\" \"$MERGED\"", slashYM)

	cfgPairs := [][2]string{
		{"merge.unityyamlmerge.name", "Unity Smart Merge"},
		{"merge.unityyamlmerge.driver", driverCmd},
		{"merge.unityyamlmerge.recursive", "binary"},
		{"merge.tool", "unityyamlmerge"},
		{"mergetool.unityyamlmerge.trustExitCode", "false"},
		{"mergetool.unityyamlmerge.cmd", mergetoolCmd},
	}
	for _, kv := range cfgPairs {
		if serr := repo.ConfigSetLocal(kv[0], kv[1]); serr != nil {
			res.Status = Detect(ctx, repo)
			return res, serr
		}
	}
	res.Steps = append(res.Steps, SetupStep{
		Name:   "仓库局部 Git 配置 (.git/config)",
		OK:     true,
		Detail: fmt.Sprintf("已写入仓库局部 merge.unityyamlmerge 驱动与 mergetool（%s）", slashYM),
	})

	// 步骤 3：确保 .gitattributes 包含 *.unity 与 *.prefab 路由规则
	attrChanged, attrErr := ensureGitAttributes(repoRoot)
	if attrErr != nil {
		res.Status = Detect(ctx, repo)
		return res, attrErr
	}
	attrDetail := ".gitattributes 已包含 *.unity 与 *.prefab 智能合并规则"
	if attrChanged {
		attrDetail = "已向仓库根目录 .gitattributes 追加 *.unity 与 *.prefab 路由规则"
	}
	res.Steps = append(res.Steps, SetupStep{
		Name:   ".gitattributes 路由规则",
		OK:     true,
		Detail: attrDetail,
	})

	// 步骤 4：顺带修复 ProjectSettings（Force Text & Visible Meta Files）
	if opts.FixProjectSettings {
		ftStep, ftWarn, fterr := ensureForceText(st.ProjectRoot, st.SerializationMode)
		if fterr != nil {
			res.Steps = append(res.Steps, SetupStep{
				Name:    "Asset Serialization (Force Text)",
				OK:      false,
				Detail:  fterr.Error(),
				Warning: "请手动在 Unity 中进入 Edit > Project Settings > Editor 将 Asset Serialization 设为 Force Text",
			})
			res.Warnings = append(res.Warnings, fterr.Error())
		} else {
			res.Steps = append(res.Steps, ftStep)
			if ftWarn != "" {
				res.Warnings = append(res.Warnings, ftWarn)
			}
		}

		vmStep, vmerr := ensureVisibleMetaFiles(st.ProjectRoot)
		if vmerr != nil {
			res.Steps = append(res.Steps, SetupStep{
				Name:    "Version Control (Visible Meta Files)",
				OK:      false,
				Detail:  vmerr.Error(),
				Warning: "请手动在 Unity 中确认 Version Control 模式为 Visible Meta Files",
			})
			res.Warnings = append(res.Warnings, vmerr.Error())
		} else {
			res.Steps = append(res.Steps, vmStep)
		}
	}

	res.Status = Detect(ctx, repo)
	res.OK = res.Status.Ready
	return res, nil
}

func ensureGitAttributes(repoRoot string) (bool, error) {
	attrPath := filepath.Join(repoRoot, ".gitattributes")
	var content string
	if data, err := os.ReadFile(attrPath); err == nil {
		content = string(data)
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("读取 .gitattributes 失败: %w", err)
	}

	eol := "\n"
	if strings.Contains(content, "\r\n") {
		eol = "\r\n"
	}
	lf := strings.ReplaceAll(content, "\r\n", "\n")

	hasUnity := false
	hasPrefab := false
	for _, rawLine := range strings.Split(lf, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hasAttr := false
		for _, f := range fields[1:] {
			if strings.EqualFold(f, "merge=unityyamlmerge") {
				hasAttr = true
				break
			}
		}
		if !hasAttr {
			continue
		}
		pat := strings.ToLower(fields[0])
		if pat == "*.unity" || strings.HasSuffix(pat, "/*.unity") {
			hasUnity = true
		}
		if pat == "*.prefab" || strings.HasSuffix(pat, "/*.prefab") {
			hasPrefab = true
		}
	}

	if hasUnity && hasPrefab {
		return false, nil
	}

	var toAppend []string
	if strings.TrimSpace(lf) != "" && !strings.HasSuffix(lf, "\n") {
		lf += "\n"
	}
	if !strings.Contains(lf, "# Unity Smart Merge") {
		toAppend = append(toAppend, "# Unity Smart Merge (UnityYAMLMerge)")
	}
	if !hasUnity {
		toAppend = append(toAppend, "*.unity text merge=unityyamlmerge")
	}
	if !hasPrefab {
		toAppend = append(toAppend, "*.prefab text merge=unityyamlmerge")
	}

	if strings.TrimSpace(lf) != "" && !strings.HasSuffix(lf, "\n\n") {
		lf += "\n"
	}
	lf += strings.Join(toAppend, "\n") + "\n"
	finalText := lf
	if eol == "\r\n" {
		finalText = strings.ReplaceAll(lf, "\n", "\r\n")
	}
	if err := os.WriteFile(attrPath, []byte(finalText), 0o644); err != nil {
		return false, fmt.Errorf("写入 .gitattributes 失败: %w", err)
	}
	return true, nil
}

func ensureForceText(projRoot, prevMode string) (SetupStep, string, error) {
	p := filepath.Join(projRoot, "ProjectSettings", "EditorSettings.asset")
	raw, err := os.ReadFile(p)
	if err != nil {
		return SetupStep{}, "", fmt.Errorf("读取 EditorSettings.asset 失败: %w", err)
	}
	if isBinaryBytes(raw) {
		return SetupStep{}, "", errors.New("EditorSettings.asset 当前为二进制格式，请在 Unity 编辑器中手动切换为 Force Text")
	}

	text := string(raw)
	re := regexp.MustCompile(`(?m)^([ \t]*m_SerializationMode:[ \t]*)(\d+)([ \t]*\r?)$`)
	m := re.FindStringSubmatch(text)
	if len(m) != 4 {
		return SetupStep{}, "", errors.New("未在 EditorSettings.asset 中找到 m_SerializationMode 字段")
	}
	if m[2] == "2" {
		return SetupStep{
			Name:   "Asset Serialization (Force Text)",
			OK:     true,
			Detail: "ProjectSettings/EditorSettings.asset 已是 Force Text",
		}, "", nil
	}

	updated := re.ReplaceAllString(text, "${1}2${3}")
	if err := os.WriteFile(p, []byte(updated), 0o644); err != nil {
		return SetupStep{}, "", fmt.Errorf("写入 EditorSettings.asset 失败: %w", err)
	}
	warn := fmt.Sprintf("已将 m_SerializationMode 从 %s 修改为 Force Text（2）。若仓库中已有旧版二进制场景/预制件，建议在 Unity 中打开并保存一次以触发重序列化。", prevMode)
	return SetupStep{
		Name:    "Asset Serialization (Force Text)",
		OK:      true,
		Detail:  "已自动将 ProjectSettings/EditorSettings.asset 更新为 Force Text (2)",
		Warning: warn,
	}, warn, nil
}

func ensureVisibleMetaFiles(projRoot string) (SetupStep, error) {
	p := filepath.Join(projRoot, "ProjectSettings", "VersionControlSettings.asset")
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return SetupStep{
				Name:   "Version Control (Visible Meta Files)",
				OK:     true,
				Detail: "未发现 VersionControlSettings.asset（旧版 Unity 配置或默认可见 Meta）",
			}, nil
		}
		return SetupStep{}, fmt.Errorf("读取 VersionControlSettings.asset 失败: %w", err)
	}
	if isBinaryBytes(raw) {
		return SetupStep{}, errors.New("VersionControlSettings.asset 当前为二进制格式，请在 Unity 中手动设置为 Visible Meta Files")
	}

	text := string(raw)
	re := regexp.MustCompile(`(?m)^([ \t]*m_Mode:[ \t]*)(.+?)([ \t]*\r?)$`)
	m := re.FindStringSubmatch(text)
	if len(m) != 4 {
		return SetupStep{
			Name:   "Version Control (Visible Meta Files)",
			OK:     true,
			Detail: "VersionControlSettings.asset 无需修改",
		}, nil
	}
	cur := strings.Trim(strings.TrimSpace(m[2]), `"'`)
	if strings.EqualFold(cur, "Visible Meta Files") {
		return SetupStep{
			Name:   "Version Control (Visible Meta Files)",
			OK:     true,
			Detail: "ProjectSettings/VersionControlSettings.asset 已是 Visible Meta Files",
		}, nil
	}

	updated := re.ReplaceAllString(text, "${1}Visible Meta Files${3}")
	if err := os.WriteFile(p, []byte(updated), 0o644); err != nil {
		return SetupStep{}, fmt.Errorf("写入 VersionControlSettings.asset 失败: %w", err)
	}
	return SetupStep{
		Name:   "Version Control (Visible Meta Files)",
		OK:     true,
		Detail: fmt.Sprintf("已自动将 VersionControlSettings.asset 的 m_Mode 从 %s 更新为 Visible Meta Files", cur),
	}, nil
}

func isBinaryBytes(data []byte) bool {
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	return bytes.IndexByte(data[:limit], 0) >= 0
}
