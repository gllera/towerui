package web

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
)

// serveIcon draws the 180x180 home-screen icon (iOS wants a PNG): three rack slots on a dark
// plate, the top two lit green, like static/icon.svg.
func serveIcon(w http.ResponseWriter, _ *http.Request) {
	const n = 180
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{0x17, 0x1d, 0x24, 0xff}}, image.Point{}, draw.Src)
	slot := &image.Uniform{color.RGBA{0x28, 0x32, 0x3c, 0xff}}
	lit, unlit := color.RGBA{0x3f, 0xd2, 0x7e, 0xff}, color.RGBA{0x4a, 0x56, 0x61, 0xff}
	for i := 0; i < 3; i++ {
		y := 42 + i*35
		draw.Draw(img, image.Rect(34, y, n-34, y+26), slot, image.Point{}, draw.Src)
		c := lit
		if i == 2 {
			c = unlit
		}
		for dy := -6; dy <= 6; dy++ {
			for dx := -6; dx <= 6; dx++ {
				if dx*dx+dy*dy <= 36 {
					img.Set(52+dx, y+13+dy, c)
				}
			}
		}
	}
	w.Header().Set("Content-Type", "image/png")
	_ = png.Encode(w, img) // it fails only on a write to a client that is gone
}

// manifest is the web app manifest; its icon URLs carry the static version.
func manifest() string {
	return `{"name":"Tower","short_name":"Tower","start_url":"/","display":"standalone",
"background_color":"#0f1115","theme_color":"#1f4ed8",
"icons":[{"src":"` + assetPath("icon-180.png") + `","sizes":"180x180","type":"image/png"},{"src":"` + assetPath("icon.svg") + `","sizes":"any","type":"image/svg+xml"}]}`
}

func serveManifest(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write([]byte(manifest()))
}
