package opsagent

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
)

// 图片进入模型/附件库前的统一“高清压缩”策略（参考 ZCode 的 budget 思路，按面板场景收敛）：
//   - 长边最大 1800px：保留截图/照片的可读细节，又能把常见 4K 截图压到可接受体积；
//   - 压缩后原始字节不超过 1.6MB（base64 后约 2.1MB），避免多图消息把请求撑爆；
//   - 优先保持原格式；PNG 压不下去时转 JPEG（透明区域铺白底）。

const (
	// MaxImageDimension 图片长边上限（高清压缩的第一道约束）。
	MaxImageDimension = 1800
	// MaxImageBytes 压缩后图片原始字节上限（不是 base64 后的大小）。
	MaxImageBytes = 1600 * 1024
	// MaxImageInputBytes 单次读取/上传的原始图片上限，防止大文件打爆内存。
	MaxImageInputBytes = 20 * 1024 * 1024
	// ThumbImageDimension 列表/气泡缩略图长边。
	ThumbImageDimension = 320
)

var imageQualitySteps = []int{85, 75, 65, 55, 45, 35}
var imageEdgeSteps = []int{MaxImageDimension, 1600, 1350, 1100, 900, 700, 520, 360}

// PreparedImage 压缩后的图片成品与元信息。
type PreparedImage struct {
	Data            []byte
	MimeType        string
	Width           int
	Height          int
	OriginalWidth   int
	OriginalHeight  int
	OriginalSize    int64
	TransformedSize int64
	Resized         bool
	Compressed      bool
	Strategy        string
}

// PrepareImage 把任意受支持的图片压缩到模型预算内；已是小图且体积达标时直接透传原图。
func PrepareImage(data []byte, declaredMime string) (*PreparedImage, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("图片内容为空")
	}
	if len(data) > MaxImageInputBytes {
		return nil, fmt.Errorf("图片超过 %dMB，请先裁剪后再上传", MaxImageInputBytes/1024/1024)
	}
	mime := detectImageMime(data, declaredMime)
	if mime == "" {
		return nil, fmt.Errorf("不支持的图片格式（支持 JPEG / PNG / GIF / WebP）")
	}
	if mime == "image/webp" {
		// 标准库没有 WebP 解码器：小图直接透传，大图无法可靠缩放，给出明确提示。
		if len(data) <= MaxImageBytes {
			return &PreparedImage{Data: data, MimeType: mime, OriginalSize: int64(len(data)),
				TransformedSize: int64(len(data)), Strategy: "original"}, nil
		}
		return nil, fmt.Errorf("WebP 图片超过体积上限且当前环境不支持重新编码，请改用 PNG/JPEG")
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		if int64(cfg.Width)*int64(cfg.Height) > 40_000_000 {
			return nil, fmt.Errorf("图片像素过大（%dx%d），请先裁剪后再上传", cfg.Width, cfg.Height)
		}
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("图片解码失败: %w", err)
	}
	b := img.Bounds()
	ow, oh := b.Dx(), b.Dy()
	if ow <= 0 || oh <= 0 {
		return nil, fmt.Errorf("图片尺寸非法")
	}
	base := &PreparedImage{
		OriginalWidth: ow, OriginalHeight: oh, OriginalSize: int64(len(data)),
		MimeType: mime,
	}
	if longestEdge(ow, oh) <= MaxImageDimension && len(data) <= MaxImageBytes {
		base.Data = data
		base.Width, base.Height = ow, oh
		base.TransformedSize = int64(len(data))
		base.Strategy = "original"
		return base, nil
	}

	for _, edge := range imageEdgeSteps {
		if edge > MaxImageDimension {
			continue
		}
		scaled := resizeToFit(img, edge)
		w, h := scaled.Bounds().Dx(), scaled.Bounds().Dy()
		// 保持原格式优先；PNG 体积压不下去再转 JPEG。
		if mime == "image/png" || mime == "image/gif" {
			if out, err := encodePNG(scaled); err == nil && len(out) <= MaxImageBytes {
				return imageResult(out, "image/png", w, h, base, "png-optimized"), nil
			}
		}
		// JPEG 编码源只准备一次：透明图统一铺白底，避免每个质量档重复合成。
		jpegSrc := scaled
		if mime != "image/jpeg" {
			jpegSrc = flattenWhite(scaled)
		}
		for _, q := range imageQualitySteps {
			if out, err := encodeJPEGImage(jpegSrc, q); err == nil && len(out) <= MaxImageBytes {
				return imageResult(out, "image/jpeg", w, h, base, fmt.Sprintf("jpeg-q%d", q)), nil
			}
		}
	}
	return nil, fmt.Errorf("图片压缩后仍超过 %dKB 上限，请裁剪后重试", MaxImageBytes/1024)
}

