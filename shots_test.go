//go:build shots

package main

// Draws the pictures in the README from the real screens and an invented server.
// Every name, address and reading below is made up.
//
//	OUT=/some/folder go test -tags shots -run TestShots .

import (
	"fmt"
	"html"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func demo() *NAS {
	now := time.Now()
	n := &NAS{host: "shelf", on: map[string]bool{"smb": true, "nfs": true, "iscsi": true}, snaps: map[string][]Snap{}, iface: "eth0",
		net4: Net{Addr: "192.0.2.10/24", GW: "192.0.2.1", DNS: "192.0.2.1"}, up: 41*24*time.Hour + 3*time.Hour,
		cfg: &Config{People: []Person{{"alex", true}, {"sam", true}}, Pools: []string{"fast", "tank"}, Shares: map[string]*ShareCfg{}, Deliver: Delivery{Discord: true, Ntfy: true}}}
	rng := rand.New(rand.NewSource(4))
	disk := func(dev, model string, tb, temp, lat float64, ssd bool) *Disk {
		h := &Health{Smart: true, Temp: temp, Lat: lat, TestPct: -1, Hours: 14000 + rng.Intn(6000), LastTest: "long: completed without error"}
		for i := 0; i < 60; i++ {
			h.Days = append(h.Days, Sample{At: now.Add(time.Duration(i-60) * 12 * time.Hour), Temp: temp + 2.5*math.Sin(float64(i)/4) + rng.Float64()*1.5, Lat: lat * (.9 + rng.Float64()*.3)})
		}
		d := &Disk{dev: dev, model: model, serial: fmt.Sprintf("DEMO%04d", len(n.disks)+1), bytes: tb * 1e12, tb: tb, ssd: ssd, h: h, tran: "sata"}
		d.id = "/dev/disk/by-id/ata-DEMO_" + d.serial
		d.path, d.zpath = "/dev/"+dev, d.id+"-part1"
		n.disks = append(n.disks, d)
		return d
	}
	a, b := disk("sda", "Demo SSD", 1, 38, .3, true), disk("sdb", "Demo SSD", 1, 39, .3, true)
	var t []*Disk
	for i, dev := range []string{"sdc", "sdd", "sde", "sdf"} {
		t = append(t, disk(dev, "Demo HDD", 8, []float64{34, 36, 41, 35}[i], 7+float64(i)/3, false))
	}
	disk("sdg", "Demo HDD", 8, 31, 6.8, false)
	w := t[2].h
	w.Realloc = 6
	for i := range w.Days {
		if i > 52 {
			w.Days[i].Realloc = 4
		}
		if i > 57 {
			w.Days[i].Realloc = 6
		}
	}
	pool := func(name, vd, kind string, size, used float64, ds []*Disk) {
		for _, d := range ds {
			d.pool, d.vdev, d.zstate = name, vd, "ONLINE"
		}
		n.pools = append(n.pools, &Pool{name: name, state: "ONLINE", size: size, used: used, lastScrub: now.Add(-9 * 24 * time.Hour),
			vdevs: []*Vdev{{name: vd, kind: kind, state: "ONLINE", class: "normal", disks: ds}}})
	}
	pool("fast", "mirror-0", "mirror", .9, .41, []*Disk{a, b})
	pool("tank", "raidz1-0", "raidz", 21.1, 13.4, t)
	share := func(path string, used float64, c ShareCfg, cl ...Client) {
		p := strings.Split(path, "/")
		c.Name, c.Hourly, c.Daily, c.Weekly, c.Monthly = p[1], 24, 14, 8, 6
		s := &Share{name: p[1], path: path, pool: p[0], cfg: &c, used: used, clients: cl, mount: "/" + path, mounted: true, live: c.Target != "", block: c.Target != ""}
		if s.block {
			s.sizeG = 200
		}
		n.cfg.Shares[path] = &c
		n.shares = append(n.shares, s)
		add := func(kind string, k int, every time.Duration) {
			for i := 0; i < k; i++ {
				at := now.Truncate(time.Hour).Add(-time.Duration(i) * every)
				n.snaps[path] = append(n.snaps[path], Snap{snapName(kind, at), kind, at, rng.Float64() * .004})
			}
		}
		add("hourly", 24, time.Hour)
		add("daily", 14, 24*time.Hour)
		add("weekly", 6, 7*24*time.Hour)
		l := n.snaps[path]
		sort.SliceStable(l, func(i, j int) bool { return l[i].at.After(l[j].at) })
	}
	rw := map[string]int{"alex": accWrite, "sam": accRead}
	share("fast/vm-disk", .11, ShareCfg{Target: "iqn.2026-12.lan.shelf:vm-disk", Initiator: "iqn.1993-08.org.debian:01:demo"}, Client{"hypervisor", "192.0.2.20", "iSCSI", "disk attached", true})
	share("tank/backups", 3.1, ShareCfg{SMB: true, Access: map[string]int{"alex": accWrite}}, Client{"laptop", "192.0.2.31", "SMB", "as alex, 2 files open here", true})
	share("tank/media", 8.7, ShareCfg{SMB: true, NFS: true, NFSNet: "192.0.2.0/24", Access: rw},
		Client{"tv", "192.0.2.42", "SMB", "as sam, 1 file open here", true}, Client{"player", "192.0.2.43", "NFS", "connected, may be using this", false})
	share("tank/photos", 1.6, ShareCfg{SMB: true, Access: rw})
	n.alerts = []*Alert{
		{At: now.Add(-3 * time.Hour), Sev: "warn", Text: "sde is wearing out", Detail: "It swapped out 6 bad sectors this week. Your files are fine. Plan to replace it.", Disk: "sde"},
		{At: now.Add(-9 * 24 * time.Hour), Sev: "info", Text: "tank: scrub clean", Acked: true},
		{At: now.Add(-9*24*time.Hour - time.Hour), Sev: "info", Text: "fast: scrub clean", Acked: true},
	}
	return n
}

// flow is a made-up afternoon of reads and writes.
func flow(l *Live, i int) {
	f := float64(i)
	bump := func(c, w, h float64) float64 { return h * math.Exp(-math.Pow(math.Mod(f, 150)-c, 2)/w) }
	rd := 60 + 35*math.Sin(f/9) + 18*math.Sin(f/2.3) + bump(40, 90, 330) + bump(105, 260, 240)
	wr := 35 + 18*math.Sin(f/7+1) + 9*math.Sin(f/1.7) + bump(70, 160, 260) + bump(125, 60, 170)
	l.rd, l.wr = append(l.rd, max(2, rd)), append(l.wr, max(2, wr))
	l.net = append(l.net, (max(2, rd)+max(2, wr))*8/1000)
	l.cpu, l.mem = 9+4*math.Sin(f/4), 46
	for k, d := range []string{"sda", "sdb", "sdc", "sdd", "sde", "sdf"} {
		l.busy[d] = clamp((rd+wr)/900+.12*math.Sin(f/3+float64(k)), .03, .97)
	}
}

func page(c *Canvas) string {
	var b strings.Builder
	css := func(v Color) string { return fmt.Sprintf("#%06x", uint32(v)) }
	b.WriteString(`<div class=s>`)
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; {
			k, e := c.cells[y*c.w+x], x
			for e < c.w && c.cells[y*c.w+e].bg == k.bg {
				e++
			}
			fmt.Fprintf(&b, `<u style="left:%dpx;top:%dpx;width:%dpx;background:%s"></u>`, x*9, y*18, (e-x)*9, css(k.bg))
			x = e
		}
		for x := 0; x < c.w; x++ {
			if k := c.cells[y*c.w+x]; k.r != ' ' {
				w := ""
				if k.bold {
					w = ";font-weight:bold"
				}
				fmt.Fprintf(&b, `<i style="left:%dpx;top:%dpx;color:%s%s">%s</i>`, x*9, y*18, css(k.fg), w, html.EscapeString(string(k.r)))
			}
		}
	}
	return b.String() + "</div>\n"
}

