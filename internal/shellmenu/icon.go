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

// 标准 Windows 多分辨率 ICO 尺寸集合，覆盖任务栏、标题栏、右键菜单与高 DPI 桌面。
var iconSizes = []int{16, 32, 48, 64, 256}

// EnsureIconFile 在指定目录生成多分辨率高清 Gix 专属图标 gix.ico（零外部依赖）。
func EnsureIconFile(dir string) (string, error) {
	iconPath := filepath.Join(dir, "gix.ico")
	data, err := IconICOBytes()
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

// IconICOBytes 生成包含 16/32/48/64/256 多尺寸 PNG-in-ICO 的高清图标字节。
func IconICOBytes() ([]byte, error) {
	return generateGixICO()
}

// IconSVG 返回与 ICO 视觉完全一致的极简矢量 SVG 图标（用于浏览器无损高 DPI favicon）。
func IconSVG() string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">
  <defs>
    <linearGradient id="gix-bg" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#27272b"/>
      <stop offset="100%" stop-color="#121215"/>
    </linearGradient>
  </defs>
  <rect x="2" y="2" width="60" height="60" rx="15" fill="url(#gix-bg)"/>
  <rect x="2.75" y="2.75" width="58.5" height="58.5" rx="14.25" fill="none" stroke="rgba(255,255,255,0.12)" stroke-width="1.5"/>
  <path d="M22 18 L22 46" fill="none" stroke="#f8fafc" stroke-width="5.2" stroke-linecap="round"/>
  <path d="M22 42 C22 30 39 33 42 21" fill="none" stroke="#f8fafc" stroke-width="4.8" stroke-linecap="round"/>
  <circle cx="22" cy="18" r="5.8" fill="#f8fafc"/>
  <circle cx="22" cy="18" r="2.2" fill="#18181b"/>
  <circle cx="22" cy="46" r="5.6" fill="#f8fafc"/>
  <circle cx="42" cy="21" r="6.4" fill="#3b82f6"/>
  <circle cx="42" cy="21" r="2.3" fill="#eff6ff"/>
</svg>`
}

// RenderIconPNG 生成指定尺寸的高清 PNG（供预览与测试使用）。
func RenderIconPNG(size int) ([]byte, error) {
	img := renderGixImage(size)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func generateGixICO() ([]byte, error) {
	pngBlobs := make([][]byte, 0, len(iconSizes))
	for _, sz := range iconSizes {
		blob, err := RenderIconPNG(sz)
		if err != nil {
			return nil, err
		}
		pngBlobs = append(pngBlobs, blob)
	}

	// 标准多图 ICO 容器头（6 字节 ICONDIR + N*16 字节 ICONDIRENTRY + 各 PNG 载荷）
	var ico bytes.Buffer
	_ = binary.Write(&ico, binary.LittleEndian, uint16(0))                // reserved
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1))                // type = ICO
	_ = binary.Write(&ico, binary.LittleEndian, uint16(len(iconSizes)))   // image count

	offset := uint32(6 + 16*len(iconSizes))
	for i, sz := range iconSizes {
		dim := byte(sz)
		if sz >= 256 {
			dim = 0 // ICO 规范：256px 用 0 表示
		}
		ico.WriteByte(dim) // width
		ico.WriteByte(dim) // height
		ico.WriteByte(0)   // palette
		ico.WriteByte(0)   // reserved
		_ = binary.Write(&ico, binary.LittleEndian, uint16(1))
		_ = binary.Write(&ico, binary.LittleEndian, uint16(32))
		_ = binary.Write(&ico, binary.LittleEndian, uint32(len(pngBlobs[i])))
		_ = binary.Write(&ico, binary.LittleEndian, offset)
		offset += uint32(len(pngBlobs[i]))
	}
	for _, blob := range pngBlobs {
		ico.Write(blob)
	}
	return ico.Bytes(), nil
}

type vec2 struct {
	x, y float64
}

// 预采样三次贝塞尔分支曲线：M 22 42 C 22 30, 39 33, 42 21
var branchCurvePts = sampleCubicBezier(
	vec2{22, 42},
	vec2{22, 30},
	vec2{39, 33},
	vec2{42, 21},
	40,
)

func sampleCubicBezier(p0, p1, p2, p3 vec2, steps int) []vec2 {
	pts := make([]vec2, steps+1)
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u := 1 - t
		x := u*u*u*p0.x + 3*u*u*t*p1.x + 3*u*t*t*p2.x + t*t*t*p3.x
		y := u*u*u*p0.y + 3*u*u*t*p1.y + 3*u*t*t*p2.y + t*t*t*p3.y
		pts[i] = vec2{x, y}
	}
	return pts
}

// renderGixImage 使用 4x4 超采样抗锯齿在 64x64 矢量坐标空间内精确栅格化目标尺寸。
func renderGixImage(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	// 256px 使用 2x2 超采样已足够平滑且编码更快，小尺寸使用 4x4 极致锐利
	ss := 4
	if size >= 128 {
		ss = 2
	}
	invSamples := 1.0 / float64(ss*ss)
	scale := 64.0 / float64(size)

	// 小尺寸（16px）略微加粗笔画防止发细发虚
	strokeBoost := 1.0
	if size <= 16 {
		strokeBoost = 1.18
	} else if size <= 32 {
		strokeBoost = 1.06
	}

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var accR, accG, accB, accA float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					px := (float64(x) + (float64(sx)+0.5)/float64(ss)) * scale
					py := (float64(y) + (float64(sy)+0.5)/float64(ss)) * scale
					r, g, b, a := sampleGixPixel(px, py, strokeBoost)
					accR += r * a
					accG += g * a
					accB += b * a
					accA += a
				}
			}
			avgA := accA * invSamples
			if avgA <= 0.001 {
				continue
			}
			outR := (accR * invSamples) / avgA
			outG := (accG * invSamples) / avgA
			outB := (accB * invSamples) / avgA
			img.SetNRGBA(x, y, color.NRGBA{
				R: clampByte(outR),
				G: clampByte(outG),
				B: clampByte(outB),
				A: clampByte(avgA * 255.0),
			})
		}
	}
	return img
}

// sampleGixPixel 在 64x64 矢量坐标系采样单个子像素颜色 (r,g,b in 0..255, a in 0..1)。
func sampleGixPixel(px, py, strokeBoost float64) (float64, float64, float64, float64) {
	// 1. 圆角矩形底板 (x=2, y=2, w=60, h=60, r=15)
	bgSDF := roundedRectSDF(px, py, 2, 2, 60, 60, 15)
	if bgSDF > 0 {
		return 0, 0, 0, 0
	}

	// 垂直微妙炭灰渐变：顶部 #27272B -> 底部 #121215
	t := clamp01((py - 2.0) / 60.0)
	r := 39.0 + (18.0-39.0)*t
	g := 39.0 + (18.0-39.0)*t
	b := 43.0 + (21.0-43.0)*t

	// 极细柔和内描边提升深/浅任务栏边界清晰度
	if bgSDF > -1.4 {
		r = r*0.88 + 255.0*0.12
		g = g*0.88 + 255.0*0.12
		b = b*0.88 + 255.0*0.12
	}

	// 2. 主干竖线与贝塞尔分支曲线（纯白 #F8FAFC）
	trunkDist := distToSegment(px, py, 22, 18, 22, 46)
	curveDist := distToPolyline(px, py, branchCurvePts)
	if trunkDist <= 2.6*strokeBoost || curveDist <= 2.4*strokeBoost {
		r, g, b = 248, 250, 252
	}

	// 3. 左上主节点（纯白圆环）
	dTop := math.Hypot(px-22, py-18)
	if dTop <= 5.8*strokeBoost {
		if dTop <= 2.2*strokeBoost {
			r, g, b = 24, 24, 27
		} else {
			r, g, b = 248, 250, 252
		}
	}

	// 4. 左下主节点（纯白实心圆）
	if math.Hypot(px-22, py-46) <= 5.6*strokeBoost {
		r, g, b = 248, 250, 252
	}

	// 5. 右上分支焦点节点（克制 Cobalt Blue #3B82F6 + 浅亮中心点）
	dRight := math.Hypot(px-42, py-21)
	if dRight <= 6.4*strokeBoost {
		if dRight <= 2.3*strokeBoost {
			r, g, b = 239, 246, 255
		} else {
			r, g, b = 59, 130, 246
		}
	}

	return r, g, b, 1.0
}

func roundedRectSDF(px, py, x, y, w, h, r float64) float64 {
	cx := math.Max(x+r, math.Min(px, x+w-r))
	cy := math.Max(y+r, math.Min(py, y+h-r))
	return math.Hypot(px-cx, py-cy) - r
}

func distToSegment(px, py, x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	lenSq := dx*dx + dy*dy
	if lenSq == 0 {
		return math.Hypot(px-x1, py-y1)
	}
	t := ((px-x1)*dx + (py-y1)*dy) / lenSq
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
}

func distToPolyline(px, py float64, pts []vec2) float64 {
	best := math.MaxFloat64
	for i := 0; i < len(pts)-1; i++ {
		d := distToSegment(px, py, pts[i].x, pts[i].y, pts[i+1].x, pts[i+1].y)
		if d < best {
			best = d
		}
	}
	return best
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

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}
