package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	goodName  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	goodIQN   = regexp.MustCompile(`^(iqn\.\d{4}-\d{2}\.[a-z0-9.-]+(:[a-z0-9.:_-]+)?|eui\.[0-9a-f]{16})$`)
	goodNFS   = regexp.MustCompile(`^(\*|[A-Za-z0-9][A-Za-z0-9.-]*(/\d{1,2})?|[0-9a-fA-F:]+(/\d{1,3})?)$`)
	safePath  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]*$`)
	plainText = regexp.MustCompile(`^[\x20-\x7e]+$`)
)

const nameHelp = "Give it a short name: lowercase letters, digits and dashes"

func (a *App) fullKey(k string) {
	n, id := a.n, a.focus
	acts := len(k) == 1 && !strings.Contains("jkhw", k) || k == "enter" && (id == pShares || a.inner >= 0)
	if a.busy != "" && acts {
		a.say("Still working on the last change")
		return
	}
	if a.inner >= 0 {
		a.snapKey(k)
		return
	}
	switch k {
	case "esc":
		a.full = false
		return
	case "down", "j":
		a.cur[id]++ // drawFull keeps this in range
	case "up", "k":
		a.cur[id] = max(0, a.cur[id]-1)
	}
	// A key can arrive before the next redraw, so clamp here too.
	count := [6]int{len(n.pools), 1, len(n.disks), len(n.shares), len(n.shares), len(n.alerts)}[id]
	a.cur[id] = max(0, min(a.cur[id], count-1))
	cur := a.cur[id]
	switch id {
	case pPool:
		switch k {
		case "n":
			a.newPool()
		case "i":
			a.importPool()
		}
		if count == 0 {
			return
		}
		p := n.pools[cur]
		switch k {
		case "s":
			a.scrub(p)
		case "a":
			a.growPool(p)
		case "e":
			a.extras(p)
		case "c":
			a.clearErrors(p, "")
		case "x":
			a.destroyPool(p)
		}
	case pDisks:
		if count == 0 {
			return
		}
		d := n.disks[cur]
		switch k {
		case "t":
			a.testDisk(d)
		case "l":
			a.light(d)
		case "c":
			if p := n.pool(d.pool); p != nil && d.zr+d.zw+d.zc > 0 {
				a.clearErrors(p, d.guid)
			} else {
				a.say("ZFS has counted no errors on %s", d.dev)
			}
		case "r":
			a.replace(d)
		case "o":
			a.takeOut(d)
		case "x":
			a.erase(d)
		case "h":
			a.hist = (a.hist + 1) % 3
		}
	case pShares:
		switch k {
		case "n":
			a.newShare()
		case "p":
			a.peopleMenu()
		}
		if count == 0 {
			return
		}
		switch k {
		case "e", "enter":
			a.editShare(n.shares[cur])
		case "d":
			a.deleteShare(n.shares[cur])
		}
	case pSnaps:
		if count == 0 {
			return
		}
		s := n.shares[cur]
		switch k {
		case "enter":
			if len(n.snaps[s.path]) > 0 {
				a.inner = 0
			}
		case "n":
			a.snapNow(s)
		case "e":
			a.schedule(s)
		}
	case pAlerts:
		if k == "s" {
			a.push(a.deliveryForm())
		}
		if count == 0 {
			return
		}
		al := n.alerts[cur]
		switch k {
		case "a":
			key := al.key()
			a.run([]Step{do("acknowledge the alert", func() error {
				return editAlerts(func(l []*Alert) []*Alert {
					for _, x := range l {
						if x.key() == key {
							x.Acked = true
						}
					}
					return l
				})
			})}, "Acknowledged", nil)
		case "enter":
			for i, d := range n.disks {
				if d.dev == al.Disk {
					a.focus, a.cur[pDisks] = pDisks, i
				}
			}
		}
	}
}

// ---- Snapshots ----

func (a *App) snapNow(s *Share) {
	if s.missing {
		a.say("%s is not here", s.name)
		return
	}
	for _, x := range a.n.snaps[s.path] {
		if x.name == snapName("manual", nowFn()) {
			a.say("There is one from this very minute already")
			return
		}
	}
	a.run([]Step{do("zfs snapshot "+s.path+"@manual-...", func() error {
		_, err := read("zfs", "snapshot", s.path+"@"+snapName("manual", nowFn()))
		return err
	})}, "Snapshot of "+s.name+" taken", nil)
}

func (a *App) snapKey(k string) {
	n := a.n
	if a.cur[pSnaps] >= len(n.shares) || len(n.snaps[n.shares[a.cur[pSnaps]].path]) == 0 {
		a.inner = -1
		return
	}
	s := n.shares[a.cur[pSnaps]]
	l := n.snaps[s.path]
	a.inner = min(a.inner, len(l)-1)
	x := l[a.inner]
	full := s.path + "@" + x.name
	switch k {
	case "esc":
		a.inner = -1
	case "down", "j":
		a.inner = min(a.inner+1, len(l)-1)
	case "up", "k":
		a.inner = max(a.inner-1, 0)
	case "d":
		plan := []Step{cmd("zfs", "destroy", full)}
		a.push(&Confirm{title: "Delete this snapshot?", text: []string{"From " + x.at.Format("Mon 02 Jan 15:04") + ". The live files in " + s.name + " are not touched."},
			cmds: show(plan), yes: func() { a.run(plan, "Snapshot deleted", nil) }})
	case "r", "enter":
		a.restore(s, x, a.inner, full)
	}
}

func (a *App) restore(s *Share, x Snap, newer int, full string) {
	n := a.n
	when := x.at.Format("Mon 02 Jan 15:04")
	a.push(&Form{title: "Restore " + s.name + " from " + when, button: "continue",
		fields: []*Field{{label: "How", kind: kList, opts: []string{"Open it beside the current files", "Roll the whole share back to this point"}}},
		note: func(f *Form) string {
			if f.get("How").sel == 0 {
				return "Safe, and the way to get one file back. The old version appears as its own share with the same access, and you copy what you need."
			}
			return "Everything written since then is lost, and so are the newer snapshots."
		},
		submit: func(f *Form) string {
			if f.get("How").sel == 0 {
				n := a.n
				for _, o := range n.shares {
					if o.origin == full {
						return "That one is already open as " + o.name
					}
				}
				nn := n.openName(s.name, x.at)
				path := s.pool + "/" + nn
				plan := []Step{cmd("zfs", "clone", full, path)}
				c := n.cfg.clone()
				if s.cfg != nil {
					o := s.c()
					o.Name, o.Hourly, o.Daily, o.Weekly, o.Monthly = nn, 0, 0, 0, 0
					o.Access = map[string]int{}
					for k, v := range s.cfg.Access {
						o.Access[k] = v
					}
					if o.Target != "" {
						o.Target = iqn(n.host, nn)
					}
					c.Shares[path] = &o
					plan = append(plan, publish(c)...)
					if o.Target != "" {
						plan = append(plan, targetUp(path, &o)...)
					}
				}
				a.pop()
				a.push(&Confirm{title: "Open it as " + nn + "?", text: []string{"Delete that share when you are done with it. The snapshot stays for as long as it is open."},
					cmds: show(plan), yes: func() { a.run(plan, "Opened as "+nn, nil) }})
				return ""
			}
			for _, o := range n.shares {
				for _, sn := range n.snaps[s.path][:newer] {
					if o.origin == s.path+"@"+sn.name {
						return "Delete " + o.name + " first, it was opened from a newer snapshot"
					}
				}
			}
			c := s.c()
			var plan []Step
			if c.SMB {
				plan = append(plan, try("smbcontrol", "smbd", "close-share", c.Name))
			}
			if s.live {
				plan = append(plan, targetDown(s.cfg)...)
			}
			plan = append(plan, cmd("zfs", "rollback", "-r", full))
			if s.live {
				plan = append(plan, targetUp(s.path, s.cfg)...)
			}
			a.pop()
			a.ifUsed(s, "What will rolling back "+s.name+" break?", "Files change underneath everyone below, so they are disconnected first.", func() {
				a.push(&Confirm{title: "Roll back " + s.name + "?", danger: true, need: s.name,
					text: []string{fmt.Sprintf("Loses every change since %s and removes %s.", when, count(newer, "newer snapshot", "newer snapshots"))},
					cmds: show(plan), yes: func() { a.run(plan, s.name+" is back to "+when, nil) }})
			})
			return ""
		}})
}

func (a *App) schedule(s *Share) {
	if s.missing {
		a.say("%s is not here", s.name)
		return
	}
	o := s.c()
	f := &Form{title: "Snapshots of " + s.name, note: func(*Form) string {
		return "How many of each to keep. 0 turns that one off and leaves the ones it already took."
	}}
	names := []string{"Hourly", "Daily", "Weekly", "Monthly"}
	for i, v := range []int{o.Hourly, o.Daily, o.Weekly, o.Monthly} {
		f.fields = append(f.fields, &Field{label: names[i], kind: kText, text: strconv.Itoa(v)})
	}
	f.submit = func(f *Form) string {
		var v [4]int
		for i := range names {
			x, err := strconv.Atoi(f.fields[i].text)
			if err != nil || x < 0 || x > 999 {
				return names[i] + " should be a number from 0 to 999"
			}
			v[i] = x
		}
		o.Hourly, o.Daily, o.Weekly, o.Monthly = v[0], v[1], v[2], v[3]
		c := a.n.cfg.clone()
		c.Shares[s.path] = &o
		a.pop()
		a.run([]Step{c.save()}, "Schedule saved for "+s.name, nil)
		return ""
	}
	a.push(f)
}

// ---- Pools ----

func (a *App) scrub(p *Pool) {
	if p.job != nil {
		a.say("%s is busy with a %s", p.name, p.job.kind)
		return
	}
	a.run([]Step{cmd("zpool", "scrub", p.name)}, "Scrub started on "+p.name, nil)
}

// clearErrors sets the error counts back to zero, and wakes up a pool that ZFS
// paused because its disks were gone.
func (a *App) clearErrors(p *Pool, disk string) {
	bad := p.state == "SUSPENDED"
	for _, d := range p.members() {
		bad = bad || d.zr+d.zw+d.zc > 0
	}
	if !bad {
		a.say("ZFS has counted no errors on %s", p.name)
		return
	}
	argv := []string{"zpool", "clear", p.name}
	if disk != "" {
		argv = append(argv, disk)
	}
	ok := "Error counts are back to zero"
	if p.state == "SUSPENDED" {
		ok = p.name + " was told to go on"
	}
	a.run([]Step{do(strings.Join(argv, " "), func() error { _, err := read(argv...); return err })}, ok, nil)
}

func (a *App) unused() (ds []*Disk, labels []string) {
	for _, d := range a.n.disks {
		if d.status() == "UNUSED" || d.pool == "" && d.holds == "" && !d.missing && !d.system {
			ds = append(ds, d)
			bay := ""
			if d.bay != "" {
				bay = "bay " + d.bay + "  "
			}
			labels = append(labels, fmt.Sprintf("%-7s  %6s  %s%s  %s", d.dev, d.size(), bay, d.model, d.serial))
		}
	}
	return
}

// noDisks explains why there is nothing to pick from.
func (a *App) noDisks() {
	for _, d := range a.n.disks {
		if d.status() == "HAS DATA" {
			a.say("No blank disks. %s holds %s. Open disks and press x to erase it.", d.dev, d.holds)
			return
		}
	}
	a.say("No unused disks")
}

// addGroup plans one more group of disks for a pool, beside the ones it has.
// ZFS itself refuses a group that is not like the others, as long as nobody
// passes -f. ashift is the block size of the groups already there: a pool from
// another system may not hand it on to new disks by itself.
func addGroup(pool, layout, ashift string, ds []*Disk) (plan []Step) {
	argv := []string{"zpool", "add"}
	if n, err := strconv.Atoi(ashift); err == nil && n > 0 {
		argv = append(argv, "-o", "ashift="+ashift)
	}
	argv = append(argv, pool, layout)
	for _, d := range ds {
		plan = append(plan, blank(d))
		argv = append(argv, d.id)
	}
	return append(plan, cmd(argv...))
}

// growPool offers the two ways to grow: a disk for the group that is there, or
// a whole new group beside it.
func (a *App) growPool(p *Pool) {
	if p.job != nil {
		a.say("%s is busy with a %s", p.name, p.job.kind)
		return
	}
	if p.state != "ONLINE" {
		a.say("Fix %s first, it is %s", p.name, strings.ToLower(p.state))
		return
	}
	groups := p.data()
	if len(groups) == 0 {
		return
	}
	v := groups[0]
	single := v.kind == "disk" || v.kind == "file"
	if !single && v.kind != "mirror" && v.kind != "raidz" || single && len(groups) > 1 {
		a.say("Platter cannot grow a pool like %s yet", p.name)
		return
	}
	ds, labels := a.unused()
	if len(ds) == 0 {
		a.noDisks()
		return
	}

	// One disk more in the group. With several groups that would leave them uneven.
	copies := v.kind != "raidz"
	need := v.disks[0].bytes
	for _, d := range v.disks {
		need = min(need, d.bytes)
	}
	var fit []*Disk
	var fl []string
	for i, d := range ds {
		if len(groups) == 1 && d.bytes >= need*.999 {
			fit, fl = append(fit, d), append(fl, labels[i])
		}
	}

	// A new group is as wide as the ones there. A pool of one disk has no group to repeat.
	wide, layout := len(v.disks), strings.SplitN(v.name, "-", 2)[0]
	group := fmt.Sprintf("group of %d disks", wide)
	if v.kind == "mirror" && wide == 2 {
		group = "mirrored pair"
	}
	canGroup := !single && len(ds) >= wide

	var ways []string
	if canGroup {
		ways = append(ways, "a new "+group)
	}
	if len(fit) > 0 {
		ways = append(ways, map[bool]string{true: "one more copy", false: "one disk"}[copies])
	}
	short := fmt.Sprintf("A new %s needs %d blank disks, there is only %d.", group, wide, len(ds))
	if len(ways) == 0 {
		switch {
		case len(groups) > 1:
			a.say("%s", short)
		case single:
			a.say("No unused disk is big enough for %s", p.name)
		default:
			a.say("No blank disk is big enough to join. %s", short)
		}
		return
	}
	isGroup := func(f *Form) bool { return canGroup && f.get("Add").sel == 0 }
	picked := func(f *Form) (o []*Disk) {
		for i, on := range f.get("Disks").on {
			if on {
				o = append(o, ds[i])
			}
		}
		return
	}
	a.push(&Form{title: "Grow " + p.name, button: "continue",
		fields: []*Field{
			{label: "Add", kind: kChoice, opts: ways},
			{label: "Disks", kind: kMulti, opts: labels, on: make([]bool, len(ds)), show: isGroup},
			{label: "Disk", kind: kList, opts: fl, show: func(f *Form) bool { return !isGroup(f) }},
		},
		note: func(f *Form) string {
			if isGroup(f) {
				l := picked(f)
				if len(l) != wide {
					return fmt.Sprintf("Pick %d disks, %d picked. They can be another size than the ones in %s now.", wide, len(l), p.name)
				}
				s := fmt.Sprintf("About %s more space, at once. Files already there stay where they are.", size(usable(layout, l)))
				for _, d := range l {
					if d.bytes != l[0].bytes {
						s += " These disks are different sizes, so the bigger ones are partly wasted."
						break
					}
				}
				return s
			}
			s := "It becomes one more full copy of everything, so the pool can lose another disk. The space stays the same."
			if !copies {
				s = fmt.Sprintf("%s gets about %s bigger. It keeps the same protection and stays online while it spreads the data out.", p.name, size(need/tib*.93))
			}
			if !single && !canGroup {
				s += " " + short
			}
			return s
		},
		submit: func(f *Form) string {
			if isGroup(f) {
				l := picked(f)
				if len(l) != wide {
					return fmt.Sprintf("Pick %d disks, %d picked", wide, len(l))
				}
				ashift, _ := read("zpool", "get", "-Hp", "-o", "value", "ashift", p.name, v.name)
				plan := addGroup(p.name, layout, strings.TrimSpace(string(ashift)), l)
				var devs []string
				for _, d := range l {
					devs = append(devs, d.dev)
				}
				names := strings.Join(devs, " and ")
				if len(devs) > 2 {
					names = strings.Join(devs, ", ")
				}
				loses := count(v.spare()+1, "disk", "disks")
				a.pop()
				a.push(&Confirm{title: "Add a " + group + " to " + p.name + "?", need: p.name, danger: true,
					text: []string{"Uses all of " + names + ".",
						"This is for good: Platter cannot take the new " + group + " out again.",
						"Every group matters: if any one of them loses " + loses + ", all of " + p.name + " is lost."},
					cmds: show(plan), yes: func() { a.run(plan, p.name+" is bigger now", nil) }})
				return ""
			}
			d := fit[f.get("Disk").sel]
			to := v.name
			if copies {
				to = v.disks[0].zpath
			}
			plan := []Step{blank(d), cmd("zpool", "attach", p.name, to, d.id)}
			text := []string{d.dev + " joins " + p.name + "."}
			if !copies {
				text[0] += " A disk cannot be taken back out of a raidz pool later."
			}
			a.pop()
			a.push(&Confirm{title: "Add " + d.dev + " to " + p.name + "?", need: d.dev, danger: true,
				text: text, cmds: show(plan), yes: func() { a.run(plan, d.dev+" is joining "+p.name, nil) }})
			return ""
		}})
}

var extraKinds = []struct{ role, label, about string }{
	{"spare", "spare", "It waits, and takes the place of a disk that dies by itself. One spare helps every group in the pool."},
	{"cache", "read cache", "Files that are read often come from here once they no longer fit in memory. If it dies, nothing is lost. More memory helps more."},
	{"log", "write log", "Makes writes faster that have to be safe before the program goes on: NFS, databases and some VMs. Ordinary SMB copies do not get faster."},
}

// extras adds disks that hold no part of the data itself.
func (a *App) extras(p *Pool) {
	if p.state != "ONLINE" && p.state != "DEGRADED" {
		a.say("Fix %s first, it is %s", p.name, strings.ToLower(p.state))
		return
	}
	ds, labels := a.unused()
	if len(ds) == 0 {
		a.noDisks()
		return
	}
	least, most := 0.0, 0.0
	for _, v := range p.vital() {
		for _, d := range v.disks {
			if least == 0 || d.bytes > 0 && d.bytes < least {
				least = d.bytes
			}
			most = max(most, d.bytes)
		}
	}
	picked := func(f *Form) (o []*Disk) {
		for i, on := range f.get("Disks").on {
			if on {
				o = append(o, ds[i])
			}
		}
		return
	}
	var kinds []string
	for _, k := range extraKinds {
		kinds = append(kinds, k.label)
	}
	wrong := func(f *Form) string {
		k, l := extraKinds[f.get("Add a").sel], picked(f)
		switch {
		case len(l) == 0:
			return "Pick a disk"
		case k.role == "log" && len(l) > 2:
			return "One disk, or two for a mirrored log"
		case k.role == "spare" && p.spare() < 0:
			return "Fix " + p.name + " first"
		case k.role == "spare" && single(p):
			return p.name + " has no copies to rebuild from, so a spare cannot help it"
		}
		for _, d := range l {
			if k.role == "spare" && d.bytes < least*.999 {
				return d.dev + " is smaller than the disks in " + p.name + ", so it could not take over"
			}
		}
		return ""
	}
	a.push(&Form{title: "Help for " + p.name, button: "continue",
		fields: []*Field{{label: "Add a", kind: kChoice, opts: kinds}, {label: "Disks", kind: kMulti, opts: labels, on: make([]bool, len(ds))}},
		note: func(f *Form) string {
			k, l := extraKinds[f.get("Add a").sel], picked(f)
			s := k.about
			if k.role == "log" {
				if len(l) == 2 {
					s += " Two disks keep a copy of each other."
				} else {
					s += " It only needs a few GB. With one disk, the last seconds are lost if it dies in the same moment as the power."
				}
			}
			for _, d := range l {
				if k.role != "spare" && !d.ssd {
					s += " " + d.dev + " is a spinning disk, which makes things slower, not faster."
					break
				}
				if k.role == "spare" && d.bytes < most*.999 && d.bytes >= least*.999 {
					s += " " + d.dev + " is too small to take over from the bigger disks in " + p.name + "."
					break
				}
			}
			return s + " You can take it out again later."
		},
		submit: func(f *Form) string {
			if e := wrong(f); e != "" {
				return e
			}
			k, l := extraKinds[f.get("Add a").sel], picked(f)
			argv := []string{"zpool", "add"}
			if out, err := read("zpool", "get", "-Hp", "-o", "value", "ashift", p.name); err == nil && k.role == "log" {
				if n, _ := strconv.Atoi(strings.TrimSpace(string(out))); n > 0 {
					argv = append(argv, "-o", "ashift="+strconv.Itoa(n))
				}
			}
			argv = append(argv, p.name, k.role)
			if k.role == "log" && len(l) == 2 {
				argv = append(argv, "mirror")
			}
			var plan []Step
			var devs []string
			for _, d := range l {
				plan = append(plan, blank(d))
				argv = append(argv, d.id)
				devs = append(devs, d.dev)
			}
			plan = append(plan, cmd(argv...))
			names := strings.Join(devs, " and ")
			a.pop()
			a.push(&Confirm{title: "Use " + names + " as " + k.label + " for " + p.name + "?", text: []string{"Uses all of " + names + "."}, cmds: show(plan),
				yes: func() { a.run(plan, p.name+" now has a "+k.label+" on "+names, nil) }})
			return ""
		}})
}

// single says if a pool keeps no copies at all.
func single(p *Pool) bool {
	for _, v := range p.vital() {
		if v.kind != "disk" && v.kind != "file" {
			return false
		}
	}
	return true
}

// takeOut removes a disk the pool can do without: a spare, cache or log, or a
// dead disk whose place a spare has taken.
func (a *App) takeOut(d *Disk) {
	p := a.n.pool(d.pool)
	if p == nil {
		a.say("%s is not in a pool", d.dev)
		return
	}
	var v *Vdev
	for _, x := range p.vdevs {
		for _, o := range x.disks {
			if o == d {
				v = x
			}
		}
	}
	var plan []Step
	out := []*Disk{d}
	text := ""
	switch {
	case v == nil:
		return
	case d.covered:
		plan = []Step{cmd("zpool", "detach", p.name, d.guid)}
		text = "The spare that stands in for it takes its place for good. " + p.name + " then has one spare less."
		out = nil
	case d.role == "standing in":
		for _, o := range v.disks {
			if o.failed() && o.covered {
				a.say("%s stands in for a dead disk. Replace %s with r, and it goes back to waiting", d.dev, o.dev)
				return
			}
		}
		a.say("%s stands in for another disk, it cannot go now", d.dev)
		return
	case d.role == "log":
		what := d.guid
		if v.kind == "mirror" {
			what, out = v.name, v.disks
		}
		plan = []Step{cmd("zpool", "remove", p.name, what)}
		text = p.name + " goes on without a write log. Nothing is lost."
	case d.role == "cache" || d.role == "spare":
		plan = []Step{cmd("zpool", "remove", p.name, d.guid)}
		text = p.name + " goes on without it. Nothing is lost."
	default:
		a.say("%s holds part of %s. To swap it for another disk, press r", d.dev, p.name)
		return
	}
	var devs []string
	for _, o := range out {
		devs = append(devs, o.dev)
		if !o.missing && !o.failed() {
			plan = append(plan, wipe(o))
		}
	}
	names := strings.Join(devs, " and ")
	if names == "" {
		names = d.dev
	}
	a.push(&Confirm{title: "Take " + names + " out of " + p.name + "?", text: []string{text}, cmds: show(plan),
		yes: func() { a.run(plan, names+" is out of "+p.name, nil) }})
}

var layouts = []string{"mirror", "raidz1", "raidz2", "raidz3", "single"}
var leastDisks = map[string]int{"mirror": 2, "raidz1": 3, "raidz2": 4, "raidz3": 5, "single": 1}

func createPool(c *Config, name, layout string, ds []*Disk) []Step {
	var plan []Step
	argv := []string{"zpool", "create", "-o", "ashift=12", "-o", "autotrim=on", "-O", "compression=lz4", "-O", "atime=off", "-O", "xattr=sa", name}
	if layout != "single" {
		argv = append(argv, layout)
	}
	for _, d := range ds {
		plan = append(plan, blank(d))
		argv = append(argv, d.id)
	}
	plan = append(plan, cmd(argv...))
	return append(plan, adopt(c, name)...)
}

// adopt records a pool as expected at boot and turns on its monthly scrub.
func adopt(c *Config, name string) []Step {
	have := false
	for _, p := range c.Pools {
		have = have || p == name
	}
	if !have {
		c.Pools = append(c.Pools, name)
	}
	return []Step{c.save(), cmd("systemctl", "enable", "--now", "zfs-scrub-monthly@"+name+".timer")}
}

func (a *App) newPool() {
	ds, labels := a.unused()
	if len(ds) == 0 {
		a.noDisks()
		return
	}
	picked := func(f *Form) (o []*Disk) {
		for i, on := range f.get("Disks").on {
			if on {
				o = append(o, ds[i])
			}
		}
		return
	}
	a.push(&Form{title: "New pool", button: "continue",
		fields: []*Field{
			{label: "Name", kind: kText},
			{label: "Disks", kind: kMulti, opts: labels, on: make([]bool, len(ds))},
			{label: "Layout", kind: kChoice, opts: layouts},
		},
		note: func(f *Form) string {
			p, l := picked(f), layouts[f.get("Layout").sel]
			if len(p) < leastDisks[l] {
				return fmt.Sprintf("%s needs at least %s, %d picked.", l, count(leastDisks[l], "disk", "disks"), len(p))
			}
			s := fmt.Sprintf("About %s usable. ", size(usable(l, p)))
			switch l {
			case "single":
				s += "If any disk dies, the whole pool is lost."
			case "mirror":
				s += "Survives until the last disk."
			case "raidz1":
				s += "Survives one dead disk."
			case "raidz2":
				s += "Survives two dead disks."
			case "raidz3":
				s += "Survives three dead disks."
			}
			for _, d := range p {
				if d.bytes != p[0].bytes && l != "single" {
					s += " The disks are different sizes, so the bigger ones are partly wasted."
					break
				}
			}
			return s
		},
		submit: func(f *Form) string {
			name, l, p := f.get("Name").text, layouts[f.get("Layout").sel], picked(f)
			if e := a.poolName(name); e != "" {
				return e
			}
			if len(p) < leastDisks[l] {
				return fmt.Sprintf("Pick at least %s for %s", count(leastDisks[l], "disk", "disks"), l)
			}
			var devs []string
			for _, d := range p {
				devs = append(devs, d.dev)
			}
			plan := createPool(a.n.cfg.clone(), name, l, p)
			a.pop()
			a.push(&Confirm{title: "Create " + name + "?", danger: true, need: name,
				text: []string{"Uses all of " + strings.Join(devs, ", ") + "."}, cmds: show(plan),
				yes: func() {
					a.run(plan, name+" is ready", func() {
						for i, x := range a.n.pools {
							if x.name == name {
								a.cur[pPool] = i
							}
						}
					})
				}})
			return ""
		}})
}

func (a *App) poolName(name string) string {
	if !goodName.MatchString(name) {
		return nameHelp
	}
	if a.n.pool(name) != nil {
		return "There is already a pool called " + name
	}
	for _, p := range a.n.cfg.Pools {
		if p == name {
			return "There is a missing pool called " + name + ", pick another name"
		}
	}
	for _, bad := range []string{"mirror", "raidz", "draid", "spare", "log"} {
		if strings.HasPrefix(name, bad) {
			return "ZFS keeps that name for itself"
		}
	}
	if _, err := os.Lstat("/" + name); err == nil {
		return "There is already a /" + name + " on this server"
	}
	return ""
}

type found struct{ name, id, state, note string }

var impLine = regexp.MustCompile(`(?m)^\s*(pool|id|state|status|action): (.*)$`)

// importable parses `zpool import`, which has no JSON form.
func importable(out string) (o []found) {
	for _, m := range impLine.FindAllStringSubmatch(out, -1) {
		if m[1] == "pool" {
			o = append(o, found{name: m[2]})
			continue
		}
		if len(o) == 0 {
			continue
		}
		p := &o[len(o)-1]
		switch m[1] {
		case "id":
			p.id = m[2]
		case "state":
			p.state = m[2]
		case "status":
			p.note = m[2]
		}
	}
	return
}

// systemDir says if a path belongs to the server itself.
func systemDir(path string) bool {
	path = filepath.Clean(path)
	top, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch top {
	case "", "bin", "boot", "dev", "etc", "home", "lib", "lib32", "lib64", "libx32", "proc", "root", "run", "sbin", "sys", "tmp", "usr", "var":
		return true
	case "mnt", "media", "opt", "srv":
		return rest == ""
	}
	return false
}

// checkMounts looks where a pool that was just imported wants its folders. One
// that held an operating system would cover /home or /var of this server.
func checkMounts(pool string) Step {
	return do("check that its folders do not cover this server's own", func() error {
		out, err := read("zfs", "list", "-Hp", "-r", "-t", "filesystem", "-o", "name,mountpoint,canmount", pool)
		for _, l := range strings.Split(string(out), "\n") {
			if f := strings.Split(l, "\t"); len(f) == 3 && f[2] == "on" && strings.HasPrefix(f[1], "/") && systemDir(f[1]) {
				err = fmt.Errorf("%s wants to be at %s, on top of this server's own files. If you know what is in it, give it another place with zfs set mountpoint. The pool was let go again", f[0], f[1])
				break
			}
		}
		if err != nil {
			read("zpool", "export", pool)
		}
		return err
	})
}

func (a *App) importPool() {
	out, err := read("zpool", "import", "-d", "/dev/disk/by-id")
	ps := importable(string(out))
	var gone []string
	for _, l := range a.n.lost {
		here := false
		for _, p := range ps {
			here = here || p.name == l
		}
		if !here {
			gone = append(gone, l)
		}
	}
	if len(ps)+len(gone) == 0 {
		if err != nil && !strings.Contains(err.Error(), "no pools available") {
			a.say("%s", oneLine(err.Error()))
			return
		}
		a.say("No pool to import on the attached disks")
		return
	}
	var l []string
	for _, p := range ps {
		l = append(l, fmt.Sprintf("%-12s %-9s id %s", p.name, p.state, p.id))
	}
	for _, g := range gone {
		l = append(l, "forget "+g+", its disks will not come back")
	}
	a.push(&Form{title: "Import a pool", button: "continue",
		fields: []*Field{{label: "Pool", kind: kList, opts: l}},
		note: func(f *Form) string {
			if f.get("Pool").sel >= len(ps) {
				return "Platter stops waiting for it and drops the shares it had. The disks are not here, so nothing on them changes."
			}
			if s := ps[f.get("Pool").sel].note; s != "" {
				return s
			}
			return "It keeps its data, folders and snapshots. Nothing in it is shared until you say so."
		},
		submit: func(f *Form) string {
			if i := f.get("Pool").sel - len(ps); i >= 0 {
				a.pop()
				a.forgetPool(gone[i])
				return ""
			}
			p := ps[f.get("Pool").sel]
			if a.n.pool(p.name) != nil {
				return "There is already a pool called " + p.name
			}
			if !safePath.MatchString(p.name) {
				return "Platter cannot use that name"
			}
			argv := []string{"zpool", "import", "-N", "-d", "/dev/disk/by-id"}
			text := []string{"Its data stays as it is."}
			forced := strings.Contains(p.note, "last accessed by another system")
			if forced {
				argv = append(argv, "-f")
				text = append(text, "It was last used by another machine. If that machine still has it open, using it from both will destroy it. Make sure it is off or has let go of the pool.")
			}
			plan := []Step{cmd(append(argv, p.id)...), checkMounts(p.name), cmd("zfs", "mount", "-R", p.name)}
			plan = append(plan, adopt(a.n.cfg.clone(), p.name)...)
			need := ""
			if forced {
				need = p.name
			}
			a.pop()
			a.push(&Confirm{title: "Import " + p.name + "?", danger: forced, need: need, text: text, cmds: show(plan),
				yes: func() { a.run(plan, p.name+" is in", nil) }})
			return ""
		}})
}

// forgetPool drops the settings of a pool that is not coming back.
func (a *App) forgetPool(name string) {
	c := a.n.cfg.clone()
	c.dropPool(name)
	on := a.n.onPool(name)
	plan := append(unshare(c, on), try("systemctl", "disable", "--now", "zfs-scrub-monthly@"+name+".timer"))
	var text []string
	if len(on) > 0 {
		var l []string
		for _, s := range on {
			l = append(l, s.name)
		}
		text = append(text, "Forgets the settings of "+strings.Join(l, ", ")+": who could use them and how many snapshots to keep.")
	}
	a.push(&Confirm{title: "Forget " + name + "?", danger: true, need: name, text: append(text, "No disk is touched."), cmds: show(plan),
		yes: func() { a.run(plan, name+" is forgotten", nil) }})
}

// ---- Disks ----

func (a *App) testDisk(d *Disk) {
	switch {
	case d.failed():
		a.say("%s is not responding, so it cannot be tested", d.dev)
		return
	case !d.smart():
		a.say("%s has no self test", d.dev)
		return
	case d.h.TestPct >= 0:
		a.say("Already testing %s", d.dev)
		return
	}
	a.push(&Form{title: "Test " + d.dev, button: "start",
		fields: []*Field{{label: "Test", kind: kList, opts: []string{"Short, a couple of minutes", "Long, reads the whole disk, hours on a big one"}}},
		note: func(*Form) string {
			return "The disk stays in use. Short tests already run weekly and long ones monthly."
		},
		submit: func(f *Form) string {
			kind := []string{"short", "long"}[f.get("Test").sel]
			a.pop()
			a.run([]Step{cmd("smartctl", "-t", kind, d.path), cmd("systemctl", "start", "platter-check.service")}, "Test started on "+d.dev, nil)
			return ""
		}})
}

func (a *App) light(d *Disk) {
	l := bayLight(d.dev)
	if l == "" {
		a.say("%s is not in a bay with a light Platter can switch", d.dev)
		return
	}
	v, m := "1", "The light on bay "+d.bay+" is on. Press l again to stop."
	if d.blink {
		v, m = "0", "Light off"
	}
	a.run([]Step{do("echo "+v+" > "+l, func() error { return os.WriteFile(l, []byte(v), 0644) })}, m, nil)
}

func (a *App) erase(d *Disk) {
	switch {
	case d.system:
		a.say("%s runs this server", d.dev)
		return
	case d.pool != "":
		a.say("%s is part of %s", d.dev, d.pool)
		return
	case d.holds == "":
		a.say("%s is already blank", d.dev)
		return
	}
	plan := []Step{wipe(d)}
	a.push(&Confirm{title: "Erase " + d.dev + "?", danger: true, need: d.dev,
		text: []string{fmt.Sprintf("%s, %s, serial %s. It holds %s.", d.model, d.size(), d.serial, d.holds), "Afterwards nothing on it can be reached and it can go in a pool."},
		cmds: show(plan), yes: func() { a.run(plan, d.dev+" is blank", nil) }})
}

func (a *App) replace(d *Disk) {
	p := a.n.pool(d.pool)
	if p == nil {
		a.say("%s is not in a pool", d.dev)
		return
	}
	if d.role == "cache" || d.role == "spare" || d.role == "standing in" {
		a.say("Press o to take %s out, then add another from the pool with e", d.dev)
		return
	}
	if p.job != nil && p.job.kind != "scrub" {
		a.say("Wait for the %s on %s to finish", p.job.kind, p.name)
		return
	}
	ds, labels := a.unused()
	need := d.bytes
	if need == 0 { // a missing disk nothing is known about: its neighbours will do
		for _, v := range p.vdevs {
			for _, o := range v.disks {
				if v.name == d.vdev && o.bytes > 0 && (need == 0 || o.bytes < need) {
					need = o.bytes
				}
			}
		}
	}
	var fit []*Disk
	var fl []string
	for i, x := range ds {
		if x.bytes >= need*.999 {
			fit, fl = append(fit, x), append(fl, labels[i])
		}
	}
	if len(ds) == 0 {
		a.noDisks()
		return
	}
	if len(fit) == 0 {
		a.say("Put in a blank disk of at least %s first", diskSize(need))
		return
	}
	a.push(&Form{title: "Replace " + d.dev + " (" + d.serial + ")", button: "continue",
		fields: []*Field{{label: "New disk", kind: kList, opts: fl}},
		note: func(*Form) string {
			if d.failed() {
				return "The pool rebuilds onto the new disk from the ones that are left."
			}
			return "The old disk keeps working until the new one has a full copy, so protection never drops."
		},
		submit: func(f *Form) string {
			x := fit[f.get("New disk").sel]
			// The guid works even when the old disk is gone.
			plan := []Step{blank(x), cmd("zpool", "replace", p.name, d.guid, x.id)}
			a.pop()
			a.push(&Confirm{title: "Replace " + d.dev + " with " + x.dev + "?", danger: true, need: x.dev,
				text: []string{"When the copy is done, take out the disk with serial " + d.serial + "."},
				cmds: show(plan), yes: func() { a.run(plan, "Rebuilding onto "+x.dev, nil) }})
			return ""
		}})
}

// ---- Shares ----

func (a *App) readAccess(f *Form, s *ShareCfg) string {
	s.Access = map[string]int{}
	for _, p := range a.n.who() {
		if v := f.get(p).sel; v > 0 {
			s.Access[p] = v
		}
	}
	s.SMB, s.NFS = f.get("SMB").on[0], f.get("NFS").on[0]
	s.NFSNet, s.NFSWrite = strings.Join(splitList(f.get("NFS devices").text), " "), f.get("NFS access").sel == 1
	s.KeepPerms = f.get("Linux perms").on[0]
	if s.NFS {
		if s.NFSNet == "" {
			return "Say which devices may use NFS"
		}
		for _, w := range splitList(s.NFSNet) {
			if !goodNFS.MatchString(w) {
				return w + " is not an address, a network or a host name"
			}
		}
	}
	return ""
}

func (a *App) folderFields(s ShareCfg, isFolder func(*Form) bool) []*Field {
	smb := func(f *Form) bool { return isFolder(f) && f.get("SMB").on[0] }
	nfs := func(f *Form) bool { return isFolder(f) && f.get("NFS").on[0] }
	w := 0
	if s.NFSWrite {
		w = 1
	}
	fs := []*Field{
		{label: "SMB", kind: kToggle, on: []bool{s.SMB}, show: isFolder},
		{label: "NFS", kind: kToggle, on: []bool{s.NFS}, show: isFolder},
		{label: "Who can use it over SMB", kind: kInfo, show: smb},
	}
	for _, p := range a.n.who() {
		fs = append(fs, &Field{label: p, kind: kChoice, opts: []string{"no", "read", "read/write"}, sel: s.Access[p], show: smb})
	}
	if len(a.n.cfg.People) == 0 {
		fs[len(fs)-1].hint = "Add people first with p on the shares screen."
	}
	return append(fs,
		&Field{label: "Which devices can use it over NFS", kind: kInfo, show: nfs},
		&Field{label: "NFS devices", kind: kText, text: s.NFSNet, show: nfs, hint: "Addresses or networks, with spaces between them."},
		&Field{label: "NFS access", kind: kChoice, opts: []string{"read", "read/write"}, sel: w, show: nfs},
		&Field{label: "Linux perms", kind: kToggle, on: []bool{s.KeepPerms}, show: nfs, hint: "Keep real owners and modes. For containers, mostly."},
	)
}

// lan guesses the local network, which is who NFS is usually for.
func (n *NAS) lan() string {
	if i := strings.LastIndex(n.net4.Addr, "/24"); i > 0 {
		return n.net4.Addr[:strings.LastIndex(n.net4.Addr, ".")] + ".0/24"
	}
	return ""
}

// openName is what an old version of a share is called while it is open. It follows the
// rules for names, however long or odd the name of the share itself is.
func (n *NAS) openName(name string, at time.Time) string {
	end := strings.ToLower(at.Format("-Jan02-1504"))
	for i := 1; ; i++ {
		if i > 1 {
			end = strings.ToLower(at.Format("-Jan02-1504")) + "-" + strconv.Itoa(i)
		}
		base := strings.ToLower(name)
		base = strings.TrimRight(base[:min(len(base), 31-len(end))], "-")
		if !goodName.MatchString(base) {
			base = "old"
		}
		nn := base + end
		taken := n.share(nn) != nil
		for _, p := range n.pools {
			taken = taken || n.byPath(p.name+"/"+nn) != nil
		}
		if !taken {
			return nn
		}
	}
}

func (a *App) newShare() {
	n := a.n
	if len(n.pools) == 0 {
		a.say("Make a pool first")
		return
	}
	var pools []string
	for _, p := range n.pools {
		pools = append(pools, p.name)
	}
	first := ShareCfg{SMB: true, Access: map[string]int{}, NFSNet: n.lan()}
	if len(n.cfg.People) > 0 {
		first.Access[n.cfg.People[0].Name] = accWrite
	}
	folder := func(f *Form) bool { return f.get("Type").sel == 0 }
	block := func(f *Form) bool { return !folder(f) }
	fs := []*Field{
		{label: "Name", kind: kText},
		{label: "Pool", kind: kChoice, opts: pools},
		{label: "Type", kind: kChoice, opts: []string{"folder", "iSCSI disk"}},
	}
	fs = append(fs, a.folderFields(first, folder)...)
	fs = append(fs,
		&Field{label: "Size in GB", kind: kText, text: "100", show: block, hint: "Space is only used as it is written to."},
		&Field{label: "Allowed", kind: kText, show: block, hint: "The initiator name of the machine that will use it."},
	)
	a.push(&Form{title: "New share", button: "continue", fields: fs, submit: func(f *Form) string {
		s := &ShareCfg{Name: f.get("Name").text}
		s.defaults()
		n := a.n // it may have changed since the form opened
		pool := n.pool(pools[f.get("Pool").sel])
		if pool == nil {
			return pools[f.get("Pool").sel] + " is not here any more"
		}
		path := pool.name + "/" + s.Name
		if e := a.shareName(s.Name); e != "" {
			return e
		}
		if n.byPath(path) != nil {
			return path + " already exists"
		}
		c := n.cfg.clone()
		c.Shares[path] = s
		var plan []Step
		if block(f) {
			g, err := strconv.Atoi(f.get("Size in GB").text)
			if err != nil || g < 1 {
				return "Size should be a whole number of GB"
			}
			if float64(g)/1024 > pool.free() {
				return fmt.Sprintf("%s only has %s free", pool.name, size(pool.free()))
			}
			if e := allowed(f, s); e != "" {
				return e
			}
			s.Target = iqn(n.host, s.Name)
			plan = append([]Step{cmd("zfs", "create", "-s", "-V", fmt.Sprintf("%dG", g), "-o", "volblocksize=16k", path)}, targetUp(path, s)...)
			plan = append(plan, c.save())
		} else {
			if e := a.readAccess(f, s); e != "" {
				return e
			}
			if !s.SMB && !s.NFS {
				return "Turn on SMB, NFS or both"
			}
			m := strings.TrimRight(n.poolMount(pool.name), "/")
			if !strings.HasPrefix(m, "/") {
				return "ZFS does not say where the folders of " + pool.name + " are, so nothing can be shared from it"
			}
			at := m + "/" + s.Name
			plan = []Step{cmd("zfs", "create", path), cmd("chown", owner+":"+owner, at), cmd("chmod", "0775", at)}
			if m != "/"+pool.name {
				c.mounts = map[string]string{path: m + "/" + s.Name}
				for k, v := range n.cfg.mounts {
					c.mounts[k] = v
				}
			}
			plan = append(plan, publish(c)...)
		}
		a.pop()
		a.push(&Confirm{title: "Create " + s.Name + "?", text: []string{"Snapshots are on by default: " + defaultsText + "."}, cmds: show(plan),
			yes: func() {
				a.run(plan, s.Name+" is live", func() {
					for i, x := range a.n.shares {
						if x.path == path {
							a.cur[pShares] = i
						}
					}
				})
			}})
		return ""
	}})
}

// poolMount is where a pool's top folder sits. Pools Platter makes use /name.
func (n *NAS) poolMount(pool string) string {
	out, err := read("zfs", "get", "-H", "-o", "value", "mountpoint", pool)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (a *App) shareName(name string) string {
	if !goodName.MatchString(name) {
		return nameHelp
	}
	for _, bad := range []string{"global", "homes", "printers", "print"} {
		if name == bad {
			return "Samba keeps that name for itself"
		}
	}
	if a.n.share(name) != nil {
		return "There is already a share called " + name
	}
	return ""
}

func allowed(f *Form, s *ShareCfg) string {
	l := splitList(strings.ToLower(f.get("Allowed").text))
	if len(l) == 0 {
		return "Say which machine may use it"
	}
	for _, i := range l {
		if !goodIQN.MatchString(i) {
			return "An initiator name looks like iqn.1993-08.org.debian:01:abc123"
		}
	}
	s.Initiator = strings.Join(l, " ")
	return ""
}

func (a *App) editShare(s *Share) {
	n := a.n
	if s.missing {
		a.say("%s is not here, so there is nothing to edit", s.name)
		return
	}
	if who := n.cfg.homeOf(s.path); who != "" {
		if n.cfg.person(who) {
			a.push(a.homeForm(who))
		} else {
			a.say("%s is gone. Add them again to give it back, or press d to delete it", who)
		}
		return
	}
	if !safePath.MatchString(s.path) || strings.Contains(s.path, "..") {
		a.say("Platter cannot share a folder with that name")
		return
	}
	if !s.block && (!s.mounted || !strings.HasPrefix(s.mount, "/") || systemDir(s.mount) || !safePath.MatchString(s.mount[1:])) {
		if s.mounted {
			a.say("Platter cannot share a folder at %s", s.mount)
		} else {
			a.say("%s is not mounted, so there is nothing to share", s.name)
		}
		return
	}
	o := s.c()
	if o.Access == nil {
		o.Access = map[string]int{}
	}
	// Folders that came in with a pool can have names Platter would not pick.
	fresh := ""
	if s.cfg == nil {
		o.defaults()
		fresh = "Snapshots of it start now: " + defaultsText + "."
		o.Name = strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(s.name), "-"), "-")
		if !goodName.MatchString(o.Name) {
			o.Name = "share-" + o.Name
		}
		if x := n.share(o.Name); x != nil && x != s {
			o.Name = s.pool + "-" + o.Name
		}
	}
	if s.block {
		a.push(&Form{title: "Edit " + s.name, button: "continue", fields: []*Field{
			{label: "Size in GB", kind: kText, text: fmt.Sprintf("%.6g", s.sizeG)},
			{label: "Allowed", kind: kText, text: o.Initiator, hint: "Initiator names, with spaces between them."},
		}, note: func(*Form) string {
			return "It can grow but not shrink. Grow the filesystem inside the VM afterwards."
		}, submit: func(f *Form) string {
			g, err := strconv.ParseFloat(f.get("Size in GB").text, 64)
			if err != nil || g < s.sizeG*.99999 {
				return fmt.Sprintf("Size has to be a number, %.6g or more", s.sizeG)
			}
			if p := n.pool(s.pool); p != nil && (g-s.sizeG)/1024 > p.free() {
				return fmt.Sprintf("%s only has %s free", p.name, size(p.free()))
			}
			was := o
			if e := allowed(f, &o); e != "" {
				return e
			}
			var plan []Step
			if g > s.sizeG*1.00001 {
				if g != float64(int(g)) {
					return "Use a whole number of GB"
				}
				plan = append(plan, cmd("zfs", "set", fmt.Sprintf("volsize=%dG", int(g)), s.path))
			}
			if o.Target == "" {
				o.Target = iqn(n.host, o.Name)
				plan = append(plan, targetUp(s.path, &o)...)
			} else if !s.live {
				plan = append(plan, targetUp(s.path, &o)...)
			} else {
				plan = append(plan, targetAllow(&was, o.Initiator)...)
			}
			c := n.cfg.clone()
			c.Shares[s.path] = &o
			a.pop()
			a.confirmSave(o.Name, append(plan, c.save()), fresh)
			return ""
		}})
		return
	}
	if o.NFSNet == "" {
		o.NFSNet = n.lan()
	}
	a.push(&Form{title: s.name + ": who can use this?", button: "continue", fields: a.folderFields(o, func(*Form) bool { return true }), submit: func(f *Form) string {
		if e := a.readAccess(f, &o); e != "" {
			return e
		}
		c := n.cfg.clone()
		c.Shares[s.path] = &o
		var plan []Step
		text := ""
		if (o.SMB || o.NFS) && !o.KeepPerms && !ownedByUs(s.mount) {
			plan = append(plan, takeOver(s.path, s.mount)...)
			text = "The files in here belong to other accounts, so they are handed to Platter first. That forgets who owned them. To keep the owners, use NFS with Linux perms on."
		}
		plan = append(plan, publish(c)...)
		if s.c().SMB {
			plan = append(plan, try("smbcontrol", "smbd", "close-share", o.Name)) // so lost access takes effect now
		}
		a.pop()
		a.confirmSave(o.Name, plan, text, fresh)
		return ""
	}})
}

// takeOver hands everything in a folder to Platter.
func takeOver(ds, mount string) (plan []Step) {
	// Folders from TrueNAS can have Windows style permissions that refuse chmod.
	if out, err := read("zfs", "list", "-H", "-r", "-t", "filesystem", "-o", "name,aclmode", ds); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			if f := strings.Split(l, "\t"); len(f) == 2 && f[1] != "discard" {
				plan = append(plan, cmd("zfs", "set", "aclmode=discard", f[0]))
			}
		}
	}
	return append(plan, slow("chown", "-R", owner+":"+owner, mount), slow("chmod", "-R", "u+rwX", mount))
}

func ownedByUs(path string) bool {
	uid, _ := ownerIDs()
	return ownerOf(path) == uid
}

func (a *App) confirmSave(name string, plan []Step, text ...string) {
	c := &Confirm{title: "Save " + name + "?", cmds: show(plan), yes: func() { a.run(plan, name+" saved", nil) }}
	for _, t := range text {
		if t != "" {
			c.text = append(c.text, t)
		}
	}
	a.push(c)
}

// unshare stops sharing a set of folders and disks and forgets their settings.
func unshare(c *Config, on []*Share) (plan []Step) {
	files := false
	for _, s := range on {
		if s.live {
			plan = append(plan, targetDown(s.cfg)...)
		}
		files = files || s.c().SMB || s.c().NFS
		delete(c.Shares, s.path)
	}
	if !files {
		return append(plan, c.save())
	}
	plan = append(plan, publish(c)...)
	for _, s := range on {
		if s.c().SMB && c.any(hasSMB) {
			plan = append(plan, try("smbcontrol", "smbd", "close-share", s.c().Name))
		}
	}
	return
}

func (a *App) deleteShare(s *Share) {
	n := a.n
	c := n.cfg.clone()
	if s.missing {
		plan := unshare(c, []*Share{s})
		a.push(&Confirm{title: "Forget the settings for " + s.name + "?", text: []string{"No data is touched."}, cmds: show(plan),
			yes: func() { a.run(plan, "Forgotten", nil) }})
		return
	}
	for _, o := range n.shares {
		if strings.HasPrefix(o.origin, s.path+"@") {
			a.say("Delete %s first, it was opened from a snapshot of this", o.name)
			return
		}
	}
	a.ifUsed(s, "What will deleting "+s.name+" break?", "Everyone below is cut off straight away.", func() {
		plan := append(unshare(c, []*Share{s}), cmd("zfs", "destroy", "-r", "-f", s.path))
		stop := " To stop sharing it but keep the files, edit it and turn SMB and NFS off."
		if s.block {
			stop = ""
		}
		if c := n.nested[s.path]; c > 0 {
			stop = " It has " + count(c, "more ZFS folder", "more ZFS folders") + " inside, with snapshots of their own. They go too." + stop
		}
		a.push(&Confirm{title: "Delete " + s.name + " and everything in it?", danger: true, need: s.name,
			text: []string{fmt.Sprintf("Removes %s of data and %s. There is no undo.", size(s.used), count(len(n.snaps[s.path]), "snapshot", "snapshots")) + stop},
			cmds: show(plan), yes: func() { a.run(plan, s.name+" is gone", nil) }})
	})
}

func (a *App) password(p string) {
	a.push(&Form{title: "New password for " + p, fields: []*Field{{label: "Password", kind: kText, secret: true}}, submit: func(f *Form) string {
		pass := f.get("Password").text
		if !plainText.MatchString(pass) {
			return "Type a password"
		}
		a.pop()
		a.run([]Step{setPassword(p, pass)}, "Password changed for "+p, nil)
		return ""
	}})
}

// ---- Settings ----

func (a *App) deliveryForm() *Form {
	d := a.n.cfg.Deliver
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	dis := func(f *Form) bool { return f.get("Discord").on[0] }
	nt := func(f *Form) bool { return f.get("ntfy").on[0] }
	what := []string{"problems only", "everything"}
	return &Form{title: "Where alerts go", button: "save and send a test",
		fields: []*Field{
			{label: "Discord", kind: kToggle, on: []bool{d.Discord}},
			{label: "Webhook", kind: kText, text: d.Webhook, show: dis},
			{label: "Discord gets", kind: kChoice, opts: what, sel: b(d.DiscordAll), show: dis},
			{label: "ntfy", kind: kToggle, on: []bool{d.Ntfy}},
			{label: "Server", kind: kText, text: d.URL, show: nt, hint: "Such as http://10.0.0.5:8090"},
			{label: "Topic", kind: kText, text: d.Topic, show: nt},
			{label: "ntfy gets", kind: kChoice, opts: what, sel: b(d.NtfyAll), show: nt},
		},
		note: func(f *Form) string {
			if nt(f) {
				return "Run ntfy on another machine. If it lives on this one, it cannot tell you that this one is down."
			}
			return "Alerts always show here as well."
		},
		submit: func(f *Form) string {
			v := Delivery{dis(f), strings.TrimSpace(f.get("Webhook").text), f.get("Discord gets").sel == 1, nt(f), strings.TrimSpace(f.get("Server").text), strings.TrimSpace(f.get("Topic").text), f.get("ntfy gets").sel == 1}
			if v.Discord && !strings.HasPrefix(v.Webhook, "https://") {
				return "Discord needs a webhook address, starting with https://"
			}
			if v.Ntfy && (!strings.HasPrefix(v.URL, "http") || v.Topic == "") {
				return "ntfy needs a server, starting with http, and a topic"
			}
			c := a.n.cfg.clone()
			c.Deliver = v
			host := a.n.host
			plan := []Step{c.save()}
			msg := "Saved. Alerts only show here."
			for to, on := range map[string]bool{"discord": v.Discord, "ntfy": v.Ntfy} {
				if on {
					msg = "Saved, and a test is on its way"
					plan = append(plan, do("send a test to "+to, func() error {
						return send(to, v, host, &Alert{Sev: "info", Text: "Test from Platter", Detail: "Alerts will arrive here."})
					}))
				}
			}
			a.pop()
			a.run(plan, msg, nil)
			return ""
		}}
}

func (a *App) rename() *Form {
	n := a.n
	return &Form{title: "This server's name", button: "continue", fields: []*Field{{label: "Name", kind: kText, text: n.host}}, submit: func(f *Form) string {
		name := f.get("Name").text
		if !goodHost.MatchString(name) {
			return nameHelp
		}
		a.pop()
		if name == n.host {
			a.say("Nothing changed")
			return ""
		}
		plan := renamePlan(n.host, name)
		a.push(&Confirm{title: "Call this server " + name + "?", text: []string{"SMB addresses change with it. iSCSI targets keep the name they were made with."}, cmds: show(plan),
			yes: func() { a.run(plan, "This server is now "+name, nil) }})
		return ""
	}}
}

func (a *App) system() *Menu {
	return &Menu{title: "This server", items: []item{
		{"Name", a.n.host, func() { a.push(a.rename()) }},
		{"Network", a.netText(), a.network},
		{"Updates", a.updatesText(), a.updatesMenu},
		{"SSH", "passwords and keys", a.sshMenu},
		{"Restart", "", func() { a.power(false) }},
		{"Shut down", "", func() { a.power(true) }},
	}}
}

func (a *App) menu() *Menu {
	return &Menu{title: appName + " " + version, items: []item{
		{"Theme", a.t.name, func() {
			var it []item
			for i := range themes {
				it = append(it, item{themes[i].name, "", func() {
					a.t = &themes[i]
					c := a.n.cfg.clone()
					c.Theme = themes[i].name
					a.run([]Step{c.save()}, "", nil)
				}})
			}
			a.push(&Menu{title: "Theme", items: it})
		}},
		{"People", "who can log in to shares", a.peopleMenu},
		{"Alerts", "going to " + a.deliveryText(), func() { a.push(a.deliveryForm()) }},
		{"Dashboards", a.apiText(), a.apiMenu},
		{"This server", "name, network, updates, SSH, restart", func() { a.push(a.system()) }},
		{"What Platter has run", "every change it made, newest last", a.showLog},
		{"Quit to shell", "", a.leave},
	}}
}

func (a *App) showLog() {
	l := strings.Split(strings.TrimSpace(readRaw(logPath)), "\n")
	if len(l) > 500 {
		l = l[len(l)-500:]
	}
	a.push(&Viewer{title: logPath, lines: l, off: 1 << 20})
}

func (a *App) help() *Viewer {
	return &Viewer{title: appName + " " + version + " keys", lines: strings.Split(`== Dashboard
1 to 6        show or hide a panel
tab, arrows   move between panels
enter         open the panel full screen
esc           menu: theme, people, alerts, dashboards, server, log

== Inside a panel
1 to 6        jump straight to another one
up, down      pick a row
esc           back to the dashboard
The other keys are on the bottom edge of the box.

== Anywhere
w             show the config or commands behind this screen
q             quit

The mouse works too: click a panel, a row or a key hint.
Every change shows what will run, and waits for you to say yes.`, "\n")}
}
