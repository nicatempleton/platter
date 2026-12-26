package main

import (
	"fmt"
	"strings"
)

var supers = []rune("¹²³⁴⁵⁶")

// frame outlines a box. The focused one gets a thick bright outline, a light
// tint and its title on a solid bar; the others step back.
func (a *App) frame(r Area, i int, num, title string, focused bool) {
	t := a.t
	if focused {
		col := t.focus
		r.fill(mix(t.bg, col, .09))
		r.heavy(col)
		s := " " + num + title + " "
		b := r.sub(2, 0, width(s), 1)
		b.fill(col)
		b.textB(0, 0, s, t.bg)
		return
	}
	col := mix(t.panel[i], t.bg, .35)
	r.border(col)
	x := 2
	r.put(x, 0, '┐', col, false)
	x = r.write(x+1, 0, num, t.key, true)
	x = r.write(x, 0, title, mix(t.title, t.bg, .25), true)
	r.put(x, 0, '┌', col, false)
}

// panel draws a titled box and returns the area inside it.
func (a *App) panel(r Area, i int, title string, focused bool) Area {
	a.frame(r, i, string(supers[i]), title, focused)
	return r.inner()
}

func tag(r Area, s string, c, line Color) {
	x := r.w - width(s) - 4
	if x < 20 {
		return
	}
	if k := r.at(0, 0); k != nil && k.r == '┏' {
		r.textB(x, 0, " "+s+" ", c)
		return
	}
	r.put(x, 0, '┐', line, false)
	r.textB(x+1, 0, s, c)
	r.put(x+1+width(s), 0, '┌', line, false)
}

func (a *App) dashboard(r Area) {
	type row struct {
		ids  []int
		want int
	}
	var rows []row
	want := [3]int{11, len(a.n.disks) + 2, 8}
	if r.w >= 76 {
		for i := 0; i < 3; i++ {
			var ids []int
			for _, p := range []int{i * 2, i*2 + 1} {
				if a.shown[p] {
					ids = append(ids, p)
				}
			}
			if ids != nil {
				rows = append(rows, row{ids, want[i]})
			}
		}
	} else {
		for i := 0; i < 6; i++ {
			if a.shown[i] {
				rows = append(rows, row{[]int{i}, want[i/2]})
			}
		}
		// Too narrow and short for everything: keep the focused one in view.
		for len(rows)*5 > r.h {
			if rows[0].ids[0] < a.focus {
				rows = rows[1:]
			} else {
				rows = rows[:len(rows)-1]
			}
		}
	}
	const least = 5
	hs := make([]int, len(rows))
	total := 0
	for i := range rows {
		hs[i] = least
		total += least
	}
	for grown := true; grown && total < r.h; {
		grown = false
		for i := range rows {
			if total < r.h && hs[i] < rows[i].want {
				hs[i]++
				total++
				grown = true
			}
		}
	}
	for i := 0; total < r.h; i++ {
		hs[[]int{0, len(rows) - 1}[i%2]]++
		total++
	}
	y := 0
	for i, rw := range rows {
		x := 0
		for k, id := range rw.ids {
			w := r.w - x
			if len(rw.ids) == 2 && k == 0 {
				w = r.w / 2
			}
			a.drawPanel(r.sub(x, y, w, hs[i]), id)
			x += w
		}
		y += hs[i]
	}
}

func (a *App) drawPanel(b Area, id int) {
	foc := a.focus == id
	in := a.panel(b, id, panelNames[id], foc)
	a.hits = append(a.hits, hit{b.x, b.y, b.w, b.h, func() {
		if a.focus == id {
			a.press("enter", "")
		} else {
			a.focus = id
		}
	}})
	t, n := a.t, a.n
	line := t.panel[id]
	switch id {
	case pPool:
		a.poolSummary(in)
	case pIO:
		tag(b, fmt.Sprintf("net %.1f Gb/s", last(a.live.net)), t.fg, line)
		a.ioGraph(in)
	case pDisks:
		w := 0
		for _, d := range n.disks {
			if s := d.status(); s == "WARN" || s == "FAILED" {
				w++
			}
		}
		if w > 0 {
			tag(b, fmt.Sprintf("%d to look at", w), t.warn, line)
		}
		a.diskRows(in, -1)
	case pShares:
		a.shareRows(in, -1)
	case pSnaps:
		a.snapRows(in, -1)
	case pAlerts:
		if c := n.open(); c > 0 {
			tag(b, fmt.Sprintf("%d open", c), t.warn, line)
		}
		a.alertRows(in, -1)
	}
}

