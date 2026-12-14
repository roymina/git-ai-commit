package unity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"git-ai-commit/internal/gitutil"
)

// CheckItem 描述单条 Unity 智能合并体检状态。
type CheckItem struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail"`
	Warning string `json:"warning,omitempty"`
}

// ManualGuide 为未安装 Unity CLI 的用户提供清晰可复制的分步配置指引。
type ManualGuide struct {
	InstallCLICommand string `json:"install_cli_command"`
	GitAttributesText string `json:"gitattributes_text"`
	GitConfigText     string `json:"git_config_text"`
	MergetoolCommand  string `json:"mergetool_command"`
	Note              string `json:"note"`
}

// Status 汇总当前 Git 仓库的 Unity 工程探测、工具链及 Smart Merge 配置状态。
type Status struct {
	IsUnityProject       bool        `json:"is_unity_project"`
	ProjectRoot          string      `json:"project_root,omitempty"`
	ProjectRelPath       string      `json:"project_rel_path,omitempty"`
	EditorVersion        string      `json:"editor_version,omitempty"`
	EditorShortVersion   string      `json:"editor_short_version,omitempty"`
	CLIInstalled         bool        `json:"cli_installed"`
	CLIPath              string      `json:"cli_path,omitempty"`
	CLIVersion           string      `json:"cli_version,omitempty"`
	YAMLMergePath        string      `json:"yaml_merge_path,omitempty"`
	YAMLMergeSource      string      `json:"yaml_merge_source,omitempty"`
	MatchedEditorVersion string      `json:"matched_editor_version,omitempty"`
	ForceText            bool        `json:"force_text"`
	SerializationMode    string      `json:"serialization_mode,omitempty"`
	VisibleMetaFiles     bool        `json:"visible_meta_files"`
	VCSMode              string      `json:"vcs_mode,omitempty"`
	GitAttributesReady   bool        `json:"gitattributes_ready"`
	MergeDriverReady     bool        `json:"merge_driver_ready"`
	MergetoolReady       bool        `json:"mergetool_ready"`
	Ready                bool        `json:"ready"`
	Checks               []CheckItem `json:"checks,omitempty"`
	ManualGuide          ManualGuide `json:"manual_guide"`
}

type editorCandidate struct {
	Version       string
	YAMLMergePath string
	Source        string
}

var (
	reEditorVersion     = regexp.MustCompile(`(?m)^\s*m_EditorVersion:\s*(\S+)`)
	reSerializationMode = regexp.MustCompile(`(?m)^\s*m_SerializationMode:\s*(\d+)`)
	reVCSMode           = regexp.MustCompile(`(?m)^\s*m_Mode:\s*(.+?)\s*$`)
	reVersionParts      = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)
)

