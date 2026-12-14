package moment

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
)

// Colours of the marks: the panel draws them the same way.
var (
	markRed   = color.RGBA{229, 72, 77, 255}
	markWhite = color.RGBA{255, 255, 255, 255}
)

// Annotate draws the marks into a JPEG screenshot of a viewport of size vp
// (CSS pixels): red strokes with a thin white edge, and a numbered badge
// on each mark, like the panel shows them.
func Annotate(shot []byte, vp Size, marks []Mark) ([]byte, error) {
	src, err := jpeg.Decode(bytes.NewReader(shot))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	if b.Dx() == 0 || b.Dy() == 0 {
		return nil, errors.New("empty screenshot")
	}
	img := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(img, img.Bounds(), src, b.Min, draw.Src)
	s := 1.0
	if vp.W > 0 {
		s = float64(b.Dx()) / float64(vp.W)
	}
	for _, k := range marks {
		pts := make([]fpt, 0, len(k.Points))
		for _, p := range k.Points {
			pts = append(pts, fpt{p.X * s, p.Y * s})
		}
		if len(pts) == 0 {
			continue
		}
		segs, tri := shapeOf(k.Kind, pts, s)
		w := 3 * s
		// White edge first, then the red stroke on top.
		paintShape(img, segs, tri, w/2+1.5*s, markWhite)
		paintShape(img, segs, tri, w/2, markRed)
		badge(img, labelPoint(k.Kind, pts, s), k.N, s)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

type fpt struct{ x, y float64 }

type seg struct{ a, b fpt }

// shapeOf turns a mark into line segments and, for arrows, a head.
func shapeOf(kind string, pts []fpt, s float64) ([]seg, *[3]fpt) {
	var segs []seg
	switch kind {
	case MarkArrow:
		tail, head := pts[0], pts[len(pts)-1]
		dx, dy := head.x-tail.x, head.y-tail.y
		l := math.Hypot(dx, dy)
		if l < 1 {
			return []seg{{tail, tail}}, nil
		}
		ux, uy := dx/l, dy/l
		hl, hw := 16*s, 8*s
		if hl > l*0.6 {
			hl, hw = l*0.6, l*0.3
		}
		base := fpt{head.x - ux*hl, head.y - uy*hl}
		segs = append(segs, seg{tail, base})
		tri := [3]fpt{head, {base.x - uy*hw, base.y + ux*hw}, {base.x + uy*hw, base.y - ux*hw}}
		return segs, &tri
	case MarkBox:
		a, c := pts[0], pts[len(pts)-1]
		b, d := fpt{c.x, a.y}, fpt{a.x, c.y}
		return []seg{{a, b}, {b, c}, {c, d}, {d, a}}, nil
	default:
		if len(pts) == 1 {
			return []seg{{pts[0], pts[0]}}, nil
		}
		for i := 1; i < len(pts); i++ {
			segs = append(segs, seg{pts[i-1], pts[i]})
		}
		return segs, nil
	}
}

// labelPoint is where a mark's number goes: an arrow's tail, a box's top
// left corner, a freehand mark's first point.
func labelPoint(kind string, pts []fpt, s float64) fpt {
	p := pts[0]
	if kind == MarkBox {
		c := pts[len(pts)-1]
		p = fpt{math.Min(p.x, c.x), math.Min(p.y, c.y)}
	}
	return fpt{p.x - 4*s, p.y - 4*s}
}

// paintShape blends colour c over the pixels within r of the segments, or
// inside the arrow head, with anti-aliased edges. Coverage is the maximum
// over all parts, so joins aren't painted twice.
func paintShape(img *image.RGBA, segs []seg, tri *[3]fpt, r float64, c color.RGBA) {
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	grow := func(p fpt) {
		minX, maxX = math.Min(minX, p.x), math.Max(maxX, p.x)
		minY, maxY = math.Min(minY, p.y), math.Max(maxY, p.y)
	}
	for _, sg := range segs {
		grow(sg.a)
		grow(sg.b)
	}
	if tri != nil {
		for _, p := range tri {
			grow(p)
		}
	}
	bounds := img.Bounds()
	x0, y0 := max(int(math.Floor(minX-r-1)), bounds.Min.X), max(int(math.Floor(minY-r-1)), bounds.Min.Y)
	x1, y1 := min(int(math.Ceil(maxX+r+1)), bounds.Max.X-1), min(int(math.Ceil(maxY+r+1)), bounds.Max.Y-1)
	if x0 > x1 || y0 > y1 {
		return
	}
	w := x1 - x0 + 1
	cover := make([]float32, w*(y1-y0+1))
	set := func(x, y int, a float64) {
		if i := (y-y0)*w + (x - x0); float32(a) > cover[i] {
			cover[i] = float32(a)
		}
	}
	for _, sg := range segs {
		sx0, sy0 := max(int(math.Floor(math.Min(sg.a.x, sg.b.x)-r-1)), x0), max(int(math.Floor(math.Min(sg.a.y, sg.b.y)-r-1)), y0)
		sx1, sy1 := min(int(math.Ceil(math.Max(sg.a.x, sg.b.x)+r+1)), x1), min(int(math.Ceil(math.Max(sg.a.y, sg.b.y)+r+1)), y1)
		for y := sy0; y <= sy1; y++ {
			for x := sx0; x <= sx1; x++ {
				d := segDist(fpt{float64(x) + .5, float64(y) + .5}, sg)
				if a := r + .5 - d; a > 0 {
					set(x, y, math.Min(a, 1))
				}
			}
		}
	}
	if tri != nil {
		// The head, grown by r so the white edge surrounds it too.
		for y := y0; y <= y1; y++ {
			for x := x0; x <= x1; x++ {
				p := fpt{float64(x) + .5, float64(y) + .5}
				d := 0.0
				if !inTriangle(p, tri) {
					d = math.Min(segDist(p, seg{tri[0], tri[1]}), math.Min(segDist(p, seg{tri[1], tri[2]}), segDist(p, seg{tri[2], tri[0]})))
				}
				if a := r*0.5 + .5 - d; a > 0 {
					set(x, y, math.Min(a, 1))
				}
			}
		}
	}
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			if a := float64(cover[(y-y0)*w+(x-x0)]); a > 0 {
				blend(img, x, y, c, a)
			}
		}
	}
}