func (a *App) statusColor(s string) Color {
	switch s {
	case "OK", "ONLINE", "info":
		return a.t.ok
	case "WARN", "DEGRADED", "warn", "HAS DATA":
		return a.t.warn
	case "FAILED", "bad", "OFFLINE", "FAULTED", "UNAVAIL", "SUSPENDED", "REMOVED":
		return a.t.bad
	}
	return a.t.dim
}

func (a *App) poolSummary(r Area) {
	t, n := a.t, a.n
	if len(n.pools) == 0 {
		c := 0
		for _, d := range n.disks {
			if d.status() == "UNUSED" {
				c++
			}
		}
		r.text(0, 0, "No pools yet.", t.dim)
		r.text(0, 1, pad(count(c, "unused disk is", "unused disks are")+" ready. Press enter, then n.", r.w), t.dim)
		return
	}
	per := max(2, r.h/max(1, len(n.pools)))
	for i, p := range n.pools {
		s := r.sub(0, i*per, r.w, per)
		x := s.textB(0, 0, pad(p.name, 9), t.title)
		x = s.text(x, 0, pad(p.state, 10), a.statusColor(p.state))
		if s.w > 50 {
			s.text(x, 0, p.layout(), t.dim)
		}
		s.right(0, size(p.used)+" of "+size(p.size), t.fg)
		s.meter(0, 1, s.w-5, p.full(), t.heat, t.off)
		s.right(1, fmt.Sprintf("%3.0f%%", p.full()*100), t.fg)
		c := t.dim
		if p.job != nil || p.scrubErrs > 0 {
			c = t.warn
		}
		s.text(0, 2, pad(scrubText(p), s.w), c)
	}
}

func scrubText(p *Pool) string {
	switch {
	case p.job != nil:
		return p.job.kind + " " + p.job.String()
	case p.lastScrub.IsZero():
		return "not scrubbed yet"
	case p.scrubErrs > 0:
		return "scrub found " + count(p.scrubErrs, "error", "errors") + ", " + ago(p.lastScrub)
	}
	return "scrub clean, " + ago(p.lastScrub)
}

func top(s []float64, w int, least float64) float64 {
	m := least
	for i := max(0, len(s)-w*2); i < len(s); i++ {
		m = max(m, s[i])
	}
	return m * 1.05
}

func (a *App) ioGraph(r Area) {
	t, l := a.t, a.live
	up := (r.h + 1) / 2
	g := r.sub(0, 0, r.w, up)
	d := r.sub(0, up, r.w, r.h-up)
	mr, mw := top(l.rd, r.w, 20), top(l.wr, r.w, 20)
	g.graph(l.rd, 0, mr, t.read, false)
	d.graph(l.wr, 0, mw, t.write, true)
	lab := func(ar Area, y int, name string, s []float64, c Color) {
		x := fmt.Sprintf(" %s %3.0f MB/s ", name, last(s))
		ar.sub(0, y, width(x), 1).wipe()
		ar.textB(0, y, x, c)
		if ar.w > 60 {
			x = fmt.Sprintf(" peak %.0f ", top(s, r.w, 0)/1.05)
			ar.sub(ar.w-width(x), y, width(x), 1).wipe()
			ar.right(y, x, t.dim)
		}
	}
	lab(g, 0, "read ", l.rd, t.r2)
	lab(d, d.h-1, "write", l.wr, t.w2)
}

// rows draws a scrolling list. sel is the highlighted row, or -1.
func (a *App) rows(r Area, n, sel int, draw func(i int, row Area)) {
	a.list(r, n, sel, draw, func(i int) { a.cur[a.focus], a.inner = i, -1 })
}

func (a *App) list(r Area, n, sel int, draw func(i int, row Area), pick func(i int)) {
	off := 0
	if sel >= r.h {
		off = sel - r.h + 1
	}
	for y := 0; y < r.h && y+off < n; y++ {
		i := y + off
		row := r.sub(0, y, r.w, 1)
		if i == sel {
			if a.quiet {
				row.fill(a.t.off)
			} else {
				row.fill(a.t.sel)
				a.marker(r, y)
			}
		}
		if sel < 0 && y == r.h-1 && i < n-1 {
			row.text(0, 0, fmt.Sprintf("+%d more", n-i), a.t.dim)
			return
		}
		draw(i, row)
		if sel >= 0 {
			a.hitIn(r, 0, y, r.w, func() { pick(i) })
		}
	}
}