// Detect 探测当前仓库是否为 Unity 工程，并检查 Unity CLI、UnityYAMLMerge 及 Smart Merge 配置状态。
func Detect(ctx context.Context, repo *gitutil.Repo) Status {
	var st Status
	if repo == nil {
		return st
	}
	repoRoot, err := repo.Root()
	if err != nil {
		return st
	}
	repoRoot = filepath.Clean(filepath.FromSlash(repoRoot))

	projRoot, relPath, found := findUnityProjectRoot(repoRoot)
	if !found {
		return st
	}
	st.IsUnityProject = true
	st.ProjectRoot = projRoot
	st.ProjectRelPath = relPath

	// 1. 解析 ProjectSettings
	st.EditorVersion = readProjectVersion(projRoot)
	st.EditorShortVersion = shortEditorVersion(st.EditorVersion)
	st.SerializationMode, st.ForceText = readSerializationMode(projRoot)
	st.VCSMode, st.VisibleMetaFiles = readVCSMode(projRoot)

	// 2. 检查 .gitattributes 与 Git 配置
	st.GitAttributesReady = checkGitAttributes(repoRoot, projRoot)
	driverVal, hasDriver := repo.ConfigGet("merge.unityyamlmerge.driver")
	mergetoolCmd, hasMergetool := repo.ConfigGet("mergetool.unityyamlmerge.cmd")

	driverExe := extractExecutablePath(driverVal)
	mergetoolExe := extractExecutablePath(mergetoolCmd)

	if hasDriver && driverExe != "" && fileExists(driverExe) && strings.Contains(driverVal, "--force") {
		st.MergeDriverReady = true
	}
	if hasMergetool && mergetoolExe != "" && fileExists(mergetoolExe) {
		st.MergetoolReady = true
	}

	// 3. 探测 Unity CLI
	st.CLIPath, st.CLIVersion, st.CLIInstalled = detectUnityCLI(ctx)

	// 4. 定位 UnityYAMLMerge 可执行文件
	locateYAMLMerge(ctx, &st, driverExe, mergetoolExe)

	// 5. 计算总体就绪状态（若已配置 merge driver 但存在缺陷如缺少 --force，则不视为就绪）
	driverBroken := hasDriver && !st.MergeDriverReady
	st.Ready = st.ForceText &&
		st.YAMLMergePath != "" &&
		!driverBroken &&
		((st.MergeDriverReady && st.GitAttributesReady) || st.MergetoolReady)

	// 6. 组装逐项体检结果
	st.Checks = buildChecks(st, hasDriver, driverExe, hasMergetool, mergetoolExe)
	st.ManualGuide = buildManualGuide(st)
	return st
}

// ClassifyAsset 判断仓库相对路径是否为 Unity YAML 可智能合并资产。
func ClassifyAsset(relPath, projectRelPath string) (bool, string, string) {
	norm := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(relPath)), "./")
	if norm == "" || norm == "." {
		return false, "", ""
	}
	projRel := strings.Trim(filepath.ToSlash(strings.TrimSpace(projectRelPath)), "/")
	sub := norm
	if projRel != "" && projRel != "." {
		prefix := projRel + "/"
		if !strings.HasPrefix(strings.ToLower(norm), strings.ToLower(prefix)) {
			return false, "", ""
		}
		sub = norm[len(prefix):]
	}

	lowerSub := strings.ToLower(sub)
	// 排除 .meta 与 ProjectSettings 下的纯配置文件
	if strings.HasSuffix(lowerSub, ".meta") || strings.HasPrefix(lowerSub, "projectsettings/") {
		return false, "", ""
	}

	ext := strings.ToLower(filepath.Ext(lowerSub))
	switch ext {
	case ".unity":
		return true, "scene", "Unity 场景"
	case ".prefab":
		return true, "prefab", "Unity 预制件"
	case ".mat":
		return true, "material", "Unity 材质"
	case ".controller", ".overridecontroller":
		return true, "animator", "Unity 动画控制器"
	case ".anim":
		return true, "animation", "Unity 动画"
	case ".playable":
		return true, "playable", "Unity Timeline"
	case ".physicmaterial", ".physicsmaterial2d":
		return true, "physics", "Unity 物理材质"
	case ".lighting", ".guiskin", ".fontsettings":
		return true, "asset", "Unity 资产"
	default:
		return false, "", ""
	}
}

func findUnityProjectRoot(repoRoot string) (string, string, bool) {
	if isUnityProjectDir(repoRoot) {
		return repoRoot, ".", true
	}
	entries, err := os.ReadDir(repoRoot)
	if err != nil {
		return "", "", false
	}
	skipDirs := map[string]bool{
		".git": true, ".github": true, ".vscode": true, ".idea": true, ".agents": true,
		"node_modules": true, "library": true, "temp": true, "logs": true,
		"obj": true, "bin": true, "build": true, "builds": true, "dist": true,
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || skipDirs[strings.ToLower(name)] {
			continue
		}
		cand := filepath.Join(repoRoot, name)
		if isUnityProjectDir(cand) {
			return cand, filepath.ToSlash(name), true
		}
	}
	return "", "", false
}

