package main

import (
	"fmt"
	"strings"
)

// Overlay is a window on top of the main screen. The topmost one gets the keys.
type Overlay interface {
	key(a *App, k, text string)
	draw(a *App, scr Area)
}

func center(scr Area, w, h int) Area {
	w, h = min(w, scr.w), min(h, scr.h)
	return scr.sub((scr.w-w)/2, (scr.h-h)/2, w, h)
}

func (a *App) window(scr Area, w, h int, title string, col Color) Area {
	b := center(scr, w, h)
	b.clear(a.t.fg, a.t.bg)
	b.border(col)
	b.textB(2, 0, " "+pad(title, min(width(title), b.w-6))+" ", a.t.title)
	return b
}

func wrap(s string, w int) (out []string) {
	if w < 4 {
		return []string{s}
	}
	line := ""
	for _, f := range strings.Fields(s) {
		if line != "" && width(line)+1+width(f) > w {
			out = append(out, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += f
	}
	return append(out, line)
}

// ---- Form ----

type kind int

const (
	kText   kind = iota
	kInfo        // a heading, not focusable
	kChoice      // one line, left and right to change
	kList        // one line per option, pick one
	kMulti       // one line per option, pick any
	kToggle
)

type Field struct {
	label  string
	kind   kind
	text   string
	opts   []string
	sel    int
	on     []bool
	hint   string
	secret bool // passwords show as dots
	show   func(f *Form) bool
}

type Form struct {
	title  string
	fields []*Field
	note   func(f *Form) string // live line under the fields
	submit func(f *Form) string // returns an error, or "" when done
	button string
	cur    int // index into stops
	err    string
}

func (f *Form) get(label string) *Field {
	for _, x := range f.fields {
		if x.label == label {
			return x
		}
	}
	return &Field{on: []bool{false}}
}

type stop struct{ field, row int }

func (f *Form) visible(x *Field) bool { return x.show == nil || x.show(f) }

func (f *Form) stops() (s []stop) {
	for i, x := range f.fields {
		if !f.visible(x) || x.kind == kInfo {
			continue
		}
		n := 1
		if x.kind == kMulti {
			n = len(x.opts)
		}
		for r := 0; r < n; r++ {
			s = append(s, stop{i, r})
		}
	}
	return
}

func (f *Form) key(a *App, k, text string) {
	st := f.stops()
	f.cur = max(0, min(f.cur, len(st)-1))
	if len(st) == 0 {
		a.pop()
		return
	}
	x, row := f.fields[st[f.cur].field], st[f.cur].row
	move := func(d int) { f.cur = (f.cur + d + len(st)) % len(st) }
	f.err = ""
	switch k {
	case "esc":
		a.pop()
	case "enter":
		if e := f.submit(f); e != "" {
			f.err = e
		}
	case "tab":
		move(1)
	case "shift+tab":
		move(-1)
	case "down":
		if x.kind == kList && x.sel < len(x.opts)-1 {
			x.sel++
		} else {
			move(1)
		}
	case "up":
		if x.kind == kList && x.sel > 0 {
			x.sel--
		} else {
			move(-1)
		}
	case "left", "right":
		d := 1
		if k == "left" {
			d = -1
		}
		if (x.kind == kChoice || x.kind == kList) && len(x.opts) > 0 {
			x.sel = (x.sel + d + len(x.opts)) % len(x.opts)
		} else if x.kind == kToggle {
			x.on[0] = !x.on[0]
		}
	case "backspace":
		if r := []rune(x.text); x.kind == kText && len(r) > 0 {
			x.text = string(r[:len(r)-1])
		}
	case "ctrl+u":
		if x.kind == kText {
			x.text = ""
		}
	default:
		if x.kind == kText {
			for _, r := range text {
				if r >= 32 && r < 127 && width(x.text) < 2000 {
					x.text += string(r)
				}
			}
		} else if k == "space" {
			switch x.kind {
			case kToggle, kMulti:
				x.on[row] = !x.on[row]
			case kChoice:
				if len(x.opts) > 0 {
					x.sel = (x.sel + 1) % len(x.opts)
				}
			}
		}
	}
}

func (f *Form) draw(a *App, scr Area) {
	t := a.t
	w := min(78, scr.w-2)
	lab := 0
	h := 0
	for _, x := range f.fields {
		if !f.visible(x) {
			continue
		}
		if x.kind != kInfo {
			lab = max(lab, width(x.label))
		}
		h++
		if x.kind == kList || x.kind == kMulti {
			h += max(1, len(x.opts)) - 1
		}
		if x.hint != "" {
			h++
		}
	}
	lab = min(lab, w/3)
	note := []string{}
	if f.note != nil {
		if s := f.note(f); s != "" {
			note = wrap(s, w-6)
		}
	}
	b := a.window(scr, w, h+len(note)+7, f.title, t.panel[a.focus])
	in := b.sub(3, 2, b.w-6, b.h-5)
	st := f.stops()
	f.cur = max(0, min(f.cur, len(st)-1))
	cur := stop{-1, -1}
	if len(st) > 0 {
		cur = st[f.cur]
	}
	idx := func(fi, row int) int {
		for i, s := range st {
			if s.field == fi && s.row == row {
				return i
			}
		}
		return 0
	}
	// Scroll so the focused line stays in view on short terminals.
	line, curLine := 0, 0
	for i, x := range f.fields {
		if !f.visible(x) {
			continue
		}
		if i == cur.field {
			curLine = line + max(cur.row, 0)
			if x.kind == kList {
				curLine = line + x.sel
			}
		}
		line++
		if x.kind == kList || x.kind == kMulti {
			line += max(1, len(x.opts)) - 1
		}
		if x.hint != "" {
			line++
		}
	}
	bodyH := max(1, in.h-len(note)-1)
	y := -max(0, curLine-bodyH+2)
	body := in.sub(0, 0, in.w, bodyH)
	vx := lab + 2
	for i, x := range f.fields {
		if !f.visible(x) {
			continue
		}
		if x.kind == kInfo {
			body.textB(0, y, pad(x.label, in.w), t.panel[a.focus])
			y++
			continue
		}
		foc := i == cur.field
		lc := t.dim
		if foc {
			lc = t.title
		}
		body.write(0, y, pad(x.label, lab), lc, foc)
		mark := func(on, focused bool, x0, y0 int, s string, round bool) int {
			g, c := "□", t.dim
			if round {
				g = "○"
			}
			if on {
				g, c = "■", t.ok
				if round {
					g = "●"
				}
			}
			tc := t.dim
			if on {
				tc = t.fg
			}
			if focused {
				tc = t.title
				body.sub(x0-1, y0, width(s)+4, 1).fill(t.sel)
			}
			body.text(x0, y0, g, c)
			return body.write(x0+2, y0, s, tc, focused)
		}
		switch x.kind {
		case kText:
			fw := in.w - vx
			box := body.sub(vx, y, fw, 1)
			if y >= 0 && y < bodyH {
				bg := mix(t.bg, t.off, .6)
				if foc {
					bg = t.sel
				}
				box.fill(bg)
			}
			s := []rune(x.text)
			if x.secret {
				s = []rune(strings.Repeat("•", len(s)))
			}
			if len(s) > fw-3 {
				s = s[len(s)-(fw-3):]
			}
			if y >= 0 {
				e := box.text(1, 0, string(s), t.fg)
				if foc {
					box.text(e, 0, "▏", t.key)
				}
			}
			a.hitIn(body, vx, y, fw, func() { f.cur = idx(i, 0) })
		case kToggle:
			s := "no"
			if x.on[0] {
				s = "yes"
			}
			mark(x.on[0], foc, vx, y, s, false)
			a.hitIn(body, vx, y, 8, func() { f.cur = idx(i, 0); x.on[0] = !x.on[0] })
		case kChoice:
			px := vx
			for o, s := range x.opts {
				px0 := px
				px = mark(o == x.sel, foc && o == x.sel, px, y, s, true) + 3
				a.hitIn(body, px0, y, width(s)+2, func() { f.cur = idx(i, 0); x.sel = o })
			}
		case kList, kMulti:
			for o, s := range x.opts {
				on := o == x.sel
				fo := foc && on
				if x.kind == kMulti {
					on, fo = x.on[o], foc && cur.row == o
				}
				mark(on, fo, vx, y+o, pad(s, min(width(s), in.w-vx-3)), x.kind == kList)
				a.hitIn(body, vx, y+o, width(s)+2, func() {
					if x.kind == kMulti {
						f.cur = idx(i, o)
						x.on[o] = !x.on[o]
					} else {
						f.cur, x.sel = idx(i, 0), o
					}
				})
			}
			y += max(1, len(x.opts)) - 1
		}
		y++
		if x.hint != "" {
			body.text(vx, y, pad(x.hint, in.w-vx), t.dim)
			y++
		}
	}
	for i, s := range note {
		in.text(0, in.h-len(note)+i, s, t.dim)
	}
	if f.err != "" {
		b.text(3, b.h-3, pad(f.err, b.w-6), t.bad)
	}
	btn := f.button
	if btn == "" {
		btn = "save"
	}
	a.keys(b, []hint{{"enter", btn}, {"esc", "cancel"}, {"↑↓", "move"}, {"space", "change"}})
}

// ---- Confirm ----

type Confirm struct {
	title  string
	text   []string
	cmds   []string
	danger bool
	need   string // must be typed before a destructive step
	typed  string
	yes    func()
}

func (c *Confirm) key(a *App, k, text string) {
	switch {
	case k == "esc":
		a.pop()
	case k == "enter":
		if c.need == "" || c.typed == c.need {
			a.pop()
			c.yes()
		}
	case c.need != "" && k == "backspace":
		if len(c.typed) > 0 {
			c.typed = c.typed[:len(c.typed)-1]
		}
	case c.need != "":
		for _, r := range text {
			if r > 32 && r < 127 && len(c.typed) < 40 {
				c.typed += string(r)
			}
		}
	}
}

func (c *Confirm) draw(a *App, scr Area) {
	t := a.t
	w := min(92, scr.w-2)
	var body []string
	for _, s := range c.text {
		body = append(body, wrap(s, w-6)...)
	}
	var cmds []string
	for _, s := range c.cmds {
		for i, l := range wrap(s, w-10) {
			if i > 0 {
				l = "    " + l
			}
			cmds = append(cmds, l)
		}
	}
	h := len(body) + 4
	if len(cmds) > 0 {
		h += len(cmds) + 2
	}
	if c.need != "" {
		h += 2
	}
	col := t.panel[a.focus]
	if c.danger {
		col = t.bad
	}
	b := a.window(scr, w, h, c.title, col)
	in := b.sub(3, 2, b.w-6, b.h-3)
	y := 0
	for _, s := range body {
		in.text(0, y, s, t.fg)
		y++
	}
	if len(cmds) > 0 {
		y++
		in.text(0, y, "What will run", t.dim)
		y++
		for _, s := range cmds {
			in.text(0, y, "│", t.line)
			in.text(2, y, s, t.r2)
			y++
		}
	}
	if c.need != "" {
		// Pinned to the bottom so it survives a short terminal.
		y = min(y+1, in.h-2)
		in.sub(0, y, in.w, 1).clear(t.fg, t.bg)
		x := in.text(0, y, "Type ", t.fg)
		x = in.textB(x, y, c.need, t.bad)
		x = in.text(x, y, " to go ahead: ", t.fg)
		x = in.textB(x, y, c.typed, t.title)
		in.text(x, y, "▏", t.key)
	}
	if c.need != "" && c.typed != c.need {
		a.keys(b, []hint{{"esc", "cancel"}})
	} else {
		a.keys(b, []hint{{"enter", "do it"}, {"esc", "cancel"}})
	}
}

// ---- Viewer ----

type Viewer struct {
	title string
	lines []string
	off   int
}

func (v *Viewer) key(a *App, k, _ string) {
	switch k {
	case "esc", "q", "w", "enter", "?":
		a.pop()
	case "down", "j":
		v.off++
	case "up", "k":
		v.off--
	case "pgdown", "space":
		v.off += 10
	case "pgup":
		v.off -= 10
	}
}

func (v *Viewer) draw(a *App, scr Area) {
	t := a.t
	w := 40
	for _, l := range v.lines {
		w = max(w, width(l)+6)
	}
	b := a.window(scr, min(w, scr.w-2), min(len(v.lines)+4, scr.h-2), v.title, t.panel[a.focus])
	in := b.sub(3, 2, b.w-6, b.h-3)
	v.off = max(0, min(v.off, len(v.lines)-in.h))
	for i := 0; i < in.h && i+v.off < len(v.lines); i++ {
		l := v.lines[i+v.off]
		c := t.fg
		tr := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(tr, "#"):
			c = t.dim
		case strings.HasPrefix(tr, "["):
			c = t.warn
		case strings.HasPrefix(l, "== "):
			in.textB(0, i, pad(l[3:], in.w), t.title)
			continue
		}
		in.text(0, i, pad(l, in.w), c)
	}
	k := []hint{{"esc", "close"}}
	if len(v.lines) > in.h {
		k = append(k, hint{"↑↓", fmt.Sprintf("scroll %d/%d", min(v.off+in.h, len(v.lines)), len(v.lines))})
	}
	a.keys(b, k)
}

// ---- Menu ----

type item struct {
	label, desc string
	do          func()
}
type Menu struct {
	title string
	items []item
	cur   int
}

func (m *Menu) key(a *App, k, _ string) {
	switch k {
	case "esc", "q":
		a.pop()
	case "down", "j", "tab":
		m.cur = (m.cur + 1) % len(m.items)
	case "up", "k", "shift+tab":
		m.cur = (m.cur + len(m.items) - 1) % len(m.items)
	case "enter":
		a.pop()
		m.items[m.cur].do()
	}
}

func (m *Menu) draw(a *App, scr Area) {
	t := a.t
	b := a.window(scr, 66, len(m.items)+4, m.title, t.panel[a.focus])
	in := b.sub(2, 2, b.w-4, b.h-3)
	for i, it := range m.items {
		row := in.sub(0, i, in.w, 1)
		if i == m.cur {
			row.fill(t.sel)
		}
		row.write(1, 0, pad(it.label, 20), t.title, i == m.cur)
		row.text(22, 0, pad(it.desc, in.w-23), t.dim)
		a.hitIn(in, 0, i, in.w, func() { m.cur = i; m.key(a, "enter", "") })
	}
	a.keys(b, []hint{{"enter", "open"}, {"esc", "back"}})
}
