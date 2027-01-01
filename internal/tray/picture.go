package tray

import "math"

// The picture is made of lines on a square with 16 units on each side, the same as in ui/public/favicon.svg. Each size is drawn anew, so nothing has to
// be scaled.

type point struct{ x, y float64 }

// stroke is a line through some points, with round ends.
type stroke struct {
	points []point
	width  float64
}

const (
	bridgeWidth = 1.6
	// The mark is in the lower right corner, with nothing around it.
	markX, markY, markSize = 11.7, 11.7, 4.3
	markGap                = 1.2
)

func bridge() []stroke {
	cable := stroke{width: bridgeWidth * 0.85}
	for i := 0.0; i <= 1; i += 0.125 { // a curve from tower to tower
		cable.points = append(cable.points, point{3.2 + 9.6*i, 3.9 + 4*4.2*i*(1-i)})
	}
	return []stroke{
		{[]point{{3.2, 13.2}, {3.2, 3.2}}, bridgeWidth}, {[]point{{12.8, 13.2}, {12.8, 3.2}}, bridgeWidth},
		{[]point{{0.9, 11.4}, {15.1, 11.4}}, bridgeWidth}, cable,
	}
}

// slash goes through everything if there is no engine.
var slash = []stroke{{[]point{{1.4, 1.4}, {14.6, 14.6}}, 1.6}}

// signs are what is on the round mark, and cut out of it. around is false for a mark that is no disc.
func signs(m Mark) []stroke {
	const x, y = markX, markY
	switch m {
	case MarkAtWork: // an arrow that points upwards
		return []stroke{{[]point{{x, y + 2.3}, {x, y - 2.1}}, 1.3}, {[]point{{x - 1.9, y - 0.3}, {x, y - 2.2}, {x + 1.9, y - 0.3}}, 1.3}}
	case MarkPaused:
		return []stroke{{[]point{{x - 1.3, y - 1.6}, {x - 1.3, y + 1.6}}, 1.4}, {[]point{{x + 1.3, y - 1.6}, {x + 1.3, y + 1.6}}, 1.4}}
	case MarkNeedsYou:
		return []stroke{{[]point{{x, y - 2.3}, {x, y + 0.3}}, 1.5}, {[]point{{x, y + 2.3}, {x, y + 2.35}}, 1.6}}
	}
	return nil
}

// Draw returns how much of each point of a square with this many points on each side has ink, from 0 to 255, line by line.
func Draw(m Mark, size int) []byte {
	lines, sign := bridge(), signs(m)
	return each(size, func(p point) bool { return hasInk(p, m, lines, sign) })
}

// each looks at 16 places in each point of a square.
func each(size int, hasInk func(point) bool) []byte {
	const fine = 4
	out := make([]byte, size*size)
	scale := 16 / float64(size)
	for i := range out {
		ink := 0
		for j := range fine * fine {
			if hasInk(point{(float64(i%size) + (float64(j%fine)+0.5)/fine) * scale, (float64(i/size) + (float64(j/fine)+0.5)/fine) * scale}) {
				ink++
			}
		}
		out[i] = byte(ink * 255 / (fine * fine))
	}
	return out
}

func hasInk(p point, m Mark, lines, sign []stroke) bool {
	switch {
	case m == MarkNoEngine && isOn(p, slash, 0):
		return true
	case m == MarkNoEngine && isOn(p, slash, markGap):
		return false
	case sign != nil:
		if away := math.Hypot(p.x-markX, p.y-markY); away <= markSize {
			return !isOn(p, sign, 0)
		} else if away < markSize+markGap {
			return false
		}
	}
	return isOn(p, lines, 0)
}

func isOn(p point, lines []stroke, edge float64) bool {
	for _, l := range lines {
		for i := 1; i < len(l.points); i++ {
			if distance(p, l.points[i-1], l.points[i]) <= l.width/2+edge {
				return true
			}
		}
	}
	return false
}

// distance is the one from a point to a line between two others.
func distance(p, a, b point) float64 {
	dx, dy := b.x-a.x, b.y-a.y
	part := 0.0
	if length := dx*dx + dy*dy; length > 0 {
		part = min(1, max(0, ((p.x-a.x)*dx+(p.y-a.y)*dy)/length))
	}
	return math.Hypot(p.x-a.x-part*dx, p.y-a.y-part*dy)
}

// OnAny returns the picture for a panel of which nobody says the colour, as red, green, blue and alpha for each point: white on the tile that the
// screens have in the tab of a browser.
func OnAny(m Mark, size int) []byte {
	const edge, corner, smaller = 0.0, 3.4, 1.1
	tile := each(size, func(p point) bool { // a square with round corners
		x, y := max(0, math.Abs(p.x-8)-(8-edge-corner)), max(0, math.Abs(p.y-8)-(8-edge-corner))
		return math.Hypot(x, y) <= corner
	})
	lines, sign := bridge(), signs(m)
	ink := each(size, func(p point) bool { return hasInk(point{8 + (p.x-8)*smaller, 8 + (p.y-8)*smaller}, m, lines, sign) })
	back := [3]float64{0x0b, 0x5c, 0x70}
	if m == MarkNoEngine {
		back = [3]float64{0x5b, 0x62, 0x68}
	}
	out := make([]byte, 0, 4*len(ink))
	for i := range ink {
		light := float64(ink[i]) / 255
		for _, c := range back {
			out = append(out, byte(255*light+c*(1-light)))
		}
		out = append(out, tile[i])
	}
	return out
}