// marker puts a solid bar in the margin beside the selected row.
func (a *App) marker(r Area, y int) {
	if k := (Area{r.c, r.x - 1, r.y, 1, r.h}).at(0, y); k != nil {
		k.r, k.fg = '▌', a.t.focus
	}
}

// diskOrder puts trouble first on the dashboard, where rows can be cut off.
func (a *App) diskOrder(sel int) []*Disk {
	if sel >= 0 {
		return a.n.disks
	}
	var bad, rest []*Disk
	for _, d := range a.n.disks {
		if s := d.status(); s == "WARN" || s == "FAILED" {
			bad = append(bad, d)
		} else {
			rest = append(rest, d)
		}
	}
	return append(bad, rest...)
}

func (a *App) diskRows(r Area, sel int) {
	t := a.t
	ds := a.diskOrder(sel)
	a.rows(r, len(ds), sel, func(i int, w Area) {
		d := ds[i]
		x := w.textB(0, 0, pad(d.dev, 8), t.title)
		if d.blink {
			w.textB(x-1, 0, "*", t.key)
		}
		a.temp(w, x, 0, d)
		x += 7
		m := clamp(float64(w.w-46), 5, 24)
		w.meter(x, 0, int(m), a.live.busy[d.dev], t.heat, t.off)
		x += int(m) + 2
		st := d.status()
		if d.smart() && d.h.TestPct >= 0 && st == "OK" {
			st = fmt.Sprintf("TEST %.0f%%", d.h.TestPct*100)
		} else if d.filling {
			st = "FILLING"
		}
		pool := d.pool
		if pool == "" {
			pool = "-"
		}
		x = w.text(x, 0, pad(pool, 7), t.fg)
		if w.w-x > 14 {
			x = w.text(x, 0, padL(d.size(), 6), t.dim)
		}
		w.right(0, padL(st, 9), a.statusColor(st))
	})
}

// temp draws a temperature, or dashes for disks that do not report one.
func (a *App) temp(r Area, x, y int, d *Disk) int {
	if d.failed() || !d.smart() || d.h.Temp <= 0 {
		return r.text(x, y, "   --", a.t.dim)
	}
	return r.text(x, y, fmt.Sprintf("%3.0f°C", d.h.Temp), a.t.heat(d.heat()))
}

func (a *App) shareRows(r Area, sel int) {
	t := a.t
	if len(a.n.shares) == 0 {
		r.text(0, 0, "No shares yet.", t.dim)
	}
	a.rows(r, len(a.n.shares), sel, func(i int, w Area) {
		s := a.n.shares[i]
		x := w.textB(0, 0, pad(s.name, 13), t.title)
		c := t.r2
		switch s.kinds() {
		case "off":
			c = t.dim
		case "missing":
			c = t.bad
		}
		x = w.text(x, 0, pad(s.kinds(), 9), c)
		x = w.text(x, 0, padL(size(s.used), 6), t.fg)
		if w.w-x > 12 {
			c, col := "idle", t.dim
			if k := len(s.clients); k > 0 {
				c, col = fmt.Sprintf("%d connected", k), t.ok
				if w.w-x < 15 {
					c = fmt.Sprintf("%d conn", k)
				}
			}
			w.right(0, c, col)
		}
	})
}

func (a *App) snapRows(r Area, sel int) {
	t, n := a.t, a.n
	if len(n.shares) == 0 {
		r.text(0, 0, "Nothing to snapshot yet.", t.dim)
	}
	a.rows(r, len(n.shares), sel, func(i int, w Area) {
		s := n.shares[i]
		l := n.snaps[s.path]
		x := w.textB(0, 0, pad(s.name, 13), t.title)
		if len(l) == 0 {
			w.text(x, 0, "none yet", t.warn)
			return
		}
		w.text(x, 0, pad(ago(l[0].at), 10), t.fg)
		w.right(0, fmt.Sprintf("%d kept", len(l)), t.dim)
	})
}

