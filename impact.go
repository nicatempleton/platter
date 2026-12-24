package main

import (
	"fmt"
	"strings"
	"time"
)

// ---- "What will this break?" ----

type seg struct {
	s    string
	c    Color
	bold bool
}

// Impact lists what depends on something before a risky step touches it.
type Impact struct {
	title  string
	lines  [][]seg
	cmds   []string
	button string
	off    int
	yes    func()
}

func (m *Impact) key(a *App, k, _ string) {
	switch k {
	case "esc", "q":
		a.pop()
	case "enter":
		a.pop()
		m.yes()
	case "down", "j":
		m.off++
	case "up", "k":
		m.off--
	}
}

func (m *Impact) draw(a *App, scr Area) {
	t := a.t
	w := min(92, scr.w-2)
	lines := append([][]seg{}, m.lines...)
	if len(m.cmds) > 0 {
		lines = append(lines, nil, []seg{{"What will run", t.dim, false}})
		for _, c := range m.cmds {
			for i, l := range wrap(c, w-12) {
				if i > 0 {
					l = "    " + l
				}
				lines = append(lines, []seg{{"│ ", t.line, false}, {l, t.r2, false}})
			}
		}
	}
	b := a.window(scr, w, len(lines)+4, m.title, t.warn)
	in := b.sub(3, 2, b.w-6, b.h-3)
	m.off = max(0, min(m.off, len(lines)-in.h))
	for y := 0; y < in.h && y+m.off < len(lines); y++ {
		x := 0
		for _, s := range lines[y+m.off] {
			x = in.write(x, y, s.s, s.c, s.bold)
		}
	}
	ks := []hint{{"enter", m.button}, {"esc", "stop here"}}
	if len(lines) > in.h {
		ks = append(ks, hint{"↑↓", fmt.Sprintf("scroll %d/%d", min(m.off+in.h, len(lines)), len(lines))})
	}
	a.keys(b, ks)
}

func (a *App) para(s string, c Color) (o [][]seg) {
	for _, l := range wrap(s, min(92, a.w-2)-6) {
		o = append(o, []seg{{l, c, false}})
	}
	return
}

// depends draws each share with the machines that are using it.
func (a *App) depends(shares []*Share) (o [][]seg) {
	t := a.t
	for i, s := range shares {
		g, bar := "├─ ", "│  "
		if i == len(shares)-1 {
			g, bar = "└─ ", "   "
		}
		o = append(o, []seg{{g, t.line, false}, {pad(s.name, 13), t.title, true}, {pad(s.kinds(), 9), t.r2, false},
			{padL(size(s.used), 6), t.fg, false}, {"   " + count(len(a.n.snaps[s.path]), "snapshot", "snapshots"), t.dim, false}})
		if len(s.clients) == 0 {
			o = append(o, []seg{{bar + "  ", t.line, false}, {"nobody connected", t.dim, false}})
		}
		for _, c := range s.clients {
			col := t.fg
			if c.busy {
				col = t.warn
			}
			o = append(o, []seg{{bar + "  ", t.line, false}, {pad(c.host, 16), t.fg, true}, {pad(c.addr(), 15), t.dim, false}, {pad(c.proto, 7), t.r2, false}, {c.doing, col, false}})
		}
	}
	return
}

func hasBlock(shares []*Share) bool {
	for _, s := range shares {
		if s.block && len(s.clients) > 0 {
			return true
		}
	}
	return false
}

// ---- Destroying a pool ----

func destroyPlan(c *Config, p *Pool, on []*Share) []Step {
	plan := unshare(c, on)
	var keep []string
	for _, x := range c.Pools {
		if x != p.name {
			keep = append(keep, x)
		}
	}
	c.Pools = keep
	plan = append(plan, try("systemctl", "disable", "--now", "zfs-scrub-monthly@"+p.name+".timer"),
		cmd("zpool", "destroy", "-f", p.name), c.save())
	for _, d := range p.members() {
		if !d.missing {
			plan = append(plan, wipe(d))
		}
	}
	return plan
}

func (a *App) destroyPool(p *Pool) {
	n, t := a.n, a.t
	if p.job != nil {
		a.say("%s is busy with a %s", p.name, p.job.kind)
		return
	}
	on := n.onPool(p.name)
	snaps := 0
	for ds, l := range n.snaps {
		if ds == p.name || strings.HasPrefix(ds, p.name+"/") {
			snaps += len(l)
		}
	}
	who := machines(on)
	var l [][]seg
	if len(on) == 0 && p.used < 1.0/1024/1024*50 {
		l = a.para("Nothing. There are no shares on "+p.name+".", t.ok)
	} else {
		l = a.para(fmt.Sprintf("%s, %s of data and %s would be gone for good.", count(len(on), "share", "shares"), size(p.used), count(snaps, "snapshot", "snapshots")), t.fg)
		if len(who) > 0 {
			l = append(l, a.para("In use right now by "+strings.Join(who, ", ")+".", t.bad)...)
		}
		if hasBlock(on) {
			l = append(l, a.para("An iSCSI disk is a VM's hard drive. Shut those VMs down first, or they will crash.", t.bad)...)
		}
	}
	var safe []string
	for _, o := range n.pools {
		if o != p {
			safe = append(safe, o.name)
		}
	}
	if safe != nil {
		l = append(l, a.para("Not touched: "+strings.Join(safe, ", ")+".", t.ok)...)
	}
	if len(on) > 0 {
		l = append(append(l, nil), a.depends(on)...)
	}
	a.push(&Impact{title: "What will destroying " + p.name + " break?", lines: l, button: "continue", yes: func() {
		plan := destroyPlan(n.cfg.clone(), p, on)
		a.push(&Confirm{title: "Destroy " + p.name + "?", danger: true, need: p.name,
			text: []string{"There is no undo. Its disks are wiped and go back to unused."}, cmds: show(plan),
			yes: func() { a.run(plan, p.name+" is gone", nil) }})
	}})
}

