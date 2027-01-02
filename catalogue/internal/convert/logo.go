package convert

import (
	"bytes"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"

	"github.com/Disdemon/DokForge/templates"
)

// logoSide is how wide and high a logo is stored: twice what the
// marketplace shows, for sharp screens.
const logoSide = 96

// ReadLogo reads a logo as the catalogue keeps it: an SVG as it is, and any
// other picture as a small PNG. It returns nothing for one that cannot be
// read, or stays too large.
func ReadLogo(p string) (ext string, data []byte) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", nil
	}
	if strings.EqualFold(filepath.Ext(p), ".svg") {
		if len(raw) > templates.MaxLogoSize || !bytes.Contains(raw, []byte("<svg")) {
			return "", nil
		}
		// As git keeps it, so that the index is the same on every machine.
		return ".svg", bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", nil
	}
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&out, shrink(src, logoSide)); err != nil || out.Len() > templates.MaxLogoSize {
		return "", nil
	}
	return ".png", out.Bytes()
}

// shrink fits a picture into a square, each pixel the average of those it
// stands for.
func shrink(src image.Image, side int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= side && h <= side {
		return src
	}
	nw, nh := side, side
	if w > h {
		nh = max(1, h*side/w)
	} else {
		nw = max(1, w*side/h)
	}
	out := image.NewNRGBA64(image.Rect(0, 0, nw, nh))
	for y := range nh {
		for x := range nw {
			var r, g, bl, a, n uint64
			for sy := y * h / nh; sy < max((y+1)*h/nh, y*h/nh+1); sy++ {
				for sx := x * w / nw; sx < max((x+1)*w/nw, x*w/nw+1); sx++ {
					cr, cg, cb, ca := src.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					r, g, bl, a, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca), n+1
				}
			}
			out.Set(x, y, color.RGBA64{uint16(r / n), uint16(g / n), uint16(bl / n), uint16(a / n)})
		}
	}
	small := image.NewNRGBA(out.Bounds())
	for y := range nh {
		for x := range nw {
			small.Set(x, y, out.At(x, y))
		}
	}
	return small
}
