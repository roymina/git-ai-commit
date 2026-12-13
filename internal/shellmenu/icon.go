package shellmenu

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

// EnsureIconFile 在指定目录生成一张高清 64x64 PNG-in-ICO 的 Gix 专属图标（零外部依赖）。
func EnsureIconFile(dir string) (string, error) {
	iconPath := filepath.Join(dir, "gix.ico")
	data, err := generateGixICO()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(iconPath, data, 0o644); err != nil {
		return "", err
	}
	return iconPath, nil
}

func generateGixICO() ([]byte, error) {
	const size = 64
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	// 绘制深靛蓝到紫青渐变的圆角矩形底板
	const radius = 14.0
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			alpha := roundedRectAlpha(float64(x)+0.5, float64(y)+0.5, 2, 2, size-4, size-4, radius)
			if alpha <= 0 {
				continue
			}
			t := (float64(x) + float64(y)) / float64(2*size)
			r := lerpUint8(26, 56, t)
			g := lerpUint8(43, 88, t)
			b := lerpUint8(102, 189, t)
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: uint8(alpha * 255)})
		}
	}

	white := color.NRGBA{R: 245, G: 248, B: 255, A: 255}
	cyan := color.NRGBA{R: 96, G: 218, B: 255, A: 255}
	gold := color.NRGBA{R: 255, G: 214, B: 90, A: 255}

	// Git 主干竖线与右侧合入分支线
	drawLine(img, 20, 17, 20, 47, 4.2, white)
	drawLine(img, 20, 32, 39, 21, 3.8, cyan)

	// 三个分支节点圆点
	drawCircle(img, 20, 17, 5.5, white)
	drawCircle(img, 20, 47, 5.5, white)
	drawCircle(img, 39, 21, 5.2, cyan)

	// 右下角金色 AI 四角星芒
	drawSparkle(img, 45, 44, 10.5, 3.0, gold)

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return nil, err
	}
	pngBytes := pngBuf.Bytes()

	// 标准 ICO 容器头（6 字节 ICONDIR + 16 字节 ICONDIRENTRY + PNG 载荷）
	var ico bytes.Buffer
	_ = binary.Write(&ico, binary.LittleEndian, uint16(0)) // reserved
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1)) // type = ICO
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1)) // image count = 1

	ico.WriteByte(byte(size)) // width
	ico.WriteByte(byte(size)) // height
	ico.WriteByte(0)          // palette
	ico.WriteByte(0)          // reserved
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1))
	_ = binary.Write(&ico, binary.LittleEndian, uint16(32))
	_ = binary.Write(&ico, binary.LittleEndian, uint32(len(pngBytes)))
	_ = binary.Write(&ico, binary.LittleEndian, uint32(6+16))
	ico.Write(pngBytes)

	return ico.Bytes(), nil
}

func roundedRectAlpha(px, py, x, y, w, h, r float64) float64 {
	cx := math.Max(x+r, math.Min(px, x+w-r))
	cy := math.Max(y+r, math.Min(py, y+h-r))
	dist := math.Hypot(px-cx, py-cy) - r
	if dist <= -0.5 {
		return 1
	}
	if dist >= 0.5 {
		return 0
	}
	return 0.5 - dist
}

func drawCircle(img *image.NRGBA, cx, cy, r float64, c color.NRGBA) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy) - r
			if d < 0.75 {
				a := clamp01(0.75 - d)
				blendPixel(img, x, y, c, a)
			}
		}
	}
}

func drawLine(img *image.NRGBA, x1, y1, x2, y2, width float64, c color.NRGBA) {
	dx, dy := x2-x1, y2-y1
	lenSq := dx*dx + dy*dy
	if lenSq == 0 {
		return
	}
	half := width / 2
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			t := ((px-x1)*dx + (py-y1)*dy) / lenSq
			if t < 0 {
				t = 0
			} else if t > 1 {
				t = 1
			}
			dist := math.Hypot(px-(x1+t*dx), py-(y1+t*dy)) - half
			if dist < 0.75 {
				blendPixel(img, x, y, c, clamp01(0.75-dist))
			}
		}
	}
}

func drawSparkle(img *image.NRGBA, cx, cy, outerR, innerR float64, c color.NRGBA) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			dx := math.Abs(float64(x) + 0.5 - cx)
			dy := math.Abs(float64(y) + 0.5 - cy)
			if dx > outerR+1 || dy > outerR+1 {
				continue
			}
			// 星形隐函数：在轴线上延伸至 outerR，对角线收敛至 innerR
			val := math.Pow(dx/outerR, 0.55) + math.Pow(dy/outerR, 0.55)
			limit := 1.0 + (innerR / outerR * 0.25)
			if val <= limit {
				alpha := clamp01((limit - val) * 6)
				blendPixel(img, x, y, c, alpha)
			}
		}
	}
}

func blendPixel(img *image.NRGBA, x, y int, src color.NRGBA, coverage float64) {
	dst := img.NRGBAAt(x, y)
	sa := (float64(src.A) / 255.0) * coverage
	da := float64(dst.A) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 0 {
		return
	}
	blend := func(sc, dc uint8) uint8 {
		v := (float64(sc)*sa + float64(dc)*da*(1-sa)) / outA
		if v > 255 {
			return 255
		}
		return uint8(v)
	}
	img.SetNRGBA(x, y, color.NRGBA{
		R: blend(src.R, dst.R),
		G: blend(src.G, dst.G),
		B: blend(src.B, dst.B),
		A: uint8(clamp01(outA) * 255),
	})
}

func lerpUint8(a, b uint8, t float64) uint8 {
	return uint8(float64(a) + (float64(b)-float64(a))*clamp01(t))
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
