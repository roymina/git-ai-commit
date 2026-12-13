package conflict

import (
	"strings"
	"testing"
)

func TestParseHunks2WayAnd3Way(t *testing.T) {
	sample := strings.Join([]string{
		"package demo",
		"",
		"<<<<<<< HEAD",
		"const Timeout = 30",
		"||||||| base",
		"const Timeout = 10",
		"=======",
		"const Timeout = 60",
		">>>>>>> origin/main",
		"",
		"func main() {",
		"<<<<<<< HEAD",
		"\tprintln(\"local\")",
		"=======",
		"\tprintln(\"remote\")",
		">>>>>>> origin/main",
		"}",
		"",
	}, "\n")

	if !HasConflictMarkers(sample) {
		t.Fatal("应检测到冲突标记")
	}

	hunks := ParseHunks(sample, 2)
	if len(hunks) != 2 {
		t.Fatalf("期望解析出 2 个冲突块，实际 %d", len(hunks))
	}

	if hunks[0].OursContent != "const Timeout = 30" ||
		hunks[0].BaseContent != "const Timeout = 10" ||
		hunks[0].TheirsContent != "const Timeout = 60" {
		t.Errorf("第 1 个 diff3 冲突块内容不符: %+v", hunks[0])
	}
	if hunks[0].StartLine != 3 || hunks[0].EndLine != 9 {
		t.Errorf("第 1 个冲突块行号不符: %d-%d", hunks[0].StartLine, hunks[0].EndLine)
	}

	if hunks[1].OursContent != "\tprintln(\"local\")" || hunks[1].TheirsContent != "\tprintln(\"remote\")" {
		t.Errorf("第 2 个 2-way 冲突块内容不符: %+v", hunks[1])
	}

	merged, err := ApplyHunkResolutions(sample, hunks, map[int]string{
		0: "const Timeout = 60",
		1: "\tprintln(\"local+remote\")",
	})
	if err != nil {
		t.Fatalf("ApplyHunkResolutions 失败: %v", err)
	}
	if HasConflictMarkers(merged) {
		t.Fatalf("替换后不应残留冲突标记:\n%s", merged)
	}
	if !strings.Contains(merged, "package demo\n\nconst Timeout = 60\n\nfunc main() {\n\tprintln(\"local+remote\")\n}\n") {
		t.Errorf("回填后文件结构不符合预期:\n%q", merged)
	}
}

func TestRestoreEOLPreservesCRLF(t *testing.T) {
	raw := "line1\r\nline2\r\n"
	if eol := DetectEOL(raw); eol != "\r\n" {
		t.Fatalf("期望检测到 CRLF，实际 %q", eol)
	}
	got := RestoreEOL("line1\nline2", "\r\n", true)
	if got != "line1\r\nline2\r\n" {
		t.Errorf("CRLF 还原结果不符: %q", got)
	}
}

func TestComputeLineDiff(t *testing.T) {
	oldText := "a\nb\nc\nd\ne\n"
	newText := "a\nb\nC_NEW\nd\ne\n"
	diff := ComputeLineDiff(oldText, newText, 1)
	formatted := FormatUnifiedDiff(diff)
	if !strings.Contains(formatted, "-c") || !strings.Contains(formatted, "+C_NEW") {
		t.Errorf("Diff 输出未包含预期的增删行:\n%s", formatted)
	}
}
