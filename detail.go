package main

import (
	"fmt"
	"strings"
)

func (a *App) poolDetail(r Area, p *Pool) {
	t, n := a.t, a.n
	y := a.kv(r, 0, "state", p.state, a.statusColor(p.state))
	y = a.kv(r, y, "space", fmt.Sprintf("%s used, %s free of %s", size(p.used), size(p.free()), size(p.size)), t.fg)
	spare := p.spare()
	lose, c := fmt.Sprintf("%d disks", spare), t.fg
	switch {
	case spare < 0:
		lose, c = "it already lost too many", t.bad
	case spare == 0:
		lose, c = "nothing, no redundancy", t.bad
	case spare == 1:
		lose = "1 disk"
	}
	if spare > 0 && p.state == "DEGRADED" {
		lose, c = strings.Replace(lose, " ", " more ", 1), t.warn
	}
	if len(p.data()) > 1 && spare > 0 {
		lose += " in each group"
	}
	y = a.kv(r, y, "can lose", lose, c)
	if j := p.job; j != nil {
		y = a.kv(r, y, j.kind, j.String(), t.warn)
		r.meter(13, y, min(50, r.w-13), j.pct, t.read, t.off)
		y++
	} else {
		y = a.kv(r, y, "last scrub", scrubText(p), t.fg)
	}
	if p.errors > 0 {
		y = a.kv(r, y, "damage", count(p.errors, "file or block", "files or blocks")+", see zpool status -v "+p.name, t.bad)
	}
	y++
	for _, v := range p.vdevs {
		head := v.name
		if v.kind == "disk" || v.kind == "file" {
			head = "disk"
		}
		if v.class != "" && v.class != "normal" {
			head = v.class + " " + head
		}
		r.text(0, y, pad(head, 14)+"  temp   read write cksum", t.dim)
		y++
		for i, d := range v.disks {
			g := "├─ "
			if i == len(v.disks)-1 {
				g = "└─ "
			}
			x := r.text(0, y, g, t.line)
			x = r.textB(x, y, pad(d.dev, 11), t.title)
			x = a.temp(r, x, y, d)
			x = r.text(x+2, y, fmt.Sprintf("%5d %5d", d.zr, d.zw), t.fg)
			c := t.fg
			if d.zc > 0 {
				c = t.warn
			}
			x = r.text(x, y, fmt.Sprintf(" %5d", d.zc), c)
			st := d.status()
			if d.failed() && d.zstate != "" {
				st = d.zstate
			}
			if d.filling {
				r.text(x+3, y, "FILLING", t.warn)
			} else if d.role == "standing in" {
				r.text(x+3, y, "STANDING IN", t.warn)
			} else {
				r.text(x+3, y, st, a.statusColor(st))
			}
			y++
		}
	}
	y++
	on := n.onPool(p.name)
	if y < r.h-1 && len(on) > 0 {
		r.text(0, y, "What is using the space", t.dim)
		y++
		for _, s := range on {
			if !s.missing && y < r.h {
				r.textB(0, y, pad(s.name, 13), t.title)
				r.meter(13, y, max(5, min(40, r.w-21)), s.used/max(p.size, 1e-9), t.read, t.off)
				r.right(y, size(s.used), t.fg)
				y++
			}
		}
	}
}

func ms(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.1f ms", v)
	}
	return fmt.Sprintf("%.0f ms", v)
}

