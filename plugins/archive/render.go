package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	xdraw "golang.org/x/image/draw"

	_ "golang.org/x/image/webp"
	_ "image/gif"
	_ "image/jpeg"
)

const (
	canvasWidth     = 900
	canvasMargin    = 32
	contentWidth    = canvasWidth - 2*canvasMargin
	maxImageWidth   = contentWidth
	maxCanvasHeight = 12000

	querySize = 32
	metaSize  = 21
	tagSize   = 23
)

var (
	queryColor    = color.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 0xff}
	entryTagColor = color.RGBA{R: 0x4b, G: 0x55, B: 0x63, A: 0xff}
	lineColor     = color.RGBA{R: 0xe4, G: 0xe7, B: 0xec, A: 0xff}
)

// fontFiles lists common CJK fonts. The Windows service host is the primary
// deployment target; the Linux paths keep local development working.
var fontFiles = []string{
	`C:\Windows\Fonts\msyh.ttc`,
	`C:\Windows\Fonts\msyhbd.ttc`,
	`C:\Windows\Fonts\simhei.ttf`,
	`C:\Windows\Fonts\simsun.ttc`,
	`C:\Windows\Fonts\Deng.ttf`,
	"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
	"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
	"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
}

type fonts struct {
	query font.Face
	meta  font.Face
	tag   font.Face
}

func loadFonts() (*fonts, func(), error) {
	raw, err := readFirstFont()
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parseFont(raw)
	if err != nil {
		return nil, nil, err
	}
	newFace := func(size float64) (font.Face, error) {
		return opentype.NewFace(parsed, &opentype.FaceOptions{
			Size: size, DPI: 72, Hinting: font.HintingFull,
		})
	}
	query, err := newFace(querySize)
	if err != nil {
		return nil, nil, err
	}
	meta, err := newFace(metaSize)
	if err != nil {
		_ = query.Close()
		return nil, nil, err
	}
	tag, err := newFace(tagSize)
	if err != nil {
		_ = query.Close()
		_ = meta.Close()
		return nil, nil, err
	}
	cleanup := func() {
		_ = query.Close()
		_ = meta.Close()
		_ = tag.Close()
	}
	return &fonts{query: query, meta: meta, tag: tag}, cleanup, nil
}

func readFirstFont() ([]byte, error) {
	for _, path := range fontFiles {
		raw, err := os.ReadFile(path)
		if err == nil && len(raw) > 0 {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("找不到可用的中文字体，请在服务器安装微软雅黑或思源黑体")
}

func parseFont(raw []byte) (*sfnt.Font, error) {
	if parsed, err := opentype.Parse(raw); err == nil {
		return parsed, nil
	}
	collection, err := opentype.ParseCollection(raw)
	if err != nil {
		return nil, fmt.Errorf("解析字体失败：%w", err)
	}
	if collection.NumFonts() == 0 {
		return nil, fmt.Errorf("字体集合为空")
	}
	return collection.Font(0)
}

type layoutItem struct {
	entry    Entry
	width    int
	height   int
	tagLines []string
}

// ImageLoader returns the stored bytes for one entry. It is called separately
// for layout and drawing so the renderer never holds every image at once.
type ImageLoader func(index int) ([]byte, error)

// RenderEntries draws matching entries into one tall PNG in archive order.
// The searched tags are drawn once at the very top; each entry then shows only
// its other tags followed by the image, because repeating the searched tags on
// every entry is noise. Rendering stops at the canvas height limit; the
// returned count reports how many entries were actually drawn so the caller can
// continue with the next image.
func RenderEntries(queryTags []string, entries []Entry, load ImageLoader) ([]byte, int, error) {
	if len(entries) == 0 {
		return nil, 0, fmt.Errorf("没有可渲染的内容")
	}
	faceSet, cleanup, err := loadFonts()
	if err != nil {
		return nil, 0, err
	}
	defer cleanup()

	titleText := strings.Join(queryTags, " ")
	if strings.TrimSpace(titleText) == "" {
		titleText = "史官 · 历史档案"
	}
	queryLines := wrapText(faceSet.query, titleText, contentWidth)
	headerHeight := canvasMargin + len(queryLines)*(querySize+8) + 16

	items := make([]layoutItem, 0, len(entries))
	totalHeight := headerHeight
	for index, entry := range entries {
		item := layoutItem{entry: entry}
		if load != nil {
			if raw, err := load(index); err == nil && len(raw) > 0 {
				if config, _, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil {
					item.width, item.height = scaleToWidth(config.Width, config.Height, maxImageWidth)
					// A single extremely tall image must still fit on a page,
					// otherwise nothing can be rendered at all.
					if limit := maxCanvasHeight - headerHeight - canvasMargin; item.height > limit {
						if limit <= 0 {
							item.width, item.height = 0, 0
						} else {
							ratio := float64(limit) / float64(item.height)
							item.height = limit
							item.width = int(float64(item.width)*ratio + 0.5)
							if item.width < 1 {
								item.width = 1
							}
						}
					}
				}
			}
		}
		item.tagLines = wrapText(faceSet.tag, strings.Join(remainingTags(entry.Tags, queryTags), " "), contentWidth)
		height := 0
		if len(item.tagLines) > 0 {
			height = len(item.tagLines)*(tagSize+6) + 12
		}
		if item.height > 0 {
			height += item.height
		}
		if totalHeight+height+canvasMargin > maxCanvasHeight {
			break
		}
		totalHeight += height + 28
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil, 0, fmt.Errorf("没有可渲染的图片")
	}
	if totalHeight > maxCanvasHeight {
		totalHeight = maxCanvasHeight
	}
	canvas := image.NewRGBA(image.Rect(0, 0, canvasWidth, totalHeight))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)

	drawer := &font.Drawer{Dst: canvas, Src: image.NewUniform(queryColor), Face: faceSet.query}
	y := canvasMargin
	for _, line := range queryLines {
		y += querySize + 8
		drawer.Dot = fixed.P(canvasMargin, y)
		drawer.DrawString(line)
	}
	y += 16

	for index, item := range items {
		y = drawEntry(canvas, faceSet, item, index, y, load)
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, canvas); err != nil {
		return nil, 0, fmt.Errorf("编码历史图片失败：%w", err)
	}
	return buffer.Bytes(), len(items), nil
}

func drawEntry(canvas *image.RGBA, faceSet *fonts, item layoutItem, index, y int, load ImageLoader) int {
	if index > 0 {
		line := image.NewUniform(lineColor)
		draw.Draw(canvas, image.Rect(canvasMargin, y-12, canvasWidth-canvasMargin, y-11), line, image.Point{}, draw.Src)
	}
	if len(item.tagLines) > 0 {
		drawer := &font.Drawer{Dst: canvas, Src: image.NewUniform(entryTagColor), Face: faceSet.tag}
		for _, line := range item.tagLines {
			y += tagSize + 6
			drawer.Dot = fixed.P(canvasMargin, y)
			drawer.DrawString(line)
		}
		y += 12
	}
	if load != nil && item.width > 0 && item.height > 0 {
		if raw, err := load(index); err == nil {
			if decoded, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
				rect := image.Rect(canvasMargin, y, canvasMargin+item.width, y+item.height)
				xdraw.CatmullRom.Scale(canvas, rect, decoded, decoded.Bounds(), draw.Src, nil)
				y += item.height
			}
		}
	}
	return y + 28
}

