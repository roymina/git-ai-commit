package shellmenu

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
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
	// ICO 头至少 22 字节，前 6 字节为 00 00 01 00 01 00
	if len(data) <= 22 || !bytes.Equal(data[:6], []byte{0, 0, 1, 0, 1, 0}) {
		t.Fatalf("ICO 文件头格式不正确，长度=%d", len(data))
	}
	img, err := png.Decode(bytes.NewReader(data[22:]))
	if err != nil {
		t.Fatalf("ICO 内嵌 PNG 解码失败: %v", err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
		t.Fatalf("期望 64x64 图标，实际 %dx%d", img.Bounds().Dx(), img.Bounds().Dy())
	}
}
