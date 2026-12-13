package conflict

import (
	"fmt"
	"strings"
)

// DiffLine 表示按行对比后的单行差异项，供 GUI 渲染和 CLI 彩色预览共用。
type DiffLine struct {
	Type    string `json:"type"` // "ctx", "add", "del", "sep"
	OldLine int    `json:"old_line,omitempty"`
	NewLine int    `json:"new_line,omitempty"`
	Text    string `json:"text"`
}

// ComputeLineDiff 计算两段文本的按行差异，返回仅保留变化及上下 contextLines 行的紧凑列表。
func ComputeLineDiff(oldText, newText string, contextLines int) []DiffLine {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	raw := diffLinesFull(oldLines, newLines)
	if contextLines < 0 {
		return raw
	}
	return compactDiffLines(raw, contextLines)
}

// FormatUnifiedDiff 将 DiffLine 切片格式化为类 unified diff 文本（适合终端彩色输出）。
func FormatUnifiedDiff(lines []DiffLine) string {
	var sb strings.Builder
	for _, l := range lines {
		switch l.Type {
		case "sep":
			sb.WriteString(l.Text + "\n")
		case "add":
			sb.WriteString("+" + l.Text + "\n")
		case "del":
			sb.WriteString("-" + l.Text + "\n")
		default:
			sb.WriteString(" " + l.Text + "\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	if norm == "" {
		return []string{""}
	}
	return strings.Split(norm, "\n")
}

// diffLinesFull 先裁掉公共前后缀缩小矩阵规模，再用 LCS 求解核心差异。
func diffLinesFull(a, b []string) []DiffLine {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	var out []DiffLine
	for i := 0; i < prefix; i++ {
		out = append(out, DiffLine{Type: "ctx", OldLine: i + 1, NewLine: i + 1, Text: a[i]})
	}

	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]

	// 防止极端超大文件（数万行全部不同）消耗过高内存，超出阈值时采用线性回退对比
	if len(midA)*len(midB) > 2_000_000 {
		for i, line := range midA {
			out = append(out, DiffLine{Type: "del", OldLine: prefix + i + 1, Text: line})
		}
		for j, line := range midB {
			out = append(out, DiffLine{Type: "add", NewLine: prefix + j + 1, Text: line})
		}
	} else {
		out = append(out, lcsDiff(midA, midB, prefix, prefix)...)
	}

	baseA := len(a) - suffix
	baseB := len(b) - suffix
	for i := 0; i < suffix; i++ {
		out = append(out, DiffLine{
			Type:    "ctx",
			OldLine: baseA + i + 1,
			NewLine: baseB + i + 1,
			Text:    a[baseA+i],
		})
	}
	return out
}

func lcsDiff(a, b []string, offA, offB int) []DiffLine {
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var out []DiffLine
	i, j := 0, 0
	for i < m && j < n {
		if a[i] == b[j] {
			out = append(out, DiffLine{Type: "ctx", OldLine: offA + i + 1, NewLine: offB + j + 1, Text: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			out = append(out, DiffLine{Type: "del", OldLine: offA + i + 1, Text: a[i]})
			i++
		} else {
			out = append(out, DiffLine{Type: "add", NewLine: offB + j + 1, Text: b[j]})
			j++
		}
	}
	for ; i < m; i++ {
		out = append(out, DiffLine{Type: "del", OldLine: offA + i + 1, Text: a[i]})
	}
	for ; j < n; j++ {
		out = append(out, DiffLine{Type: "add", NewLine: offB + j + 1, Text: b[j]})
	}
	return out
}

func compactDiffLines(raw []DiffLine, ctx int) []DiffLine {
	if len(raw) == 0 {
		return nil
	}
	keep := make([]bool, len(raw))
	hasChange := false
	for i, line := range raw {
		if line.Type != "ctx" {
			hasChange = true
			start := i - ctx
			if start < 0 {
				start = 0
			}
			end := i + ctx
			if end >= len(raw) {
				end = len(raw) - 1
			}
			for k := start; k <= end; k++ {
				keep[k] = true
			}
		}
	}
	if !hasChange {
		return nil
	}

	var compact []DiffLine
	skipping := false
	for i, line := range raw {
		if keep[i] {
			if skipping {
				compact = append(compact, DiffLine{
					Type: "sep",
					Text: fmt.Sprintf("@@ -%d +%d @@", line.OldLine, line.NewLine),
				})
				skipping = false
			}
			compact = append(compact, line)
		} else if len(compact) > 0 {
			skipping = true
		}
	}
	return compact
}
