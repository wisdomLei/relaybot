package main

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"

	xdraw "golang.org/x/image/draw"
)

const thumbMaxSide = 480

// MakeThumbnail decodes an image and re-encodes it as a small JPEG for the
// console grid. The original image is kept untouched for queries.
func MakeThumbnail(data []byte, maxSide int) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("图片为空")
	}
	if maxSide <= 0 {
		maxSide = thumbMaxSide
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("无法解码图片")
	}
	bounds := decoded.Bounds()
	width, height := scaleSize(bounds.Dx(), bounds.Dy(), maxSide, maxSide)
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("图片尺寸无效")
	}
	thumb := image.NewRGBA(image.Rect(0, 0, width, height))
	xdraw.CatmullRom.Scale(thumb, thumb.Bounds(), decoded, bounds, draw.Src, nil)
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, thumb, &jpeg.Options{Quality: 82}); err != nil {
		return nil, fmt.Errorf("生成缩略图失败")
	}
	return buffer.Bytes(), nil
}