func isUnityProjectDir(dir string) bool {
	assetsInfo, err := os.Stat(filepath.Join(dir, "Assets"))
	if err != nil || !assetsInfo.IsDir() {
		return false
	}
	psDir := filepath.Join(dir, "ProjectSettings")
	psInfo, err := os.Stat(psDir)
	if err != nil || !psInfo.IsDir() {
		return false
	}
	return fileExists(filepath.Join(psDir, "ProjectVersion.txt")) ||
		fileExists(filepath.Join(psDir, "EditorSettings.asset"))
}

func readProjectVersion(projRoot string) string {
	data, err := os.ReadFile(filepath.Join(projRoot, "ProjectSettings", "ProjectVersion.txt"))
	if err != nil {
		return ""
	}
	if m := reEditorVersion.FindSubmatch(data); len(m) == 2 {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

func shortEditorVersion(ver string) string {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return ""
	}
	parts := strings.Split(ver, ".")
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return ver
}

func readSerializationMode(projRoot string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(projRoot, "ProjectSettings", "EditorSettings.asset"))
	if err != nil {
		return "未检测到", false
	}
	m := reSerializationMode.FindSubmatch(data)
	if len(m) != 2 {
		return "未知", false
	}
	switch string(m[1]) {
	case "0":
		return "Mixed", false
	case "1":
		return "Force Binary", false
	case "2":
		return "Force Text", true
	default:
		return "Mode " + string(m[1]), false
	}
}

func readVCSMode(projRoot string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(projRoot, "ProjectSettings", "VersionControlSettings.asset"))
	if err != nil {
		// 较老版本 Unity 将 m_ExternalVersionControlSupport 存在 EditorSettings.asset 中
		edData, eerr := os.ReadFile(filepath.Join(projRoot, "ProjectSettings", "EditorSettings.asset"))
		if eerr == nil {
			reLegacy := regexp.MustCompile(`(?m)^\s*m_ExternalVersionControlSupport:\s*(.+?)\s*$`)
			if m := reLegacy.FindSubmatch(edData); len(m) == 2 {
				mode := strings.Trim(strings.TrimSpace(string(m[1])), `"'`)
				return mode, strings.EqualFold(mode, "Visible Meta Files")
			}
		}
		return "未检测到", false
	}
	if m := reVCSMode.FindSubmatch(data); len(m) == 2 {
		mode := strings.Trim(strings.TrimSpace(string(m[1])), `"'`)
		return mode, strings.EqualFold(mode, "Visible Meta Files")
	}
	return "未知", false
}

func checkGitAttributes(repoRoot, projRoot string) bool {
	paths := []string{filepath.Join(repoRoot, ".gitattributes")}
	if filepath.Clean(projRoot) != filepath.Clean(repoRoot) {
		paths = append(paths, filepath.Join(projRoot, ".gitattributes"))
	}
	hasUnity := false
	hasPrefab := false
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, rawLine := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			pat := strings.ToLower(fields[0])
			hasMergeAttr := false
			for _, attr := range fields[1:] {
				if strings.EqualFold(attr, "merge=unityyamlmerge") {
					hasMergeAttr = true
					break
				}
			}
			if !hasMergeAttr {
				continue
			}
			if pat == "*.unity" || strings.HasSuffix(pat, "/*.unity") {
				hasUnity = true
			}
			if pat == "*.prefab" || strings.HasSuffix(pat, "/*.prefab") {
				hasPrefab = true
			}
		}
	}
	return hasUnity && hasPrefab
}

func detectUnityCLI(ctx context.Context) (string, string, bool) {
	cliPath, err := exec.LookPath("unity")
	if err != nil && runtime.GOOS == "windows" {
		if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
			cand := filepath.Join(localApp, "Unity", "bin", "unity.exe")
			if fileExists(cand) {
				cliPath = cand
				err = nil
			}
		}
	}
	if err != nil || cliPath == "" {
		return "", "", false
	}

	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, cliPath, "--version", "--no-banner")
	configureHiddenCmd(cmd)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if rerr := cmd.Run(); rerr != nil {
		return cliPath, "", false
	}
	ver := firstNonEmptyLine(outBuf.String())
	return cliPath, ver, true
}

