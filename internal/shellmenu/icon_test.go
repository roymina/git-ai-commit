package shellmenu

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureIconFile(t *testing.T) {
	dir := t.TempDir()
	path, err := EnsureIconFile(dir)
	if err != nil {
		t.Fatalf("EnsureIconFile 失败: %v", err)
	}
	if filepath.Base(path) != "gix.ico" {
		t.Fatalf("期望生成 gix.ico，实际 %s", path)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 6 {
		t.Fatalf("ICO 文件过短: %d", len(data))
	}
	if !bytes.Equal(data[:4], []byte{0, 0, 1, 0}) {
		t.Fatalf("ICO 文件头标识不正确: %v", data[:4])
	}
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	if count != len(iconSizes) {
		t.Fatalf("期望 %d 个分辨率图标，实际 %d", len(iconSizes), count)
	}

	for i, wantSize := range iconSizes {
		entryOff := 6 + i*16
		sizeBytes := binary.LittleEndian.Uint32(data[entryOff+8 : entryOff+12])
		imgOff := binary.LittleEndian.Uint32(data[entryOff+12 : entryOff+16])
		img, err := png.Decode(bytes.NewReader(data[imgOff : imgOff+sizeBytes]))
		if err != nil {
			t.Fatalf("第 %d 个内嵌 PNG 解码失败: %v", i, err)
		}
		if img.Bounds().Dx() != wantSize || img.Bounds().Dy() != wantSize {
			t.Fatalf("期望 %dx%d 图标，实际 %dx%d", wantSize, wantSize, img.Bounds().Dx(), img.Bounds().Dy())
		}
	}

	svg := IconSVG()
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "viewBox=\"0 0 64 64\"") {
		t.Fatalf("IconSVG 格式异常")
	}
}
