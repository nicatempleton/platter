package main

type Theme struct {
	name                               string
	bg, fg, dim, off, sel, line, title Color
	panel                              [6]Color
	focus, key, ok, warn, bad          Color
	g1, g2, g3                         Color // heat gradient: calm, busy, hot
	r1, r2, w1, w2                     Color // read and write gradients
}

var themes = []Theme{
	{"Midnight", 0x0d1117, 0xc9d1d9, 0x7d8794, 0x2b323c, 0x1f4a80, 0x39424e, 0xf0f6fc,
		[6]Color{0x4f8a67, 0x5d6fb3, 0x9a7a3f, 0x8a5a9c, 0x3f8390, 0xa3535c},
		0x58a6ff, 0xff7b72, 0x56d364, 0xe3b341, 0xf85149, 0x3fb950, 0xe3b341, 0xf85149, 0x2a5fa8, 0x79c0ff, 0x8a4fb0, 0xf0a0e0},
	{"Gruvbox", 0x1d2021, 0xebdbb2, 0xa89984, 0x3c3836, 0x665c54, 0x504945, 0xfbf1c7,
		[6]Color{0x98971a, 0x458588, 0xd79921, 0xb16286, 0x689d6a, 0xcc241d},
		0xfabd2f, 0xfe8019, 0xb8bb26, 0xfabd2f, 0xfb4934, 0x98971a, 0xfabd2f, 0xfb4934, 0x458588, 0x8ec07c, 0xaf3a03, 0xfabd2f},
	{"Nord", 0x2e3440, 0xd8dee9, 0x949fb3, 0x434c5e, 0x50688c, 0x4c566a, 0xeceff4,
		[6]Color{0xa3be8c, 0x81a1c1, 0xebcb8b, 0xb48ead, 0x88c0d0, 0xbf616a},
		0x88c0d0, 0x88c0d0, 0xa3be8c, 0xebcb8b, 0xe0757f, 0xa3be8c, 0xebcb8b, 0xbf616a, 0x5e81ac, 0x88c0d0, 0x9a6f94, 0xe0b8d8},
	{"Paper", 0xf7f5ef, 0x2c2c2c, 0x6b6b66, 0xdcd8cc, 0xb5d3f7, 0xb5b0a2, 0x000000,
		[6]Color{0x3d7a4e, 0x3a5fa0, 0x9a6b10, 0x8a3f8f, 0x1f7580, 0xb03a3a},
		0x0b57d0, 0xb3261e, 0x23773a, 0x8f6000, 0xc0261c, 0x3d8b50, 0xb07a10, 0xc0261c, 0x7fa6dc, 0x1f4f9c, 0xd49ad8, 0x7d2f86},
}

func (t *Theme) heat(v float64) Color {
	if v < .5 {
		return mix(t.g1, t.g2, v*2)
	}
	return mix(t.g2, t.g3, v*2-1)
}
func (t *Theme) read(v float64) Color  { return mix(t.r1, t.r2, v) }
func (t *Theme) write(v float64) Color { return mix(t.w1, t.w2, v) }

// to256 picks an xterm-256 colour. The usual nearest match turns dark greys
// and blues into teal, so dark or dull colours go to the grey ramp instead.
func to256(c Color) Color {
	r, g, b := int(c>>16&255), int(c>>8&255), int(c&255)
	hi, lo := max(r, g, b), min(r, g, b)
	if hi < 0x60 || hi-lo < 28 {
		i := max(0, min(23, ((r*3+g*6+b)/10-8+5)/10))
		v := Color(8 + i*10)
		return v<<16 | v<<8 | v
	}
	near := func(v int) Color {
		best := 0
		for _, s := range []int{0, 95, 135, 175, 215, 255} {
			if abs(s-v) < abs(best-v) {
				best = s
			}
		}
		return Color(best)
	}
	return near(r)<<16 | near(g)<<8 | near(b)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
