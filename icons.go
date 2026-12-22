package main

import (
	"bytes"
	"image/color"
	"image/png"

	"github.com/egoist/mygo/ui"
)

var (
	svgVoice = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round">
<path stroke-width="2.4" d="M18.8 4.7C17 2.9 14.7 2 12 2C6.3 2 2 6.2 2 11.6C2 14.2 2.9 16.4 4.5 18.1L3.5 22.7L8.5 20.7C9.7 21.1 10.8 21.3 12 21.3C17.5 21.3 21.7 17.1 21.7 11.7"/>
<path stroke-width="2.2" d="M8.4 11V12.4M12.6 8.5V14.9M16.8 9.9V13.5"/>
</svg>`))

	svgCheck = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>`))

	svgClose = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/></svg>`))

	svgCheckCircle = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><polyline points="9 12 11 14 15 10"/></svg>`))

	svgAlert = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><line x1="12" y1="8" x2="12" y2="12"/><line x1="12" y1="16" x2="12.01" y2="16"/></svg>`))
)

// renderTrayIconPNG rasterizes an SVG into a Retina PNG for the macOS menu bar.
func renderTrayIconPNG(svg *ui.SVG, size int, c color.Color) []byte {
	img := svg.Image(size, size, c)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}