func (a *App) alertRows(r Area, sel int) {
	t := a.t
	if len(a.n.alerts) == 0 {
		r.text(0, 0, "All quiet.", t.dim)
	}
	a.rows(r, len(a.n.alerts), sel, func(i int, w Area) {
		al := a.n.alerts[i]
		c, tc := a.statusColor(al.Sev), t.fg
		if al.Acked {
			c, tc = t.dim, t.dim
		}
		w.text(0, 0, "●", c)
		w.text(2, 0, pad(al.Text, w.w-12), tc)
		w.right(0, ago(al.At), t.dim)
	})
}

// ---- Full-screen views: list on one side, detail on the other ----

func (a *App) drawFull(r Area) {
	t, n := a.t, a.n
	id := a.focus
	count := [6]int{len(n.pools), 0, len(n.disks), len(n.shares), len(n.shares), len(n.alerts)}[id]
	a.cur[id] = max(0, min(a.cur[id], count-1))
	if id == pIO {
		in := a.panel(r, id, panelNames[id], true)
		tag(r, fmt.Sprintf("net %.1f Gb/s", last(a.live.net)), t.fg, t.panel[id])
		a.ioFull(in)
		return
	}
	var lb, db Area
	if r.w >= 116 {
		lw := r.w * 42 / 100
		lb, db = r.sub(0, 0, lw, r.h), r.sub(lw, 0, r.w-lw, r.h)
	} else {
		lh := max(5, min(count+2, r.h-15))
		if id == pPool {
			lh = max(5, min(count*3+2, r.h-15))
		}
		lb, db = r.sub(0, 0, r.w, lh), r.sub(0, lh, r.w, r.h-lh)
	}
	in := a.panel(lb, id, panelNames[id], a.inner < 0)
	det := db.inner()
	det.y++
	det.h--
	title := func(s string) { a.frame(db, id, "", pad(s, min(width(s), db.w-8)), a.inner >= 0) }
	cur := a.cur[id]
	if id != pAlerts {
		tag(lb, "n new", t.fg, t.panel[id])
		if x := lb.w - 9; x >= 20 && id != pDisks {
			a.hitIn(lb, x, 0, 8, func() { a.press("n", "") })
		}
	}
	switch id {
	case pPool:
		if count == 0 {
			in.text(0, 0, pad("No pools yet. Press n to make one, or i to import one.", in.w), t.dim)
			title("pool")
			a.keys(db, []hint{{"n", "new pool"}, {"i", "import"}})
			return
		}
		h := 3
		if in.h < 3*count {
			h = 1
		}
		for i, p := range n.pools {
			s := in.sub(0, i*h, in.w, h)
			if i == cur {
				s.fill(t.sel)
				for l := 0; l < h; l++ {
					a.marker(in, i*h+l)
				}
			}
			x := s.textB(1, 0, pad(p.name, 9), t.title)
			x = s.text(x, 0, pad(p.state, 10), a.statusColor(p.state))
			s.text(x, 0, p.layout(), t.dim)
			s.right(0, fmt.Sprintf("%s of %s ", size(p.used), size(p.size)), t.fg)
			s.meter(1, 1, s.w-7, p.full(), t.heat, t.off)
			s.right(1, fmt.Sprintf("%3.0f%% ", p.full()*100), t.fg)
			for l := 0; l < h; l++ {
				a.hitIn(in, 0, i*h+l, in.w, func() { a.cur[pPool] = i })
			}
		}
		p := n.pools[cur]
		title(p.name)
		a.poolDetail(det, p)
		a.keys(db, []hint{{"s", "scrub"}, {"a", "add disks"}, {"e", "spare, cache, log"}, {"n", "new pool"}, {"i", "import"}, {"c", "clear errors"}, {"x", "destroy"}})
	case pDisks:
		// Disks are found, not created, so replace the "n new" tag.
		tag(lb, fmt.Sprintf("%d found", count), t.fg, t.panel[id])
		a.diskRows(in, cur)
		if count == 0 {
			in.text(0, 0, "No disks found.", t.dim)
			return
		}
		d := n.disks[cur]
		h := d.dev + "  " + d.model
		if d.bay != "" {
			h += "  bay " + d.bay
		}
		title(h)
		tag(db, d.status(), a.statusColor(d.status()), t.panel[id])
		a.diskDetail(det, d)
		a.keys(db, []hint{{"t", "test"}, {"l", "blink light"}, {"r", "replace"}, {"o", "take out"}, {"h", "next graph"}, {"c", "clear errors"}, {"x", "erase"}})
	case pShares:
		if count == 0 {
			in.text(0, 0, "No shares yet. Press n to make one.", t.dim)
			title("share")
			a.keys(db, []hint{{"n", "new share"}, {"p", "people"}})
			return
		}
		a.shareRows(in, cur)
		s := n.shares[cur]
		title(s.name)
		a.shareDetail(det, s)
		a.keys(db, []hint{{"e", "edit"}, {"d", "delete"}, {"n", "new share"}, {"p", "people"}})
	case pSnaps:
		tag(lb, fmt.Sprintf("%d shares", count), t.fg, t.panel[id])
		if count == 0 {
			in.text(0, 0, "Nothing to snapshot until there is a share.", t.dim)
			return
		}
		a.quiet = a.inner >= 0
		a.snapRows(in, cur)
		a.quiet = false
		s := n.shares[cur]
		title(s.name)
		a.snapDetail(det, s)
		if a.inner >= 0 {
			a.keys(db, []hint{{"r", "restore this one"}, {"d", "delete"}, {"esc", "back to list"}})
		} else {
			a.keys(db, []hint{{"enter", "pick a snapshot"}, {"n", "take one now"}, {"e", "schedule"}})
		}
	case pAlerts:
		a.alertRows(in, cur)
		if count == 0 {
			a.keys(db, []hint{{"s", "where alerts go"}})
			return
		}
		al := n.alerts[cur]
		title(ago(al.At))
		det.textB(0, 0, pad(al.Text, det.w), t.title)
		y := 2
		for _, l := range wrap(al.Detail, min(det.w, 76)) {
			det.text(0, y, l, t.fg)
			y++
		}
		y++
		det.text(0, y, "When", t.dim)
		det.text(13, y, al.At.Format("Mon 02 Jan 15:04"), t.fg)
		y++
		det.text(0, y, "Alerts go to", t.dim)
		det.text(13, y, a.deliveryText(), t.fg)
		if len(al.Todo) > 0 {
			det.text(0, y+1, "Could not reach "+strings.Join(al.Todo, " or ")+" yet, still trying.", t.warn)
		}
		ks := []hint{{"a", "acknowledge"}, {"s", "where alerts go"}}
		if al.Disk != "" {
			ks = append([]hint{{"enter", "go to " + al.Disk}}, ks...)
		}
		a.keys(db, ks)
	}
}

