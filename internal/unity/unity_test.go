package unity

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"git-ai-commit/internal/gitutil"
)

func initTestRepo(t *testing.T) (string, *gitutil.Repo) {
	t.Helper()
	if !gitutil.IsGitAvailable() {
		t.Skip("系统未安装 git")
	}
	dir := t.TempDir()
	runGitCmd(t, dir, "init")
	runGitCmd(t, dir, "config", "user.name", "Tester")
	runGitCmd(t, dir, "config", "user.email", "tester@example.com")
	repo, err := gitutil.OpenRepo(dir)
	if err != nil {
		t.Fatalf("OpenRepo 失败: %v", err)
	}
	return dir, repo
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v 失败: %v\n%s", args, err, string(out))
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetectUnityProjectRootAndSubdir(t *testing.T) {
	// 1. 非 Unity 仓库
	_, nonRepo := initTestRepo(t)
	st := Detect(context.Background(), nonRepo)
	if st.IsUnityProject {
		t.Fatalf("普通仓库不应识别为 Unity 工程")
	}

	// 2. 子目录 Unity 工程
	dir, repo := initTestRepo(t)
	proj := filepath.Join(dir, "ClientUnity")
	writeTestFile(t, filepath.Join(proj, "Assets", "Scenes", "Main.unity"), "%YAML 1.1\n")
	writeTestFile(t, filepath.Join(proj, "ProjectSettings", "ProjectVersion.txt"), "m_EditorVersion: 6000.0.43f1\n")
	writeTestFile(t, filepath.Join(proj, "ProjectSettings", "EditorSettings.asset"), "%YAML 1.1\nEditorSettings:\n  m_SerializationMode: 2\n")
	writeTestFile(t, filepath.Join(proj, "ProjectSettings", "VersionControlSettings.asset"), "%YAML 1.1\nVersionControlSettings:\n  m_Mode: Visible Meta Files\n")
	writeTestFile(t, filepath.Join(dir, ".gitattributes"), "*.unity text merge=unityyamlmerge\n*.prefab text merge=unityyamlmerge\n")

	// 创建一个假的 UnityYAMLMerge 占位文件并写入仓库局部 git config
	fakeYM := filepath.Join(dir, "tools", "UnityYAMLMerge.exe")
	writeTestFile(t, fakeYM, "stub")
	// 缺少 --force 时 MergeDriverReady 应为 false，提醒用户重新配置
	if err := repo.ConfigSetLocal("merge.unityyamlmerge.driver", "'"+filepath.ToSlash(fakeYM)+"' merge -h -p --fallback none %O %B %A %A"); err != nil {
		t.Fatal(err)
	}
	stNoForce := Detect(context.Background(), repo)
	if stNoForce.MergeDriverReady {
		t.Fatalf("缺少 --force 时 MergeDriverReady 应为 false")
	}

	if err := repo.ConfigSetLocal("merge.unityyamlmerge.driver", "'"+filepath.ToSlash(fakeYM)+"' merge -h -p --force --fallback none %O %B %A %A"); err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigSetLocal("mergetool.unityyamlmerge.cmd", "'"+filepath.ToSlash(fakeYM)+"' merge -p \"$BASE\" \"$REMOTE\" \"$LOCAL\" \"$MERGED\""); err != nil {
		t.Fatal(err)
	}

	st = Detect(context.Background(), repo)
	if !st.IsUnityProject {
		t.Fatalf("应检测到子目录 Unity 工程")
	}
	if st.ProjectRelPath != "ClientUnity" {
		t.Fatalf("预期 ProjectRelPath=ClientUnity，实际 %q", st.ProjectRelPath)
	}
	if st.EditorVersion != "6000.0.43f1" || st.EditorShortVersion != "6000.0" {
		t.Fatalf("版本解析异常: %q / %q", st.EditorVersion, st.EditorShortVersion)
	}
	if !st.ForceText || !st.VisibleMetaFiles || !st.GitAttributesReady || !st.MergeDriverReady || !st.MergetoolReady || !st.Ready {
		t.Fatalf("预期全部就绪，实际状态: %+v", st)
	}
	if st.YAMLMergeSource != "git-config" {
		t.Fatalf("预期来源为 git-config，实际 %q", st.YAMLMergeSource)
	}
}

func TestClassifyAsset(t *testing.T) {
	cases := []struct {
		path    string
		projRel string
		want    bool
		kind    string
	}{
		{"Assets/Scenes/Main.unity", ".", true, "scene"},
		{"Assets/Prefabs/Player.prefab", ".", true, "prefab"},
		{"Assets/Materials/Wood.mat", ".", true, "material"},
		{"Assets/Scripts/Player.cs", ".", false, ""},
		{"Assets/Scenes/Main.unity.meta", ".", false, ""},
		{"ProjectSettings/EditorSettings.asset", ".", false, ""},
		{"Client/Assets/Prefabs/Boss.prefab", "Client", true, "prefab"},
		{"Server/Main.unity", "Client", false, ""},
	}
	for _, tc := range cases {
		got, kind, _ := ClassifyAsset(tc.path, tc.projRel)
		if got != tc.want || kind != tc.kind {
			t.Errorf("ClassifyAsset(%q, %q) = (%v, %q), want (%v, %q)", tc.path, tc.projRel, got, kind, tc.want, tc.kind)
		}
	}
}

func TestExtractExecutablePath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`'C:/Program Files/Unity/Editor/Data/Tools/UnityYAMLMerge.exe' merge -p "$BASE" "$REMOTE" "$LOCAL" "$MERGED"`, filepath.FromSlash(`C:/Program Files/Unity/Editor/Data/Tools/UnityYAMLMerge.exe`)},
		{`"D:\UnityEngine\6000.0.43f1\Editor\Data\Tools\UnityYAMLMerge.exe" merge -h -p %O %B %A %A`, filepath.FromSlash(`D:\UnityEngine\6000.0.43f1\Editor\Data\Tools\UnityYAMLMerge.exe`)},
		{`/Applications/Unity/Unity.app/Contents/Tools/UnityYAMLMerge merge -p`, filepath.FromSlash(`/Applications/Unity/Unity.app/Contents/Tools/UnityYAMLMerge`)},
	}
	for _, tc := range cases {
		got := extractExecutablePath(tc.in)
		if got != tc.want {
			t.Errorf("extractExecutablePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEnsureProjectSettingsAndGitAttributes(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "ProjectSettings", "EditorSettings.asset"), "%YAML 1.1\r\nEditorSettings:\r\n  m_SerializationMode: 0\r\n  m_LineEndingsForNewScripts: 0\r\n")
	writeTestFile(t, filepath.Join(dir, "ProjectSettings", "VersionControlSettings.asset"), "%YAML 1.1\nVersionControlSettings:\n  m_Mode: Hidden Meta Files\n")

	step, warn, err := ensureForceText(dir, "Mixed")
	if err != nil || !step.OK || warn == "" {
		t.Fatalf("ensureForceText 失败: step=%+v warn=%q err=%v", step, warn, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "ProjectSettings", "EditorSettings.asset"))
	if !strings.Contains(string(raw), "m_SerializationMode: 2\r\n") {
		t.Fatalf("应保留 CRLF 并更新为 2，实际:\n%q", string(raw))
	}

	// 二次执行应幂等无警告
	step2, warn2, err := ensureForceText(dir, "Force Text")
	if err != nil || !step2.OK || warn2 != "" {
		t.Fatalf("幂等校验失败: step=%+v warn=%q err=%v", step2, warn2, err)
	}

	vmStep, err := ensureVisibleMetaFiles(dir)
	if err != nil || !vmStep.OK {
		t.Fatalf("ensureVisibleMetaFiles 失败: %+v %v", vmStep, err)
	}
	vmRaw, _ := os.ReadFile(filepath.Join(dir, "ProjectSettings", "VersionControlSettings.asset"))
	if !strings.Contains(string(vmRaw), "m_Mode: Visible Meta Files") {
		t.Fatalf("VersionControlSettings 未更新: %s", string(vmRaw))
	}

	changed, err := ensureGitAttributes(dir)
	if err != nil || !changed {
		t.Fatalf("首次 ensureGitAttributes 应写入变更: changed=%v err=%v", changed, err)
	}
	changed2, err := ensureGitAttributes(dir)
	if err != nil || changed2 {
		t.Fatalf("二次 ensureGitAttributes 应幂等: changed=%v err=%v", changed2, err)
	}
	if !checkGitAttributes(dir, dir) {
		t.Fatalf("checkGitAttributes 应返回 true")
	}
}

func TestResolveAssetWithMockYAMLMerge(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("mock .cmd 脚本仅在 Windows 下执行")
	}

	dir, repo := initTestRepo(t)
	writeTestFile(t, filepath.Join(dir, "ProjectSettings", "ProjectVersion.txt"), "m_EditorVersion: 6000.0.43f1\n")
	writeTestFile(t, filepath.Join(dir, "ProjectSettings", "EditorSettings.asset"), "%YAML 1.1\nEditorSettings:\n  m_SerializationMode: 2\n")
	writeTestFile(t, filepath.Join(dir, "Assets", "Main.unity"), "%YAML 1.1\n%TAG !u! tag:unity3d.com,2011:\n--- !u!1 &100\nGameObject:\n  m_Name: Player\n")
	runGitCmd(t, dir, "add", "-A")
	runGitCmd(t, dir, "commit", "-m", "init unity")

	runGitCmd(t, dir, "checkout", "-b", "feature")
	writeTestFile(t, filepath.Join(dir, "Assets", "Main.unity"), "%YAML 1.1\n%TAG !u! tag:unity3d.com,2011:\n--- !u!1 &100\nGameObject:\n  m_Name: PlayerTheirs\n")
	runGitCmd(t, dir, "add", "-A")
	runGitCmd(t, dir, "commit", "-m", "theirs edit")

	runGitCmd(t, dir, "checkout", "-")
	writeTestFile(t, filepath.Join(dir, "Assets", "Main.unity"), "%YAML 1.1\n%TAG !u! tag:unity3d.com,2011:\n--- !u!1 &100\nGameObject:\n  m_Name: PlayerOurs\n")
	runGitCmd(t, dir, "add", "-A")
	runGitCmd(t, dir, "commit", "-m", "ours edit")

	// 制造文本冲突
	mergeCmd := exec.Command("git", "merge", "feature")
	mergeCmd.Dir = dir
	_ = mergeCmd.Run()

	// 1. 测试退出码 0（干净语义合并）且校验参数顺序：<base> <theirs> <ours> <dest>
	// 调用格式: mock merge -h -p --force --fallback none <base> <theirs> <ours> <dest>
	// shift 一次后：%6=base %7=theirs %8=ours %9=dest
	cleanBat := filepath.Join(t.TempDir(), "mock_clean.cmd")
	writeTestFile(t, cleanBat, "@echo off\r\n"+
		"shift\r\n"+
		"type \"%~7\" > \"%~9\"\r\n"+
		"echo #merged-clean >> \"%~9\"\r\n"+
		"exit /b 0\r\n")

	st := Status{
		IsUnityProject: true,
		ProjectRoot:    dir,
		ProjectRelPath: ".",
		YAMLMergePath:  cleanBat,
		ForceText:      true,
		Ready:          true,
	}

	res, err := ResolveAsset(context.Background(), repo, st, "Assets/Main.unity")
	if err != nil {
		t.Fatalf("ResolveAsset(clean) 失败: %v", err)
	}
	if !res.Clean || res.HasConflicts || res.ExitCode != 0 {
		t.Fatalf("预期干净合并，实际: %+v", res)
	}
	// %7 是 theirs，确认传入位置正确
	if !strings.Contains(res.MergedContent, "PlayerTheirs") || !strings.Contains(res.MergedContent, "#merged-clean") {
		t.Fatalf("合并内容未按预期顺序写入: %q", res.MergedContent)
	}

	// 2. 测试退出码 2（存在无法自动合并的语义真冲突）
	conflictBat := filepath.Join(t.TempDir(), "mock_conflict.cmd")
	writeTestFile(t, conflictBat, "@echo off\r\n"+
		"echo conflict detected 1>&2\r\n"+
		"exit /b 2\r\n")
	st.YAMLMergePath = conflictBat

	res2, err := ResolveAsset(context.Background(), repo, st, "Assets/Main.unity")
	if err != nil {
		t.Fatalf("ResolveAsset(conflict) 不应返回错误，而应返回 HasConflicts=true: %v", err)
	}
	if res2.Clean || !res2.HasConflicts || res2.ExitCode != 2 {
		t.Fatalf("预期 HasConflicts=true, ExitCode=2，实际: %+v", res2)
	}
}