func (a *App) diskDetail(r Area, d *Disk) {
	t, n := a.t, a.n
	col := func(v int) Color {
		if v > 0 {
			return t.warn
		}
		return t.fg
	}
	y := 0
	if d.failed() {
		why := "ZFS says it is " + strings.ToLower(d.zstate)
		if d.missing {
			why = "not here, ZFS expects it"
		}
		y = a.kv(r, y, "state", why, t.bad)
	}
	use := "nothing, it is blank"
	switch {
	case d.pool != "":
		use = "pool " + d.pool
		switch d.role {
		case "log":
			use = "write log of " + d.pool
		case "cache":
			use = "read cache of " + d.pool
		case "spare":
			use = "spare of " + d.pool + ", ready to take over"
		case "standing in":
			use = "spare of " + d.pool + ", standing in for a dead disk"
		}
	case d.holds != "":
		use = d.holds
	}
	y = a.kv(r, y, "used for", use, t.fg)
	y = a.kv(r, y, "size", d.size(), t.fg)
	h := d.h
	switch {
	case d.missing:
	case d.smart():
		if h.Failing {
			y = a.kv(r, y, "verdict", "the disk says it is failing", t.bad)
		}
		if h.Temp > 0 {
			y = a.kv(r, y, "temperature", fmt.Sprintf("%.0f°C", h.Temp), t.heat(d.heat()))
		}
		re := fmt.Sprint(h.Realloc)
		if w := h.reallocWeek(); w > 0 {
			re += fmt.Sprintf("   +%d this week", w)
		}
		y = a.kv(r, y, "reallocated", re, col(h.Realloc))
		y = a.kv(r, y, "pending", fmt.Sprintf("%d   uncorrectable %d", h.Pending, h.Uncorr), col(h.Pending+h.Uncorr))
	case h == nil:
		y = a.kv(r, y, "SMART", "not checked yet", t.dim)
	default:
		y = a.kv(r, y, "SMART", "this disk does not report its health", t.dim)
	}
	if d.pool != "" {
		y = a.kv(r, y, "zfs errors", fmt.Sprintf("read %d   write %d   cksum %d", d.zr, d.zw, d.zc), col(d.zr+d.zw+d.zc))
	}
	if h != nil && h.Lat > 0 {
		lat, lc := ms(h.Lat), t.fg
		if s, ok := n.siblingLat(d); ok {
			lat += fmt.Sprintf("   other disks in %s: %s", d.pool, ms(s))
			if h.Slow > 0 {
				lc = t.warn
			}
		}
		y = a.kv(r, y, "latency", lat, lc)
	}
	if d.smart() {
		if h.TestPct >= 0 {
			y = a.kv(r, y, "self test", fmt.Sprintf("running, %.0f%%", h.TestPct*100), t.warn)
		} else if h.LastTest != "" {
			c := t.fg
			if h.TestBad {
				c = t.bad
			}
			y = a.kv(r, y, "self test", h.LastTest, c)
		}
		if h.Hours > 0 {
			y = a.kv(r, y, "age", fmt.Sprintf("%.1f years powered on", float64(h.Hours)/8766), t.fg)
		}
	}
	if d.tran != "" {
		y = a.kv(r, y, "connection", d.tran, t.fg)
	}
	y = a.kv(r, y, "serial", d.serial, t.fg)
	y = a.kv(r, y, "id", strings.TrimPrefix(d.id, "/dev/disk/by-id/"), t.dim)
	y++
	if h == nil || r.h-y < 3 {
		return
	}
	names := []string{"temperature", "latency", "reallocated sectors"}
	pick := []func(Sample) float64{func(s Sample) float64 { return s.Temp }, func(s Sample) float64 { return s.Lat }, func(s Sample) float64 { return float64(s.Realloc) }}[a.hist]
	var data []float64
	for _, s := range h.Days {
		data = append(data, pick(s))
	}
	x := r.text(0, y, "Last 30 days: ", t.dim)
	r.textB(x, y, names[a.hist], t.title)
	if a.hist != 1 && !h.Smart {
		r.text(0, y+1, "This disk does not report it.", t.dim)
		return
	}
	if len(data) < 4 {
		r.text(0, y+1, "Two samples a day, "+count(len(data), "so far", "so far")+". The graph starts at four.", t.dim)
		return
	}
	gh := min(14, r.h-y-1)
	hi := top(data, len(data), []float64{45, 5, 5}[a.hist])
	lo := []float64{20, 0, 0}[a.hist]
	// Each sample is stretched across the panel so the shape is readable.
	gw := min(r.w, 90)
	wide := make([]float64, gw*2)
	for i := range wide {
		wide[i] = data[i*len(data)/len(wide)]
	}
	r.sub(0, y+1, gw, gh).graph(wide, lo, hi, t.heat, false)
}