// PrepThumb 由压缩成品生成 320px JPEG 缩略图（列表/气泡展示用，避免每张都拉原图）。
func PrepThumb(data []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	scaled := resizeToFit(img, ThumbImageDimension)
	flat := flattenWhite(scaled)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, flat, &jpeg.Options{Quality: 72}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func imageResult(data []byte, mime string, w, h int, base *PreparedImage, strategy string) *PreparedImage {
	origMime := base.MimeType
	base.Data = data
	base.MimeType = mime
	base.Width, base.Height = w, h
	base.TransformedSize = int64(len(data))
	base.Resized = w != base.OriginalWidth || h != base.OriginalHeight
	base.Compressed = len(data) < int(base.OriginalSize) || mime != origMime
	base.Strategy = strategy
	return base
}

func longestEdge(w, h int) int {
	if w > h {
		return w
	}
	return h
}

func detectImageMime(data []byte, declared string) string {
	ct := http.DetectContentType(data)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	if strings.HasPrefix(ct, "image/") {
		if ct == "image/jpg" {
			return "image/jpeg"
		}
		if ct == "image/webp" || ct == "image/jpeg" || ct == "image/png" || ct == "image/gif" {
			return ct
		}
	}
	// WebP 的 RIFF....WEBP 魔数（部分 Go 版本的 DetectContentType 不识别）。
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	d := strings.ToLower(strings.TrimSpace(declared))
	if d == "image/jpg" {
		d = "image/jpeg"
	}
	if d == "image/webp" || d == "image/jpeg" || d == "image/png" || d == "image/gif" {
		return d
	}
	return ""
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeJPEGImage(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func flattenWhite(src image.Image) image.Image {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}

// resizeToFit 双线性缩放（标准库无高质量缩放器；双线性对截图文字与照片都足够，
// 且避免为了一个缩放函数引入额外依赖）。长边不超过 maxEdge 时原样返回。
func resizeToFit(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxEdge && h <= maxEdge {
		return src
	}
	scale := float64(maxEdge) / float64(longestEdge(w, h))
	nw, nh := int(float64(w)*scale+0.5), int(float64(h)*scale+0.5)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	// 把目标像素中心映射回源坐标，做四点双线性插值。
	for y := 0; y < nh; y++ {
		sy := (float64(y)+0.5)/scale - 0.5
		y0 := int(sy)
		dy := sy - float64(y0)
		if y0 < 0 {
			y0, dy = 0, 0
		}
		if y0 >= h-1 {
			y0, dy = h-1, 0
		}
		y1 := y0 + 1
		if y1 >= h {
			y1 = h - 1
		}
		for x := 0; x < nw; x++ {
			sx := (float64(x)+0.5)/scale - 0.5
			x0 := int(sx)
			dx := sx - float64(x0)
			if x0 < 0 {
				x0, dx = 0, 0
			}
			if x0 >= w-1 {
				x0, dx = w-1, 0
			}
			x1 := x0 + 1
			if x1 >= w {
				x1 = w - 1
			}
			r00, g00, b00, a00 := rgbaAt(src, b.Min.X+x0, b.Min.Y+y0)
			r10, g10, b10, a10 := rgbaAt(src, b.Min.X+x1, b.Min.Y+y0)
			r01, g01, b01, a01 := rgbaAt(src, b.Min.X+x0, b.Min.Y+y1)
			r11, g11, b11, a11 := rgbaAt(src, b.Min.X+x1, b.Min.Y+y1)
			r := bilinear(r00, r10, r01, r11, dx, dy)
			g := bilinear(g00, g10, g01, g11, dx, dy)
			bl := bilinear(b00, b10, b01, b11, dx, dy)
			a := bilinear(a00, a10, a01, a11, dx, dy)
			dst.SetRGBA(x, y, color.RGBA{R: r, G: g, B: bl, A: a})
		}
	}
	return dst
}

func rgbaAt(img image.Image, x, y int) (uint8, uint8, uint8, uint8) {
	r, g, b, a := img.At(x, y).RGBA()
	return uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)
}

func bilinear(c00, c10, c01, c11 uint8, dx, dy float64) uint8 {
	v := float64(c00)*(1-dx)*(1-dy) + float64(c10)*dx*(1-dy) + float64(c01)*(1-dx)*dy + float64(c11)*dx*dy
	if v < 0 {
		v = 0
	}
	if v > 255 {
		v = 255
	}
	return uint8(v + 0.5)
}