func locateYAMLMerge(ctx context.Context, st *Status, driverExe, mergetoolExe string) {
	// 优先级 1：Git 配置中已有有效路径
	if driverExe != "" && fileExists(driverExe) {
		st.YAMLMergePath = filepath.Clean(driverExe)
		st.YAMLMergeSource = "git-config"
		return
	}
	if mergetoolExe != "" && fileExists(mergetoolExe) {
		st.YAMLMergePath = filepath.Clean(mergetoolExe)
		st.YAMLMergeSource = "git-config"
		return
	}

	var candidates []editorCandidate

	// 优先级 2：Unity CLI 列出的已安装编辑器
	if st.CLIInstalled && st.CLIPath != "" {
		candidates = append(candidates, findEditorsViaCLI(ctx, st.CLIPath)...)
	}

	// 优先级 3：Unity Hub 注册配置与常见安装路径
	candidates = append(candidates, findEditorsViaHubAndDefaults()...)

	if len(candidates) == 0 {
		return
	}
	best := pickBestEditorCandidate(candidates, st.EditorVersion)
	st.YAMLMergePath = filepath.Clean(best.YAMLMergePath)
	st.YAMLMergeSource = best.Source
	st.MatchedEditorVersion = best.Version
}

func findEditorsViaCLI(ctx context.Context, cliPath string) []editorCandidate {
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, cliPath, "editors", "--format", "json", "--no-banner")
	configureHiddenCmd(cmd)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	if err := cmd.Run(); err != nil {
		return nil
	}

	var env struct {
		Success bool `json:"success"`
		Data    struct {
			Items []struct {
				Version  string `json:"version"`
				Location string `json:"location"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &env); err != nil || !env.Success {
		return nil
	}

	var out []editorCandidate
	seen := make(map[string]bool)
	for _, item := range env.Data.Items {
		loc := strings.TrimSpace(item.Location)
		if loc == "" {
			continue
		}
		ym := yamlMergeFromEditorExe(loc)
		if ym == "" || !fileExists(ym) {
			continue
		}
		key := strings.ToLower(filepath.Clean(ym))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, editorCandidate{
			Version:       strings.TrimSpace(item.Version),
			YAMLMergePath: ym,
			Source:        "unity-cli",
		})
	}
	return out
}

func findEditorsViaHubAndDefaults() []editorCandidate {
	var searchRoots []string
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			hubDir := filepath.Join(appData, "UnityHub")
			// secondaryInstallPath.json 内容通常为单个 JSON 字符串，如 "D:\\UnityEngine"
			if raw, err := os.ReadFile(filepath.Join(hubDir, "secondaryInstallPath.json")); err == nil {
				var p string
				if json.Unmarshal(raw, &p) == nil && strings.TrimSpace(p) != "" {
					searchRoots = append(searchRoots, strings.TrimSpace(p))
				}
			}
			// editors-v2.json 可能包含手动添加的编辑器路径
			if raw, err := os.ReadFile(filepath.Join(hubDir, "editors-v2.json")); err == nil {
				var v2 struct {
					Data []struct {
						Version  string   `json:"version"`
						Location []string `json:"location"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &v2) == nil {
					for _, item := range v2.Data {
						for _, loc := range item.Location {
							if strings.TrimSpace(loc) != "" {
								searchRoots = append(searchRoots, filepath.Dir(filepath.Dir(loc)))
							}
						}
					}
				}
			}
		}
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			searchRoots = append(searchRoots, filepath.Join(pf, "Unity", "Hub", "Editor"))
			searchRoots = append(searchRoots, filepath.Join(pf, "Unity"))
		}
		searchRoots = append(searchRoots, `C:\Program Files\Unity\Hub\Editor`)
	} else if runtime.GOOS == "darwin" {
		searchRoots = append(searchRoots, "/Applications/Unity/Hub/Editor", "/Applications/Unity")
	} else {
		if home, err := os.UserHomeDir(); err == nil {
			searchRoots = append(searchRoots, filepath.Join(home, "Unity", "Hub", "Editor"))
		}
		searchRoots = append(searchRoots, "/opt/unity/editor")
	}

	var out []editorCandidate
	seen := make(map[string]bool)
	addCand := func(ver, ym, source string) {
		if ym == "" || !fileExists(ym) {
			return
		}
		key := strings.ToLower(filepath.Clean(ym))
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, editorCandidate{
			Version:       ver,
			YAMLMergePath: ym,
			Source:        source,
		})
	}

	for _, root := range searchRoots {
		if root == "" {
			continue
		}
		// 检查根目录下直接就是 Editor/Data/Tools/UnityYAMLMerge(.exe)
		if direct := yamlMergeFromInstallDir(root); direct != "" {
			addCand(extractVersionFromName(filepath.Base(root)), direct, "standard-path")
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			ym := yamlMergeFromInstallDir(filepath.Join(root, e.Name()))
			if ym != "" {
				addCand(extractVersionFromName(e.Name()), ym, "unity-hub")
			}
		}
	}
	return out
}

