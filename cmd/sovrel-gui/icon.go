//go:build darwin || windows

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

func appIcon() []byte {
	const size = 96
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	segments := [][4]float64{
		{66, 27, 38, 27}, {38, 27, 28, 38}, {28, 38, 38, 48},
		{38, 48, 58, 48}, {58, 48, 68, 58}, {68, 58, 58, 69}, {58, 69, 29, 69},
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			cx := math.Max(18, math.Min(78, px))
			cy := math.Max(18, math.Min(78, py))
			if math.Hypot(px-cx, py-cy) > 18 {
				continue
			}
			shade := uint8(float64(y) * 0.24)
			pixel := color.NRGBA{R: 18, G: 94 + shade/2, B: 111 + shade/3, A: 255}
			for _, part := range segments {
				if distanceToSegment(px, py, part) <= 5.2 {
					pixel = color.NRGBA{R: 236, G: 255, B: 251, A: 255}
					break
				}
			}
			img.SetNRGBA(x, y, pixel)
		}
	}
	var output bytes.Buffer
	_ = png.Encode(&output, img)
	return output.Bytes()
}

func distanceToSegment(x, y float64, part [4]float64) float64 {
	dx, dy := part[2]-part[0], part[3]-part[1]
	t := ((x-part[0])*dx + (y-part[1])*dy) / (dx*dx + dy*dy)
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(x-part[0]-t*dx, y-part[1]-t*dy)
}