// remainingTags returns the entry tags that were not part of the query. The
// query tags are already shown in the image header, so repeating them under
// every entry adds no information.
func remainingTags(tags, queryTags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	skip := make(map[string]struct{}, len(queryTags))
	for _, tag := range queryTags {
		if tag = strings.TrimSpace(tag); tag != "" {
			skip[strings.ToLower(tag)] = struct{}{}
		}
	}
	remaining := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		if _, ok := skip[strings.ToLower(tag)]; ok {
			continue
		}
		remaining = append(remaining, tag)
	}
	return remaining
}

// scaleSize fits an image inside the given box and is used for thumbnails.
func scaleSize(width, height, maxWidth, maxHeight int) (int, int) {
	if width <= 0 || height <= 0 {
		return 0, 0
	}
	scale := 1.0
	if width > maxWidth {
		scale = float64(maxWidth) / float64(width)
	}
	if float64(height)*scale > float64(maxHeight) {
		scale = float64(maxHeight) / float64(height)
	}
	return int(float64(width) * scale), int(float64(height) * scale)
}

// scaleToWidth scales an image so it spans the full content width. Height
// follows the original aspect ratio, so tall screenshots stay readable instead
// of shrinking to fit a fixed height cap.
func scaleToWidth(width, height, target int) (int, int) {
	if width <= 0 || height <= 0 || target <= 0 {
		return 0, 0
	}
	scaled := int(float64(height)*float64(target)/float64(width) + 0.5)
	if scaled < 1 {
		scaled = 1
	}
	return target, scaled
}

func wrapText(face font.Face, text string, width int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	var lines []string
	var builder strings.Builder
	current := 0
	for _, r := range text {
		w := font.MeasureString(face, string(r)).Ceil()
		if r == '\n' {
			lines = append(lines, builder.String())
			builder.Reset()
			current = 0
			continue
		}
		if current+w > width && builder.Len() > 0 {
			lines = append(lines, builder.String())
			builder.Reset()
			current = 0
		}
		builder.WriteRune(r)
		current += w
	}
	if builder.Len() > 0 {
		lines = append(lines, builder.String())
	}
	return lines
}

// NormalizeImage validates an uploaded image and re-encodes it as PNG so the
// archive renderer never has to guess a format later.
func NormalizeImage(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("图片为空")
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("无法识别图片格式")
	}
	if config.Width <= 0 || config.Height <= 0 {
		return nil, fmt.Errorf("图片尺寸无效")
	}
	if int64(config.Width)*int64(config.Height) > 12_000_000 {
		return nil, fmt.Errorf("图片分辨率过大")
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("无法解码图片")
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, decoded); err != nil {
		return nil, fmt.Errorf("转换图片失败")
	}
	return buffer.Bytes(), nil
}