func yamlMergeFromEditorExe(editorExe string) string {
	// Windows: <root>\Editor\Unity.exe -> <root>\Editor\Data\Tools\UnityYAMLMerge.exe
	// macOS:   <root>/Unity.app/Contents/MacOS/Unity -> <root>/Unity.app/Contents/Tools/UnityYAMLMerge
	// Linux:   <root>/Editor/Unity -> <root>/Editor/Data/Tools/UnityYAMLMerge
	clean := filepath.Clean(editorExe)
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(filepath.Dir(clean), "Data", "Tools", "UnityYAMLMerge.exe")
	case "darwin":
		// .../Unity.app/Contents/MacOS/Unity
		contentsDir := filepath.Dir(filepath.Dir(clean))
		return filepath.Join(contentsDir, "Tools", "UnityYAMLMerge")
	default:
		return filepath.Join(filepath.Dir(clean), "Data", "Tools", "UnityYAMLMerge")
	}
}

func yamlMergeFromInstallDir(installDir string) string {
	switch runtime.GOOS {
	case "windows":
		cands := []string{
			filepath.Join(installDir, "Editor", "Data", "Tools", "UnityYAMLMerge.exe"),
			filepath.Join(installDir, "Data", "Tools", "UnityYAMLMerge.exe"),
		}
		for _, c := range cands {
			if fileExists(c) {
				return c
			}
		}
	case "darwin":
		cands := []string{
			filepath.Join(installDir, "Unity.app", "Contents", "Tools", "UnityYAMLMerge"),
			filepath.Join(installDir, "Contents", "Tools", "UnityYAMLMerge"),
		}
		for _, c := range cands {
			if fileExists(c) {
				return c
			}
		}
	default:
		cands := []string{
			filepath.Join(installDir, "Editor", "Data", "Tools", "UnityYAMLMerge"),
			filepath.Join(installDir, "Data", "Tools", "UnityYAMLMerge"),
		}
		for _, c := range cands {
			if fileExists(c) {
				return c
			}
		}
	}
	return ""
}

func extractVersionFromName(name string) string {
	trimmed := strings.TrimSpace(strings.TrimPrefix(name, "Unity "))
	if reVersionParts.MatchString(trimmed) {
		return trimmed
	}
	return trimmed
}