func blend(img *image.RGBA, x, y int, c color.RGBA, a float64) {
	i := img.PixOffset(x, y)
	px := img.Pix[i : i+4 : i+4]
	px[0] = uint8(float64(px[0])*(1-a) + float64(c.R)*a + .5)
	px[1] = uint8(float64(px[1])*(1-a) + float64(c.G)*a + .5)
	px[2] = uint8(float64(px[2])*(1-a) + float64(c.B)*a + .5)
	px[3] = 255
}

func segDist(p fpt, sg seg) float64 {
	dx, dy := sg.b.x-sg.a.x, sg.b.y-sg.a.y
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, ((p.x-sg.a.x)*dx+(p.y-sg.a.y)*dy)/l2))
	}
	return math.Hypot(p.x-(sg.a.x+t*dx), p.y-(sg.a.y+t*dy))
}

func inTriangle(p fpt, t *[3]fpt) bool {
	side := func(a, b fpt) float64 { return (b.x-a.x)*(p.y-a.y) - (b.y-a.y)*(p.x-a.x) }
	d1, d2, d3 := side(t[0], t[1]), side(t[1], t[2]), side(t[2], t[0])
	neg := d1 < 0 || d2 < 0 || d3 < 0
	pos := d1 > 0 || d2 > 0 || d3 > 0
	return !(neg && pos)
}

// badge draws a red disc with a white edge and the mark's number.
func badge(img *image.RGBA, at fpt, n int, s float64) {
	r := 10 * s
	b := img.Bounds()
	at.x = math.Max(r+2, math.Min(float64(b.Dx())-r-2, at.x))
	at.y = math.Max(r+2, math.Min(float64(b.Dy())-r-2, at.y))
	dot := []seg{{at, at}}
	paintShape(img, dot, nil, r+1.5*s, markWhite)
	paintShape(img, dot, nil, r, markRed)
	digits := itoa(n)
	if n < 0 || len(digits) > 2 {
		return
	}
	px := math.Max(1, math.Round(2.2*s))
	if len(digits) == 2 {
		px = math.Max(1, math.Round(1.6*s))
	}
	width := float64(len(digits)*4-1) * px
	x := at.x - width/2
	y := at.y - 2.5*px
	for _, d := range digits {
		g := glyphs[d-'0']
		for row := 0; row < 5; row++ {
			for col := 0; col < 3; col++ {
				if g[row]&(4>>col) == 0 {
					continue
				}
				fill(img, x+float64(col)*px, y+float64(row)*px, px, markWhite)
			}
		}
		x += 4 * px
	}
}

// fill paints a w×w square.
func fill(img *image.RGBA, x, y, w float64, c color.RGBA) {
	b := img.Bounds()
	for yy := int(math.Round(y)); yy < int(math.Round(y+w)); yy++ {
		for xx := int(math.Round(x)); xx < int(math.Round(x+w)); xx++ {
			if (image.Point{xx, yy}).In(b) {
				blend(img, xx, yy, c, 1)
			}
		}
	}
}

// glyphs are 3×5 bitmaps of the digits 0–9, one row per byte (bit 2 = left).
var glyphs = [10][5]byte{
	{7, 5, 5, 5, 7}, {2, 6, 2, 2, 7}, {7, 1, 7, 4, 7}, {7, 1, 7, 1, 7}, {5, 5, 7, 1, 1},
	{7, 4, 7, 1, 7}, {7, 4, 7, 5, 7}, {7, 1, 1, 1, 1}, {7, 5, 7, 5, 7}, {7, 5, 7, 1, 7},
}
