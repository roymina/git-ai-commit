package conflict

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// ConflictHunk 表示文件中单处 Git 冲突标记块及其周边上下文。
type ConflictHunk struct {
	Index         int    `json:"index"`
	StartLine     int    `json:"start_line"` // 1-based，含 <<<<<<< 行
	EndLine       int    `json:"end_line"`   // 1-based，含 >>>>>>> 行
	OursLabel     string `json:"ours_label"`
	BaseLabel     string `json:"base_label,omitempty"`
	TheirsLabel   string `json:"theirs_label"`
	OursContent   string `json:"ours_content"`
	BaseContent   string `json:"base_content,omitempty"`
	TheirsContent string `json:"theirs_content"`
	ContextBefore string `json:"context_before"`
	ContextAfter  string `json:"context_after"`
}

// ConflictFile 完整描述一个存在冲突的工作区文件。
type ConflictFile struct {
	Path            string         `json:"path"`
	StatusCode      string         `json:"status_code"` // UU, AA, DU, UD, DD
	IsBinary        bool           `json:"is_binary"`
	IsDeleteMod     bool           `json:"is_delete_mod"`
	IsUnityAsset    bool           `json:"is_unity_asset,omitempty"`
	UnityAssetKind  string         `json:"unity_asset_kind,omitempty"`
	UnityAssetLabel string         `json:"unity_asset_label,omitempty"`
	EOL             string         `json:"eol"` // "\r\n" 或 "\n"
	TrailingNL      bool           `json:"trailing_nl"`
	RawContent      string         `json:"raw_content"` // 规范化为 \n 后的内容
	Hunks           []ConflictHunk `json:"hunks"`
	BaseText        string         `json:"base_text,omitempty"`
	OursText        string         `json:"ours_text,omitempty"`
	TheirsText      string         `json:"theirs_text,omitempty"`
	HasOurs         bool           `json:"has_ours"`
	HasTheirs       bool           `json:"has_theirs"`
}

var (
	markerStartRe  = regexp.MustCompile(`^<{7,}(?:\s+(.*))?$`)
	markerBaseRe   = regexp.MustCompile(`^\|{7,}(?:\s+(.*))?$`)
	markerMiddleRe = regexp.MustCompile(`^={7,}$`)
	markerEndRe    = regexp.MustCompile(`^>{7,}(?:\s+(.*))?$`)
)