func pickBestEditorCandidate(cands []editorCandidate, targetVer string) editorCandidate {
	if len(cands) == 1 {
		return cands[0]
	}
	targetVer = strings.TrimSpace(targetVer)
	if targetVer != "" {
		// 1. 精确版本匹配
		for _, c := range cands {
			if strings.EqualFold(c.Version, targetVer) {
				return c
			}
		}
		// 2. 同主次版本匹配（如 6000.0.*）
		targetShort := shortEditorVersion(targetVer)
		var sameMinor []editorCandidate
		for _, c := range cands {
			if targetShort != "" && strings.EqualFold(shortEditorVersion(c.Version), targetShort) {
				sameMinor = append(sameMinor, c)
			}
		}
		if len(sameMinor) > 0 {
			sortCandidatesNewestFirst(sameMinor)
			return sameMinor[0]
		}
	}
	sorted := make([]editorCandidate, len(cands))
	copy(sorted, cands)
	sortCandidatesNewestFirst(sorted)
	return sorted[0]
}

func sortCandidatesNewestFirst(cands []editorCandidate) {
	sort.SliceStable(cands, func(i, j int) bool {
		return compareVersionDesc(cands[i].Version, cands[j].Version)
	})
}

func compareVersionDesc(a, b string) bool {
	pa := parseVersionTuple(a)
	pb := parseVersionTuple(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return a > b
}

func parseVersionTuple(v string) [3]int {
	m := reVersionParts.FindStringSubmatch(strings.TrimSpace(v))
	if len(m) != 4 {
		return [3]int{}
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return [3]int{a, b, c}
}

// extractExecutablePath 从 Git driver/mergetool 命令字符串中解析首个可执行文件路径（兼容引号与转义）。
func extractExecutablePath(cmdStr string) string {
	s := strings.TrimSpace(cmdStr)
	if s == "" {
		return ""
	}
	var token string
	if s[0] == '"' || s[0] == '\'' {
		quote := s[0]
		var sb strings.Builder
		escaped := false
		for i := 1; i < len(s); i++ {
			ch := s[i]
			if escaped {
				sb.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' && quote == '"' {
				// Windows 路径里未转义的反斜杠如 "C:\Program Files\..." 保留，仅转义 \"
				if i+1 < len(s) && s[i+1] == '"' {
					escaped = true
					continue
				}
			}
			if ch == quote {
				break
			}
			sb.WriteByte(ch)
		}
		token = sb.String()
	} else {
		// 支持反斜杠转义空格，如 C:/Program\ Files/.../UnityYAMLMerge.exe merge ...
		var sb strings.Builder
		for i := 0; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) && s[i+1] == ' ' {
				sb.WriteByte(' ')
				i++
				continue
			}
			if s[i] == ' ' || s[i] == '\t' {
				break
			}
			sb.WriteByte(s[i])
		}
		token = sb.String()
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	return filepath.FromSlash(token)
}

func buildChecks(st Status, hasDriver bool, driverExe string, hasMergetool bool, mergetoolExe string) []CheckItem {
	checks := make([]CheckItem, 0, 5)

	// 1. Force Text
	ftDetail := fmt.Sprintf("当前模式：%s", st.SerializationMode)
	ftWarn := ""
	if !st.ForceText {
		ftWarn = "必须在 Unity 中将 Asset Serialization 设为 Force Text（m_SerializationMode: 2）才能使用智能合并。"
	}
	checks = append(checks, CheckItem{
		Key:     "force_text",
		Label:   "文本序列化 (Force Text)",
		OK:      st.ForceText,
		Detail:  ftDetail,
		Warning: ftWarn,
	})

	// 2. Visible Meta Files
	vmDetail := fmt.Sprintf("当前模式：%s", st.VCSMode)
	vmWarn := ""
	if !st.VisibleMetaFiles {
		vmWarn = "Git 协作建议在 Version Control 中开启 Visible Meta Files，避免资源 GUID 丢失。"
	}
	checks = append(checks, CheckItem{
		Key:     "visible_meta",
		Label:   "可见 Meta 文件 (Visible Meta Files)",
		OK:      st.VisibleMetaFiles,
		Detail:  vmDetail,
		Warning: vmWarn,
	})

	// 3. .gitattributes
	attrDetail := "已为 *.unity 和 *.prefab 配置 merge=unityyamlmerge"
	if !st.GitAttributesReady {
		attrDetail = "未在 .gitattributes 中找到 *.unity / *.prefab 的 merge=unityyamlmerge 规则"
	}
	checks = append(checks, CheckItem{
		Key:    "gitattributes",
		Label:  ".gitattributes 路由规则",
		OK:     st.GitAttributesReady,
		Detail: attrDetail,
	})

	// 4. Git merge driver
	driverDetail := "已绑定有效的 UnityYAMLMerge 合并驱动"
	if !st.MergeDriverReady {
		if hasDriver && driverExe != "" && fileExists(driverExe) {
			driverDetail = "已配置驱动但缺少 --force 参数（Git 合并无后缀临时文件时会报未知扩展名错误），请重新执行一键配置"
		} else if hasDriver && driverExe != "" {
			driverDetail = fmt.Sprintf("配置的驱动路径无效或不存在：%s", driverExe)
		} else {
			driverDetail = "未配置 merge.unityyamlmerge.driver（Git 拉取/合并时自动触发）"
		}
	}
	checks = append(checks, CheckItem{
		Key:    "merge_driver",
		Label:  "Git 自动合并驱动 (merge driver)",
		OK:     st.MergeDriverReady,
		Detail: driverDetail,
	})

	// 5. Git mergetool
	toolDetail := "已配置 mergetool.unityyamlmerge（兼容 git mergetool 手动调用）"
	if !st.MergetoolReady {
		if hasMergetool && mergetoolExe != "" {
			toolDetail = fmt.Sprintf("配置的 mergetool 路径无效或不存在：%s", mergetoolExe)
		} else {
			toolDetail = "未配置 mergetool.unityyamlmerge"
		}
	}
	checks = append(checks, CheckItem{
		Key:    "mergetool",
		Label:  "Git 合并工具 (mergetool)",
		OK:     st.MergetoolReady,
		Detail: toolDetail,
	})

	return checks
}

func buildManualGuide(st Status) ManualGuide {
	ymPath := "<path-to-UnityYAMLMerge>"
	if st.YAMLMergePath != "" {
		ymPath = filepath.ToSlash(st.YAMLMergePath)
	} else if runtime.GOOS == "windows" {
		ymPath = "C:/Program Files/Unity/Hub/Editor/<版本>/Editor/Data/Tools/UnityYAMLMerge.exe"
	}

	installCmd := "irm https://unity.com/install.ps1 | iex"
	if runtime.GOOS != "windows" {
		installCmd = "curl -fsSL https://unity.com/install.sh | bash"
	}

	gitAttr := "*.unity text merge=unityyamlmerge\n*.prefab text merge=unityyamlmerge"
	gitCfg := fmt.Sprintf(`[merge "unityyamlmerge"]
    name = Unity Smart Merge
    driver = '%s' merge -h -p --force --fallback none %%O %%B %%A %%A
    recursive = binary

[merge]
    tool = unityyamlmerge

[mergetool "unityyamlmerge"]
    trustExitCode = false
    cmd = '%s' merge -p "$BASE" "$REMOTE" "$LOCAL" "$MERGED"`, ymPath, ymPath)

	return ManualGuide{
		InstallCLICommand: installCmd,
		GitAttributesText: gitAttr,
		GitConfigText:     gitCfg,
		MergetoolCommand:  "git mergetool --tool=unityyamlmerge",
		Note:              "提示：Unity 编辑器 Version Control 中的 Smart Merge（Premerge / Ask）下拉选项仅对 Perforce / UVCS 生效；使用 Git 时只需开启 Force Text + Visible Meta Files，并配置上方 .gitattributes 与仓库 .git/config 即可自动生效。",
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t != "" {
			return t
		}
	}
	return ""
}
