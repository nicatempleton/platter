package main

import (
	"fmt"
	"strings"
)

// Color is a packed 0xRRGGBB value.
type Color uint32

func mix(a, b Color, t float64) Color {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	f := func(sh uint) Color {
		x, y := float64(a>>sh&255), float64(b>>sh&255)
		return Color(x+(y-x)*t) << sh
	}
	return f(16) | f(8) | f(0)
}

type cell struct {
	r      rune
	fg, bg Color
	bold   bool
}

// Canvas is a grid of single-width cells. Everything on screen is drawn here
// first, which keeps overlays, clipping and mouse targets simple.
type Canvas struct {
	w, h  int
	cells []cell
}

func newCanvas(w, h int, fg, bg Color) *Canvas {
	c := &Canvas{w: w, h: h, cells: make([]cell, w*h)}
	for i := range c.cells {
		c.cells[i] = cell{' ', fg, bg, false}
	}
	return c
}

func (c *Canvas) dim(bg Color, t float64) {
	for i := range c.cells {
		c.cells[i].fg = mix(c.cells[i].fg, bg, t)
		c.cells[i].bg = mix(c.cells[i].bg, bg, t)
		c.cells[i].bold = false
	}
}

func (c *Canvas) String() string {
	var b strings.Builder
	b.Grow(len(c.cells) * 6)
	for y := 0; y < c.h; y++ {
		var last cell
		for x := 0; x < c.w; x++ {
			k := c.cells[y*c.w+x]
			if x == 0 || k.fg != last.fg || k.bg != last.bg || k.bold != last.bold {
				bold := 22
				if k.bold {
					bold = 1
				}
				fmt.Fprintf(&b, "\x1b[%d;38;2;%d;%d;%d;48;2;%d;%d;%dm", bold,
					k.fg>>16&255, k.fg>>8&255, k.fg&255, k.bg>>16&255, k.bg>>8&255, k.bg&255)
			}
			b.WriteRune(k.r)
			last = k
		}
		b.WriteString("\x1b[0m")
		if y < c.h-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// Area is a clipped window onto the canvas with its own origin.
type Area struct {
	c          *Canvas
	x, y, w, h int
}

func (a Area) sub(x, y, w, h int) Area {
	if x < 0 {
		w += x
		x = 0
	}
	if y < 0 {
		h += y
		y = 0
	}
	w = max(0, min(w, a.w-x))
	h = max(0, min(h, a.h-y))
	return Area{a.c, a.x + x, a.y + y, w, h}
}

func (a Area) at(x, y int) *cell {
	if x < 0 || y < 0 || x >= a.w || y >= a.h {
		return nil
	}
	X, Y := a.x+x, a.y+y
	if X < 0 || Y < 0 || X >= a.c.w || Y >= a.c.h {
		return nil
	}
	return &a.c.cells[Y*a.c.w+X]
}

func (a Area) put(x, y int, r rune, fg Color, bold bool) {
	if r < ' ' || r == 0x7f {
		r = ' ' // a log cut short by a power cut has these, and a terminal would act on them
	}
	if k := a.at(x, y); k != nil {
		k.r, k.fg, k.bold = r, fg, bold
	}
}

// text draws s and returns the x position after it.
func (a Area) text(x, y int, s string, fg Color) int  { return a.write(x, y, s, fg, false) }
func (a Area) textB(x, y int, s string, fg Color) int { return a.write(x, y, s, fg, true) }
func (a Area) write(x, y int, s string, fg Color, bold bool) int {
	for _, r := range s {
		a.put(x, y, r, fg, bold)
		x++
	}
	return x
}
func (a Area) right(y int, s string, fg Color) { a.text(a.w-width(s), y, s, fg) }

func (a Area) fill(bg Color) {
	for y := 0; y < a.h; y++ {
		for x := 0; x < a.w; x++ {
			a.at(x, y).bg = bg
		}
	}
}

func (a Area) clear(fg, bg Color) {
	for y := 0; y < a.h; y++ {
		for x := 0; x < a.w; x++ {
			if k := a.at(x, y); k != nil {
				*k = cell{' ', fg, bg, false}
			}
		}
	}
}

// wipe blanks the text but keeps the background.
func (a Area) wipe() {
	for y := 0; y < a.h; y++ {
		for x := 0; x < a.w; x++ {
			a.put(x, y, ' ', 0, false)
		}
	}
}

func (a Area) border(col Color) {
	if a.w < 2 || a.h < 2 {
		return
	}
	for x := 1; x < a.w-1; x++ {
		a.put(x, 0, '─', col, false)
		a.put(x, a.h-1, '─', col, false)
	}
	for y := 1; y < a.h-1; y++ {
		a.put(0, y, '│', col, false)
		a.put(a.w-1, y, '│', col, false)
	}
	a.put(0, 0, '╭', col, false)
	a.put(a.w-1, 0, '╮', col, false)
	a.put(0, a.h-1, '╰', col, false)
	a.put(a.w-1, a.h-1, '╯', col, false)
}

// heavy redraws the outline with thick lines, for the box that has the focus.
func (a Area) heavy(col Color) {
	if a.w < 2 || a.h < 2 {
		return
	}
	for x := 1; x < a.w-1; x++ {
		a.put(x, 0, '━', col, true)
		a.put(x, a.h-1, '━', col, true)
	}
	for y := 1; y < a.h-1; y++ {
		a.put(0, y, '┃', col, true)
		a.put(a.w-1, y, '┃', col, true)
	}
	a.put(0, 0, '┏', col, true)
	a.put(a.w-1, 0, '┓', col, true)
	a.put(0, a.h-1, '┗', col, true)
	a.put(a.w-1, a.h-1, '┛', col, true)
}

func (a Area) inner() Area { return a.sub(2, 1, a.w-4, a.h-2) }

func width(s string) int { return len([]rune(s)) }

// pad fits s to exactly n cells, marking a cut with an ellipsis.
func pad(s string, n int) string {
	r := []rune(s)
	if n <= 0 {
		return ""
	}
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s + strings.Repeat(" ", n-len(r))
}

func padL(s string, n int) string {
	if d := n - width(s); d > 0 {
		return strings.Repeat(" ", d) + s
	}
	return pad(s, n)
}

// meter draws a btop-style bar of small squares, coloured along a gradient.
func (a Area) meter(x, y, w int, v float64, grad func(float64) Color, off Color) {
	for i := 0; i < w; i++ {
		t := float64(i) / float64(max(1, w-1))
		if (float64(i)+0.5)/float64(w) <= v {
			a.put(x+i, y, '■', grad(t), false)
		} else {
			a.put(x+i, y, '■', off, false)
		}
	}
}

// graph draws a braille area chart, newest sample at the right edge.
// With down set it hangs from the top, so two graphs can mirror each other.
func (a Area) graph(data []float64, lo, hi float64, grad func(float64) Color, down bool) {
	if a.w <= 0 || a.h <= 0 || hi <= lo {
		return
	}
	left := [4]rune{0x40, 0x04, 0x02, 0x01}
	rightB := [4]rune{0x80, 0x20, 0x10, 0x08}
	if down {
		left = [4]rune{0x01, 0x02, 0x04, 0x40}
		rightB = [4]rune{0x08, 0x10, 0x20, 0x80}
	}
	dots := a.h * 4
	level := func(i int) int {
		k := len(data) - a.w*2 + i
		if k < 0 || k >= len(data) {
			return 0
		}
		v := int((data[k]-lo)/(hi-lo)*float64(dots) + 0.5)
		return max(1, min(dots, v))
	}
	for x := 0; x < a.w; x++ {
		l, r := level(x*2), level(x*2+1)
		for row := 0; row < a.h; row++ {
			var bits rune
			for d := 0; d < 4; d++ {
				if l > row*4+d {
					bits |= left[d]
				}
				if r > row*4+d {
					bits |= rightB[d]
				}
			}
			if bits == 0 {
				continue
			}
			y := a.h - 1 - row
			if down {
				y = row
			}
			a.put(x, y, 0x2800|bits, grad((float64(row)+0.5)/float64(a.h)), false)
		}
	}
}