func (a *App) shareDetail(r Area, s *Share) {
	t, n := a.t, a.n
	c := s.c()
	y := 0
	if s.missing {
		for _, l := range wrap("There are settings for "+s.path+", but it is not on any pool that is up. If the pool is missing, bring it back and this returns with it. Press d to forget the settings.", min(76, r.w)) {
			r.text(0, y, l, t.warn)
			y++
		}
		return
	}
	if s.block {
		y = a.kv(r, y, "type", "iSCSI disk", t.fg)
		y = a.kv(r, y, "size", fmt.Sprintf("%.4gG, %s written", s.sizeG, size(s.used)), t.fg)
		y = a.kv(r, y, "lives on", s.path, t.fg)
		if c.Target == "" {
			y = a.kv(r, y, "target", "not shared, press e", t.dim)
		} else {
			y = a.kv(r, y, "target", c.Target, t.r2)
			y = a.kv(r, y, "allowed", c.Initiator, t.fg)
			if !s.live {
				y = a.kv(r, y, "problem", "the target is not running", t.bad)
			}
		}
	} else {
		if who := n.cfg.homeOf(s.path); who == "" {
			y = a.kv(r, y, "type", "folder", t.fg)
		} else if n.cfg.person(who) {
			y = a.kv(r, y, "type", "home folder of "+who, t.fg)
		} else {
			y = a.kv(r, y, "type", "home folder of "+who+", who is gone", t.warn)
		}
		y = a.kv(r, y, "used", size(s.used)+" on "+s.pool, t.fg)
		if s.limitG > 0 {
			y = a.kv(r, y, "limit", fmt.Sprintf("%.4gG, old versions not counted", s.limitG), t.fg)
		}
		if !s.mounted {
			y = a.kv(r, y, "problem", "not mounted", t.bad)
		}
		if c.SMB {
			y = a.kv(r, y, "SMB", `\\`+n.host+`\`+s.name, t.r2)
		}
		if c.NFS {
			y = a.kv(r, y, "NFS", n.host+":"+s.mount, t.r2)
		}
		if c.KeepPerms {
			y = a.kv(r, y, "permissions", "real Linux owners and modes are kept", t.warn)
		}
	}
	if s.origin != "" {
		y = a.kv(r, y, "opened from", s.origin, t.warn)
	}
	if !s.block {
		y++
		r.text(0, y, "Who can use it", t.dim)
		y++
		if !c.SMB && !c.NFS {
			r.text(0, y, "nobody, it is not shared. Press e to share it.", t.dim)
			y++
		}
		if c.SMB {
			for _, p := range n.who() {
				if c.Private && c.Access[p] == 0 {
					continue
				}
				r.textB(0, y, pad(p, 13), t.title)
				v := c.Access[p]
				r.text(13, y, accText[v], []Color{t.dim, t.fg, t.ok}[v])
				y++
			}
		}
		if c.NFS {
			m := 1
			if c.NFSWrite {
				m = 2
			}
			r.textB(0, y, pad("NFS", 13), t.title)
			r.text(13, y, accText[m]+" from "+c.NFSNet, []Color{t.dim, t.fg, t.ok}[m])
			y++
		}
	}
	y++
	r.text(0, y, "Connected now", t.dim)
	y++
	if len(s.clients) == 0 {
		r.text(0, y, "nobody", t.dim)
	}
	named := false
	for _, c := range s.clients {
		named = named || c.addr() != ""
	}
	for _, c := range s.clients {
		x := r.text(0, y, pad(c.host, 16)+" ", t.fg)
		if named {
			x = r.text(x, y, pad(c.addr(), 16), t.dim)
		}
		x = r.text(x, y, pad(c.proto, 7), t.r2)
		r.text(x, y, c.doing, t.fg)
		y++
	}
}

// who lists everybody a share can be opened to.
func (n *NAS) who() (o []string) {
	for _, p := range n.cfg.People {
		o = append(o, p.Name)
	}
	return append(o, "guests")
}

var accText = []string{"no access", "read", "read/write"}

func (a *App) snapDetail(r Area, s *Share) {
	t := a.t
	c := s.c()
	var k []string
	for _, v := range []struct {
		n int
		s string
	}{{c.Hourly, "hourly"}, {c.Daily, "daily"}, {c.Weekly, "weekly"}, {c.Monthly, "monthly"}} {
		if v.n > 0 {
			k = append(k, fmt.Sprintf("%d %s", v.n, v.s))
		}
	}
	kt := strings.Join(k, ", ")
	if kt == "" {
		kt = "nothing automatic"
	}
	y := a.kv(r, 0, "keeps", kt, t.fg)
	l := a.n.snaps[s.path]
	tot := 0.0
	for _, x := range l {
		tot += x.used
	}
	y = a.kv(r, y, "space", "at least "+size(tot)+" held by old versions", t.fg)
	y++
	if a.inner >= len(l) {
		a.inner = len(l) - 1
	}
	a.list(r.sub(0, y, r.w, r.h-y), len(l), a.inner, func(i int, w Area) {
		x := l[i]
		w.text(1, 0, x.at.Format("Mon 02 Jan 15:04"), t.fg)
		w.text(20, 0, pad(ago(x.at), 10), t.dim)
		w.text(31, 0, pad(x.kind, 8), t.r2)
		if x.kind == "other" {
			w.text(40, 0, pad(x.name, max(0, w.w-48)), t.dim)
		}
		w.right(0, size(x.used)+" ", t.fg)
	}, func(i int) { a.inner = i })
}