func (a *App) deliveryText() string {
	var o []string
	if a.n.cfg.Deliver.Discord {
		o = append(o, "Discord")
	}
	if a.n.cfg.Deliver.Ntfy {
		o = append(o, "ntfy")
	}
	if o == nil {
		return "this screen only"
	}
	return strings.Join(o, " and ")
}

func (a *App) ioFull(r Area) {
	t, n := a.t, a.n
	busy := 0
	if r.h > 24 {
		busy = len(n.disks) + 2
	}
	nh := max(3, (r.h-busy)/4)
	a.ioGraph(r.sub(0, 0, r.w, r.h-busy-nh-1))
	g := r.sub(0, r.h-busy-nh, r.w, nh)
	m := top(a.live.net, r.w, .1)
	g.graph(a.live.net, 0, m, func(v float64) Color { return mix(t.panel[pSnaps], t.title, v*.7) }, false)
	s := fmt.Sprintf(" network %.2f Gb/s ", last(a.live.net))
	g.sub(0, 0, width(s), 1).wipe()
	g.textB(0, 0, s, t.panel[pSnaps])
	if busy > 0 {
		b := r.sub(0, r.h-busy+1, r.w, busy-1)
		b.text(0, 0, "How busy each disk is", t.dim)
		for i, d := range n.disks {
			b.textB(0, i+1, pad(d.dev, 9), t.title)
			b.text(9, i+1, pad(d.pool, 6), t.dim)
			b.meter(16, i+1, b.w-22, a.live.busy[d.dev], t.heat, t.off)
			b.right(i+1, fmt.Sprintf("%3.0f%%", a.live.busy[d.dev]*100), t.fg)
		}
	}
}

func (a *App) kv(r Area, y int, k, v string, c Color) int {
	r.text(0, y, pad(k, 13), a.t.dim)
	r.text(13, y, pad(v, max(0, min(width(v), r.w-13))), c)
	return y + 1
}