func TestShots(t *testing.T) {
	out := os.Getenv("OUT")
	if out == "" {
		t.Fatal("set OUT")
	}
	const w, h = 128, 32
	style := fmt.Sprintf(`<meta charset=utf8><style>body{margin:0}.s{position:relative;width:%dpx;height:%dpx;overflow:hidden}u,i{position:absolute;height:18px}i{width:9px;font:normal 15px/18px "DejaVu Sans Mono";white-space:pre;transform:scaleY(1.04)}</style>`, w*9, h*18)
	runPlan = func([]Step) error { return nil }
	tick := 0
	mk := func() *App {
		a := newApp(demo())
		a.w, a.h = w, h
		a.live = &Live{busy: map[string]float64{}}
		for tick = 0; tick < 262; tick++ {
			flow(a.live, tick)
		}
		return a
	}
	save := func(name string, s ...string) {
		if err := os.WriteFile(out+"/"+name+".html", []byte(style+strings.Join(s, "")), 0644); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(a *App, ks ...string) *App {
		for _, k := range ks {
			txt := ""
			if len(k) == 1 {
				txt = k
			}
			a.press(k, txt)
		}
		return a
	}
	open := func(p, row int) *App {
		a := mk()
		a.focus, a.full, a.cur[p] = p, true, row
		return a
	}
	save("dashboard", page(mk().render()))
	save("disk", page(keys(open(pDisks, 4), "h", "h").render()))
	save("impact", page(keys(open(pPool, 1), "x").render()))
	save("snapshots", page(keys(open(pSnaps, 2), "enter", "down", "down").render()))
	save("share", page(keys(open(pShares, 2)).render()))
	for i := range themes {
		a := mk()
		a.t = &themes[i]
		save("theme"+fmt.Sprint(i), page(a.render()))
	}

	// The tour: a moving dashboard, then what happens before a pool is destroyed.
	var f []string
	a := mk()
	for i := 0; i < 24; i++ {
		flow(a.live, tick+i)
		f = append(f, page(a.render()))
	}
	hold := func() { f = append(f, page(a.render())) }
	keys(a, "4")
	a.focus, a.full, a.cur[pShares] = pShares, true, 2
	a.shown[pShares] = true
	hold()
	a.over, a.focus, a.cur[pSnaps], a.inner = nil, pSnaps, 2, -1
	keys(a, "enter", "down", "down")
	hold()
	a.over, a.inner, a.focus, a.cur[pDisks] = nil, -1, pDisks, 4
	hold()
	a.focus, a.cur[pPool] = pPool, 1
	hold()
	keys(a, "x")
	hold()
	keys(a, "enter")
	hold()
	save("tour", f...)
}