// DetectEOL 判断文本主要行尾风格（Windows 项目保留 CRLF，避免产生全文件行尾假 diff）。
func DetectEOL(raw string) string {
	if strings.Contains(raw, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

// RestoreEOL 将 LF 文本按原文件行尾风格和末尾换行习惯还原。
func RestoreEOL(lfText, eol string, trailingNL bool) string {
	normalized := strings.ReplaceAll(lfText, "\r\n", "\n")
	if trailingNL && normalized != "" && !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}
	if eol == "\r\n" {
		return strings.ReplaceAll(normalized, "\n", "\r\n")
	}
	return normalized
}

// IsBinary 检测字节切片是否像二进制文件（前 8KB 包含 NUL 字节）。
func IsBinary(data []byte) bool {
	limit := len(data)
	if limit > 8192 {
		limit = 8192
	}
	return bytes.IndexByte(data[:limit], 0) >= 0
}

// HasConflictMarkers 检测文本中是否仍残留未清理的 Git 冲突标记行。
func HasConflictMarkers(content string) bool {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	hasStart := false
	hasMiddle := false
	for _, line := range lines {
		if markerStartRe.MatchString(line) {
			hasStart = true
		} else if markerMiddleRe.MatchString(line) {
			hasMiddle = true
		} else if markerEndRe.MatchString(line) && (hasStart || hasMiddle) {
			return true
		}
	}
	return false
}

// ParseHunks 解析规范化为 LF 的文本中的所有 2-way / 3-way (diff3) 冲突块。
func ParseHunks(lfText string, contextLines int) []ConflictHunk {
	if contextLines <= 0 {
		contextLines = 30
	}
	lines := splitLinesPreserve(lfText)
	var hunks []ConflictHunk

	const (
		stateNormal = iota
		stateOurs
		stateBase
		stateTheirs
	)

	state := stateNormal
	var (
		startIdx    int
		oursLabel   string
		baseLabel   string
		oursLines   []string
		baseLines   []string
		theirsLines []string
	)

	for i, line := range lines {
		switch state {
		case stateNormal:
			if m := markerStartRe.FindStringSubmatch(line); m != nil {
				state = stateOurs
				startIdx = i
				oursLabel = strings.TrimSpace(m[1])
				baseLabel = ""
				oursLines = nil
				baseLines = nil
				theirsLines = nil
			}
		case stateOurs:
			if m := markerBaseRe.FindStringSubmatch(line); m != nil {
				state = stateBase
				baseLabel = strings.TrimSpace(m[1])
			} else if markerMiddleRe.MatchString(line) {
				state = stateTheirs
			} else {
				oursLines = append(oursLines, line)
			}
		case stateBase:
			if markerMiddleRe.MatchString(line) {
				state = stateTheirs
			} else {
				baseLines = append(baseLines, line)
			}
		case stateTheirs:
			if m := markerEndRe.FindStringSubmatch(line); m != nil {
				theirsLabel := strings.TrimSpace(m[1])
				ctxStart := startIdx - contextLines
				if ctxStart < 0 {
					ctxStart = 0
				}
				ctxEnd := i + 1 + contextLines
				if ctxEnd > len(lines) {
					ctxEnd = len(lines)
				}

				hunks = append(hunks, ConflictHunk{
					Index:         len(hunks),
					StartLine:     startIdx + 1,
					EndLine:       i + 1,
					OursLabel:     oursLabel,
					BaseLabel:     baseLabel,
					TheirsLabel:   theirsLabel,
					OursContent:   strings.Join(oursLines, "\n"),
					BaseContent:   strings.Join(baseLines, "\n"),
					TheirsContent: strings.Join(theirsLines, "\n"),
					ContextBefore: strings.Join(lines[ctxStart:startIdx], "\n"),
					ContextAfter:  strings.Join(lines[i+1:ctxEnd], "\n"),
				})
				state = stateNormal
			} else {
				theirsLines = append(theirsLines, line)
			}
		}
	}

	return hunks
}

// ApplyHunkResolutions 将按 Hunk 解决的代码精准替换回原文本，确保冲突块外所有代码保持原样。
func ApplyHunkResolutions(lfText string, hunks []ConflictHunk, resolvedByIndex map[int]string) (string, error) {
	if len(hunks) == 0 {
		return lfText, nil
	}
	trailingNL := strings.HasSuffix(lfText, "\n")
	lines := splitLinesPreserve(lfText)

	var out []string
	cursor := 0 // 0-based
	for _, h := range hunks {
		startIdx := h.StartLine - 1
		endIdx := h.EndLine - 1
		if startIdx < cursor || endIdx >= len(lines) || startIdx > endIdx {
			return "", fmt.Errorf("冲突块 #%d 行号范围越界 (%d-%d)", h.Index, h.StartLine, h.EndLine)
		}
		out = append(out, lines[cursor:startIdx]...)

		rep, ok := resolvedByIndex[h.Index]
		if !ok {
			// 未提供替换则保留原始冲突块
			out = append(out, lines[startIdx:endIdx+1]...)
		} else {
			rep = strings.ReplaceAll(rep, "\r\n", "\n")
			rep = strings.TrimSuffix(rep, "\n")
			if rep != "" {
				out = append(out, strings.Split(rep, "\n")...)
			}
		}
		cursor = endIdx + 1
	}
	if cursor < len(lines) {
		out = append(out, lines[cursor:]...)
	}

	joined := strings.Join(out, "\n")
	if trailingNL && joined != "" {
		joined += "\n"
	}
	return joined, nil
}

func splitLinesPreserve(lfText string) []string {
	if lfText == "" {
		return nil
	}
	s := strings.TrimSuffix(lfText, "\n")
	if s == "" {
		return []string{""}
	}
	return strings.Split(s, "\n")
}