// ifUsed shows the impact of a step on one share, or goes straight on when
// nobody is connected to it.
func (a *App) ifUsed(s *Share, title, what string, next func()) {
	if len(s.clients) == 0 {
		next()
		return
	}
	one := []*Share{s}
	l := a.para(what, a.t.warn)
	if hasBlock(one) {
		l = append(l, a.para("An iSCSI disk is a VM's hard drive. Shut that VM down first, or it will crash.", a.t.bad)...)
	}
	l = append(append(l, nil), a.depends(one)...)
	a.push(&Impact{title: title, lines: l, button: "continue", yes: next})
}

// ---- Network changes that undo themselves ----

// NetCheck waits for a yes after a network change. The timer that undoes it
// runs outside the app, so it works even if this screen is gone.
type NetCheck struct{ p *Pending }

func (c *NetCheck) key(a *App, k, _ string) {
	switch k {
	case "enter":
		a.pop()
		a.run(keepNetPlan(), "Kept. This server is on "+c.p.New.String()+".", nil)
	case "esc":
		a.pop()
		a.run(append([]Step{try("systemctl", "stop", undoUnit+".timer")}, undoNetPlan()...), "Put back to "+c.p.Old.String(), nil)
	}
}

// expire takes the question away once the timer has undone the change.
func (a *App) expire() {
	for i, o := range a.over {
		if c, ok := o.(*NetCheck); ok && time.Now().After(c.p.Until.Add(3*time.Second)) && pending() == nil {
			a.over = append(a.over[:i:i], a.over[i+1:]...)
			a.say("Nobody answered, so the network is back on %s", c.p.Old)
			return
		}
	}
}

func (c *NetCheck) draw(a *App, scr Area) {
	t := a.t
	left := max(0, time.Until(c.p.Until))
	w := min(74, scr.w-2)
	body := wrap("Over SSH your connection drops here. Log back in at the new address, run platter, and this same question is waiting. If you can't get in, do nothing.", w-6)
	b := a.window(scr, w, len(body)+10, "Can you still reach this server?", t.warn)
	in := b.sub(3, 2, b.w-6, b.h-3)
	a.kv(in, 0, "was", c.p.Old.String(), t.dim)
	a.kv(in, 1, "now", c.p.New.String(), t.ok)
	y := 3
	for _, s := range body {
		in.text(0, y, s, t.fg)
		y++
	}
	y++
	x := in.text(0, y, "Going back in ", t.fg)
	in.textB(x, y, count(int(left.Seconds()+.999), "second", "seconds"), t.warn)
	in.meter(0, y+1, in.w, float64(left)/float64(netWait), func(float64) Color { return t.warn }, t.off)
	a.keys(b, []hint{{"enter", "keep it"}, {"esc", "put it back now"}})
}

func (a *App) changeNet(v Net) {
	n, t := a.n, a.t
	old := n.net4
	var used []*Share
	for _, s := range n.shares {
		if len(s.clients) > 0 {
			used = append(used, s)
		}
	}
	l := a.para(fmt.Sprintf("This server moves from %s to %s.", old, v), t.fg)
	if len(used) > 0 {
		l = append(l, a.para("Everything below drops. Anything set up with the old address stays cut off until you point it at the new one.", t.warn)...)
		if hasBlock(used) {
			l = append(l, a.para("VMs on iSCSI disks will hang or crash. Shut them down first.", t.bad)...)
		}
	}
	for _, d := range n.disks {
		if d.tran == "iscsi" && d.pool != "" {
			l = append(l, a.para("Pool "+d.pool+" sits on disks this server reaches over the network. It stops if they cannot be reached from the new address.", t.bad)...)
			break
		}
	}
	l = append(l, a.para(fmt.Sprintf("If you don't confirm within %.0f seconds, it all goes back.", netWait.Seconds()), t.ok)...)
	if len(used) > 0 {
		l = append(append(l, nil), a.depends(used)...)
	}
	plan := changeNetPlan(n.iface, old, v)
	a.push(&Impact{title: "What will this network change break?", lines: l, button: "change it", cmds: show(plan),
		yes: func() { a.run(plan, "", nil) }})
}
