package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// fake is a server that only exists in these tests.
func fake() *NAS {
	n := &NAS{host: "test", on: map[string]bool{"smb": true}, snaps: map[string][]Snap{}, net4: Net{Addr: "10.0.0.2/24", GW: "10.0.0.1", DNS: "10.0.0.1"}, iface: "eth0",
		cfg: &Config{People: []Person{{"nic", true}, {"kid", true}}, Pools: []string{"tank", "fast"}, Shares: map[string]*ShareCfg{
			"tank/media": {Name: "media", SMB: true, NFS: true, NFSNet: "10.0.0.0/24", Access: map[string]int{"nic": 2, "kid": 1}, Hourly: 24, Daily: 7},
			"fast/vm":    {Name: "vm", Target: "iqn.2026-12.lan.test:vm", Initiator: "iqn.1993-08.org.debian:01:pve"},
			"gone/old":   {Name: "old", SMB: true}}}}
	h := &Health{Smart: true, Temp: 35, Lat: 7, TestPct: -1, Hours: 9000, LastTest: "short: completed without error"}
	for i := 0; i < 40; i++ {
		h.Days = append(h.Days, Sample{time.Now().Add(time.Duration(i-40) * 12 * time.Hour), 34, 7, 0})
	}
	for i := 0; i < 8; i++ {
		d := &Disk{dev: "sd" + string(rune('a'+i)), serial: fmt.Sprint("S", i), model: "TEST", bytes: 4e12, tb: 4, h: h, guid: fmt.Sprint(i)}
		d.path, d.id, d.zpath = "/dev/"+d.dev, "/dev/disk/by-id/ata-TEST_"+d.serial, "/dev/disk/by-id/ata-TEST_"+d.serial+"-part1"
		n.disks = append(n.disks, d)
	}
	pool := func(name, vd, kind string, ds ...*Disk) {
		v := &Vdev{name: vd, kind: kind, state: "ONLINE", class: "normal", disks: ds}
		for _, d := range ds {
			d.pool, d.vdev, d.zstate = name, vd, "ONLINE"
		}
		n.pools = append(n.pools, &Pool{name: name, state: "ONLINE", size: 7, used: 2, vdevs: []*Vdev{v}, lastScrub: time.Now()})
	}
	pool("fast", "mirror-0", "mirror", n.disks[0], n.disks[1])
	pool("tank", "raidz1-0", "raidz", n.disks[2], n.disks[3], n.disks[4])
	n.disks[4].zstate, n.pools[1].state = "FAULTED", "DEGRADED"
	n.disks[6].holds = "ext4"
	n.disks[7].system, n.disks[7].holds = true, "mounted on /"
	n.shares = []*Share{
		{name: "vm", path: "fast/vm", pool: "fast", block: true, cfg: n.cfg.Shares["fast/vm"], sizeG: 100, used: .1, live: true, clients: []Client{{"pve", "10.0.0.3", "iSCSI", "disk attached", true}}},
		{name: "old", path: "gone/old", pool: "gone", cfg: n.cfg.Shares["gone/old"], missing: true},
		{name: "media", path: "tank/media", pool: "tank", cfg: n.cfg.Shares["tank/media"], used: 1, mount: "/tank/media", mounted: true},
		{name: "plain", path: "tank/plain", pool: "tank", mount: "/tank/plain", mounted: true},
	}
	for i := 0; i < 12; i++ {
		at := time.Now().Add(-time.Duration(i) * time.Hour)
		n.snaps["tank/media"] = append(n.snaps["tank/media"], Snap{snapName("hourly", at), "hourly", at, .001})
	}
	n.alerts = []*Alert{{At: time.Now(), Sev: "bad", Text: "tank is degraded", Detail: "x", Disk: "sde"}, {At: time.Now(), Sev: "info", Text: "ok", Acked: true}}
	return n
}

// Samba often knows only the address of a machine. It is shown once then.
func TestNamelessClient(t *testing.T) {
	n := fake()
	m := n.share("media")
	draw := func(cs ...Client) string {
		m.clients = cs
		a := newApp(n)
		a.w, a.h = 130, 44
		a.focus, a.full = pShares, true
		for i, s := range n.shares {
			if s == m {
				a.cur[pShares] = i
			}
		}
		c := a.render()
		var b strings.Builder
		for _, x := range c.cells {
			b.WriteRune(x.r)
		}
		return b.String()
	}
	bare := Client{"10.0.0.9", "10.0.0.9", "SMB", "as nic", true}
	if s := draw(bare); strings.Count(s, "10.0.0.9") != 1 {
		t.Fatalf("shown %d times", strings.Count(s, "10.0.0.9"))
	}
	if s := draw(bare, Client{"desk", "10.0.0.8", "NFS", "x", false}); strings.Count(s, "10.0.0.9") != 1 || !strings.Contains(s, "10.0.0.8") {
		t.Fatal("mixed list is wrong")
	}
}

// Hammers the app with random keys, clicks and sizes, looking for panics.
// Nothing it decides to do is carried out.
func TestMonkey(t *testing.T) {
	keys := []string{"1", "2", "3", "4", "5", "6", "tab", "shift+tab", "up", "down", "left", "right", "enter", "enter", "esc", "space",
		"backspace", "a", "c", "d", "e", "o", "e", "h", "l", "n", "p", "r", "s", "t", "w", "?", "x", "x"}
	plans := 0
	for seed := int64(0); seed < 40; seed++ {
		rng := rand.New(rand.NewSource(seed))
		a := newApp(fake())
		for i := 0; i < 2500; i++ {
			if rng.Intn(40) == 0 {
				a.w, a.h = 1+rng.Intn(200), 1+rng.Intn(70)
			}
			if len(a.over) > 0 {
				if c, ok := a.over[len(a.over)-1].(*Confirm); ok && rng.Intn(3) == 0 {
					c.typed = c.need
				}
				if f, ok := a.over[len(a.over)-1].(*Form); ok && rng.Intn(6) == 0 && f.get("Name").kind == kText {
					f.get("Name").text = string(rune('a'+rng.Intn(26))) + "x"
				}
			}
			if rng.Intn(5) == 0 {
				a.click(rng.Intn(a.w), rng.Intn(a.h))
			} else {
				k := keys[rng.Intn(len(keys))]
				txt := ""
				if len(k) == 1 {
					txt = k
				}
				a.press(k, txt)
			}
			if len(a.cmds) > 0 { // pretend it ran, one way or the other
				plans++
				a.cmds = nil
				m := doneMsg{n: fake(), ok: "done"}
				if rng.Intn(4) == 0 {
					m.err = &stepError{step: cmd("x"), err: fmt.Errorf("no"), left: []Step{cmd("y")}}
				}
				if rng.Intn(5) == 0 {
					m.n = &NAS{cfg: &Config{Shares: map[string]*ShareCfg{}}, snaps: map[string][]Snap{}, on: map[string]bool{}}
				}
				a.finish(m)
			}
			a.render()
			if len(a.over) > 5 {
				t.Fatalf("windows piling up: %d", len(a.over))
			}
		}
	}
	if plans < 100 {
		t.Fatalf("only %d changes tried", plans)
	}
}

func TestUpdates(t *testing.T) {
	l, held := parseUpdates(`Reading package lists...
The following packages have been kept back:
  foo bar
The following packages will be upgraded:
  samba
Inst samba [2:4.22.3+dfsg-4] (2:4.22.8+dfsg-0+deb13u1 Debian-Security:13/stable-security [amd64]) []
Inst linux-image-6.12.130+deb13-amd64 (6.12.130-1 Debian:13.4/stable [amd64])
Conf samba (2:4.22.8+dfsg-0+deb13u1 Debian-Security:13/stable-security [amd64])
`)
	if held != 2 || len(l) != 2 || !l[0].Security || l[0].Was != "2:4.22.3+dfsg-4" || l[1].Security || l[1].Was != "" || l[1].Now != "6.12.130-1" {
		t.Fatalf("%d %+v", held, l)
	}
	if !verLess("6.12.99+deb13-amd64", "6.12.118+deb13-amd64") || verLess("6.12.118", "6.12.118") || verLess("6.13.1", "6.12.9") {
		t.Fatal("versions")
	}
	texts := func(was, now UpdateFile, auto bool) (s string) {
		for _, a := range updateAlerts(was, now, auto) {
			s += a.Sev + ":" + a.Text + ";"
		}
		return
	}
	none, both := UpdateFile{}, UpdateFile{List: l}
	for _, x := range []struct {
		was, now UpdateFile
		auto     bool
		want     string
	}{
		{none, both, false, "warn:1 new security update;"},
		{none, both, true, "info:2 updates are waiting;"},
		{both, both, false, ""},
		{UpdateFile{List: l[1:]}, both, false, "warn:1 new security update;"},
		{both, UpdateFile{Restart: "kernel"}, false, "info:A restart finishes the updates;"},
		{both, UpdateFile{Restart: "kernel", NoZFS: "6.12.130"}, false, "bad:Do not restart yet: the new kernel has no ZFS;"},
	} {
		if got := texts(x.was, x.now, x.auto); got != x.want {
			t.Errorf("got %q, want %q", got, x.want)
		}
	}
}

func TestWaysIn(t *testing.T) {
	good, unused, forced := SSHKey{used: true}, SSHKey{}, SSHKey{used: true, limited: true}
	for i, x := range []struct {
		s    SSH
		want int
	}{
		{SSH{password: true, pubkey: true, root: "key", logins: []*Login{{name: "a", uid: 1000, password: true}}}, 1},
		{SSH{pubkey: true, root: "key", logins: []*Login{{name: "a", uid: 1000, password: true}}}, 0},
		{SSH{pubkey: true, root: "no", logins: []*Login{{name: "a", uid: 1000, keys: []SSHKey{unused, forced}}}}, 0},
		{SSH{pubkey: true, root: "no", logins: []*Login{{name: "a", uid: 1000, keys: []SSHKey{unused, good}}}}, 1},
		{SSH{pubkey: true, root: "no", logins: []*Login{{name: "root", keys: []SSHKey{good}}}}, 0},
		{SSH{pubkey: true, root: "key", logins: []*Login{{name: "root", keys: []SSHKey{good}}}}, 1},
		{SSH{password: true, root: "key", logins: []*Login{{name: "root", password: true, keys: []SSHKey{good}}}}, 0},
		{SSH{password: true, root: "yes", logins: []*Login{{name: "root", password: true}, {name: "b", uid: 1001}}}, 1},
	} {
		if got := x.s.waysIn(); len(got) != x.want {
			t.Errorf("%d: %v", i, got)
		}
	}
}

func TestSnapshotRules(t *testing.T) {
	c := &ShareCfg{Hourly: 2, Daily: 1}
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	if d := strings.Join(due(c, nil, now), " "); d != "hourly daily" {
		t.Fatal(d)
	}
	var l []Snap
	for i := 0; i < 5; i++ {
		at := now.Add(-time.Duration(i) * time.Hour)
		l = append(l, Snap{name: snapName("hourly", at), kind: "hourly", at: at})
	}
	old := now.Add(-400 * 24 * time.Hour)
	l = append(l, Snap{name: snapName("manual", old), kind: "manual", at: old}, Snap{name: "before-upgrade", kind: "other", at: old},
		Snap{name: snapName("weekly", old), kind: "weekly", at: old})
	if x := extra(c, l); len(x) != 3 || x[0] != l[2].name {
		t.Fatalf("would delete %v", x)
	}
	if x := extra(&ShareCfg{}, l); x != nil {
		t.Fatalf("turning snapshots off must not delete any: %v", x)
	}
}

func TestSmart(t *testing.T) {
	h := &Health{Days: []Sample{{At: time.Now().Add(-48 * time.Hour), Realloc: 2}}}
	h.readSmart([]byte(`{"smart_status":{"passed":true},"temperature":{"current":41},"power_on_time":{"hours":100},"ata_smart_attributes":{"table":[{"id":5,"raw":{"value":4}},{"id":197,"raw":{"value":1}}]},
	"ata_smart_data":{"self_test":{"status":{"value":249,"string":"in progress","remaining_percent":90}}},"ata_smart_self_test_log":{"standard":{"table":[{"type":{"string":"Short offline"},"status":{"string":"Completed: read failure","passed":false},"lifetime_hours":50}]}}}`))
	if !h.Smart || h.Realloc != 4 || h.Pending != 1 || h.reallocWeek() != 2 || !h.TestBad || h.TestPct < .09 || h.TestPct > .11 || !h.trouble() {
		t.Fatalf("%+v", h)
	}
}

func TestSambaAccess(t *testing.T) {
	s := smbConf(fake().cfg)
	for _, want := range []string{"valid users = nic kid", "write list = nic", "read only = yes", "force user = platter", "path = /tank/media"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
}

func TestNames(t *testing.T) {
	for _, bad := range []string{"iqn.1993-08.org.debian:01:x; rm", "", "pve1"} {
		if goodIQN.MatchString(bad) {
			t.Error(bad)
		}
	}
	for _, bad := range []string{"10.0.0.1(rw)", "a b", "-x"} {
		if goodNFS.MatchString(bad) {
			t.Error(bad)
		}
	}
	for _, v := range []Net{{Addr: "192.168.1.10", GW: "192.168.1.1", DNS: "1.1.1.1"}, {Addr: "192.168.1.10/24", GW: "10.0.0.1", DNS: "1.1.1.1"}, {Addr: "192.168.1.10/24", GW: "192.168.1.10", DNS: "1.1.1.1"}, {Addr: "192.168.1.10/24", GW: "192.168.1.1", DNS: "x"}} {
		if checkNet(v, true) == "" {
			t.Errorf("accepted %+v", v)
		}
	}
}

func TestImportList(t *testing.T) {
	l := importable("   pool: tank\n     id: 123\n  state: ONLINE\nstatus: The pool was last accessed by another system.\n action: x\n config:\n\n\ttank ONLINE\n\n   pool: b\n     id: 9\n  state: DEGRADED\n")
	if len(l) != 2 || l[0].id != "123" || !strings.Contains(l[0].note, "last accessed by another system") || l[1].name != "b" {
		t.Fatalf("%+v", l)
	}
}

func TestRecovered(t *testing.T) {
	open := map[string]string{"pool-state:tank:DEGRADED": "tank is degraded", "pool-full:tank:80": "tank is over 80% full"}
	for state, want := range map[string]int{"ONLINE": 1, "DEGRADED": 0, "SUSPENDED": 0} {
		if got := recovered(&NAS{pools: []*Pool{{name: "tank", state: state}, {name: "tank2", state: "ONLINE"}}}, open); len(got) != want {
			t.Errorf("%s: %d alerts, want %d", state, len(got), want)
		}
	}
	if len(recovered(&NAS{}, open)) != 0 {
		t.Error("a pool that is gone is not back")
	}
}

func TestFullness(t *testing.T) {
	for used, want := range map[float64]string{79: "", 80: "pool-full:tank:80", 90: "pool-full:tank:90", 98: "pool-full:tank:98"} {
		if k, _ := fullness(&Pool{name: "tank", size: 100, used: used}, true); k != want {
			t.Errorf("%v%%: %q, want %q", used, k, want)
		}
	}
	open := map[string]string{"pool-full:tank:90": "x"}
	for k, want := range map[string]bool{"pool-full:tank:80": true, "pool-full:tank:90": true, "pool-full:tank:98": false, "pool-full:tan2:80": false} {
		if known(open, k) != want {
			t.Errorf("%s known: %v", k, !want)
		}
	}
}

func TestGrow(t *testing.T) {
	ds := fake().disks
	last := func(p []Step) string { return p[len(p)-1].String() }
	p := addGroup("tank", "mirror", "12", ds[:2])
	if len(p) != 3 || !strings.Contains(last(p), "zpool add -o ashift=12 tank mirror "+ds[0].id+" "+ds[1].id) || strings.Contains(last(p), " -f") {
		t.Error(show(p))
	}
	for _, odd := range []string{"", "0", "-"} {
		if s := last(addGroup("tank", "mirror", odd, ds[:2])); strings.Contains(s, "ashift") {
			t.Errorf("%q: %s", odd, s)
		}
	}

	// What is offered depends on the pool and on how many blank disks there are.
	ways := func(blank int, groups ...*Vdev) (string, string) {
		n := &NAS{cfg: &Config{}, snaps: map[string][]Snap{}, on: map[string]bool{}}
		for _, g := range groups {
			n.disks = append(n.disks, g.disks...)
		}
		for i := range blank {
			n.disks = append(n.disks, &Disk{dev: fmt.Sprint("new", i), serial: fmt.Sprint("N", i), bytes: 6e12})
		}
		p := &Pool{name: "tank", state: "ONLINE", vdevs: groups}
		n.pools = []*Pool{p}
		a := newApp(n)
		a.w, a.h = 130, 44
		a.growPool(p)
		a.render()
		if len(a.over) == 0 {
			return "", a.toast
		}
		f := a.over[0].(*Form)
		return strings.Join(f.get("Add").opts, ", "), f.note(f)
	}
	group := func(name, kind string, disks int, tb float64) *Vdev {
		v := &Vdev{name: name, kind: kind, state: "ONLINE", class: "normal"}
		for i := range disks {
			v.disks = append(v.disks, &Disk{dev: fmt.Sprint(name, i), pool: "tank", vdev: name, zstate: "ONLINE", bytes: tb * 1e12})
		}
		return v
	}
	m := func(i int, tb float64) *Vdev { return group(fmt.Sprint("mirror-", i), "mirror", 2, tb) }
	for _, c := range []struct {
		blank  int
		groups []*Vdev
		want   string
		says   string
	}{
		{2, []*Vdev{m(0, 4)}, "a new mirrored pair, one more copy", "Pick 2 disks"},
		{2, []*Vdev{m(0, 8)}, "a new mirrored pair", "another size"}, // too small to copy, fine for a pair
		{1, []*Vdev{m(0, 4)}, "one more copy", "needs 2 blank disks, there is only 1"},
		{2, []*Vdev{m(0, 4), m(1, 4)}, "a new mirrored pair", "Pick 2 disks"},
		{1, []*Vdev{m(0, 4), m(1, 4)}, "", "needs 2 blank disks, there is only 1"},
		{1, []*Vdev{m(0, 8)}, "", "big enough"},
		{3, []*Vdev{group("raidz1-0", "raidz", 3, 4)}, "a new group of 3 disks, one disk", "Pick 3 disks"},
		{1, []*Vdev{group("sda", "disk", 1, 4)}, "one more copy", "full copy"},
		{2, []*Vdev{group("sda", "disk", 1, 4), group("sdb", "disk", 1, 4)}, "", "cannot grow"},
		{0, []*Vdev{m(0, 4)}, "", "No unused disks"},
	} {
		if got, says := ways(c.blank, c.groups...); got != c.want || !strings.Contains(says, c.says) {
			t.Errorf("%d blank, %d groups of %s: %q, %q", c.blank, len(c.groups), c.groups[0].name, got, says)
		}
	}
}

func TestSpareWhileFilling(t *testing.T) {
	ok, dead, fill, stale := Disk{zstate: "ONLINE"}, Disk{zstate: "REMOVED"}, Disk{zstate: "ONLINE", filling: true}, Disk{zstate: "ONLINE", filling: true, stale: true}
	for _, c := range []struct {
		name, kind string
		want       int
		ds         []Disk
	}{
		{"mirror-0", "mirror", 1, []Disk{ok, ok}},
		{"mirror-0", "mirror", 0, []Disk{ok, dead}},
		{"mirror-0", "mirror", 0, []Disk{ok, dead, fill}}, // being replaced
		{"mirror-0", "mirror", 1, []Disk{ok, ok, fill}},   // the old one still works
		{"mirror-0", "mirror", 0, []Disk{ok, stale}},      // came back after a while
		{"raidz1-0", "raidz", 0, []Disk{ok, ok, dead, fill}},
		{"raidz1-0", "raidz", 1, []Disk{ok, ok, ok, fill}},
		{"raidz1-0", "raidz", 0, []Disk{ok, ok, stale}},
	} {
		v := &Vdev{name: c.name, kind: c.kind, class: "normal"}
		for i := range c.ds {
			v.disks = append(v.disks, &c.ds[i])
		}
		p := &Pool{vdevs: []*Vdev{v}}
		if got := p.spare(); got != c.want {
			t.Errorf("%s %+v: %d, want %d", c.name, c.ds, got, c.want)
		}
	}
	p := &Pool{job: &Job{kind: "resilver"}, vdevs: []*Vdev{{name: "mirror-0", kind: "mirror", disks: []*Disk{&ok, &ok, &ok}}}}
	if p.spare() != 1 {
		t.Error("a resilver that has just begun counts as done")
	}
}

// A year of hourly runs, with a clock that jumps, on both changes of summer time.
func TestSnapshotYear(t *testing.T) {
	zone, err := time.LoadLocation("America/Denver")
	if err != nil {
		t.Skip(err)
	}
	c := &ShareCfg{}
	c.defaults()
	var have []Snap // newest first
	add := func(kind string, at time.Time) {
		for _, s := range have {
			if s.name == snapName(kind, at) {
				return // ZFS says it already exists
			}
		}
		have = append([]Snap{{name: snapName(kind, at), kind: kind, at: at}}, have...)
	}
	by := func(kind string) (o []Snap) {
		for _, s := range have {
			if s.kind == kind {
				o = append(o, s)
			}
		}
		return
	}
	run := func(now time.Time) {
		for _, k := range due(c, have, now) {
			add(k, now)
		}
		gone := map[string]bool{}
		for _, x := range extra(c, have) {
			gone[x] = true
		}
		var keep []Snap
		for _, s := range have {
			if !gone[s.name] {
				keep = append(keep, s)
			}
		}
		have = keep
	}
	now := time.Date(2026, 1, 1, 0, 0, 20, 0, zone)
	hand := now.Add(time.Minute)
	add("manual", hand)
	for h := 0; h < 365*24; h++ {
		if h%1000 != 999 { // it was off now and then
			run(now)
		}
		now = now.Add(time.Hour)
	}
	last := now.Add(-time.Hour)
	for kind, w := range map[string]struct {
		n    int
		back time.Duration // how old the oldest should at least be
	}{"hourly": {24, 22 * time.Hour}, "daily": {14, 12 * 24 * time.Hour}, "weekly": {8, 48 * 24 * time.Hour}, "monthly": {6, 145 * 24 * time.Hour}} {
		l := by(kind)
		if len(l) != w.n || last.Sub(l[len(l)-1].at) < w.back || last.Sub(l[0].at) > w.back+31*24*time.Hour {
			t.Errorf("%s: %d kept, from %s to %s", kind, len(l), l[len(l)-1].at, l[0].at)
		}
		for i := 1; i < len(l); i++ {
			if gap := l[i-1].at.Sub(l[i].at); kind == "daily" && gap > 26*time.Hour || kind == "weekly" && (gap < 6*24*time.Hour || gap > 8*24*time.Hour) {
				t.Errorf("%s: gap of %s before %s", kind, gap, l[i-1].at)
			}
		}
	}
	if len(by("manual")) != 1 {
		t.Error("the one made by hand is gone")
	}

	// The clock was three years ahead for one run. Snapshots go on after that.
	run(now.AddDate(3, 0, 0))
	for i := 0; i < 30; i++ {
		run(now)
		now = now.Add(time.Hour)
	}
	fresh := 0
	for _, s := range by("hourly") {
		if d := now.Sub(s.at); d > 0 && d < 30*time.Hour {
			fresh++
		}
	}
	if fresh < 20 {
		t.Errorf("only %d hourly snapshots after the clock was wrong", fresh)
	}
}

// What is not Platter's business in the network files has to come out the same.
func TestNetplan(t *testing.T) {
	src := `network:
  version: 2
  renderer: networkd
  ethernets:
    all-en:
      match:
        name: "en*"
      dhcp4: true
      dhcp6: true
    storage:
      match:
        macaddress: "52:54:00:00:00:03"
      mtu: 9000
      addresses: ["10.9.0.2/24", "10.9.0.3/24", "fd00::2/64"]
      routes:
        - to: "10.10.0.0/16"
          via: "10.9.0.1"
  bridges:
    br5:
      interfaces: [storage]
`
	e1, e2, e3 := &Link{name: "en1", mac: "52:54:00:00:00:01", main: true}, &Link{name: "en2", mac: "52:54:00:00:00:02"}, &Link{name: "eth9", mac: "52:54:00:00:00:03"}
	conf := func() *planConf {
		c, err := parsePlan([]byte(src), []*Link{e1, e2, e3})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	again := func(c *planConf) (*planConf, string) {
		f, err := c.files()
		if err != nil || len(f) != 1 {
			t.Fatal(err, f)
		}
		o, err := parsePlan([]byte(f[ourNetplan]), c.links)
		if err != nil {
			t.Fatal(err)
		}
		return o, f[ourNetplan]
	}
	want := Net{Addr: "192.168.1.5/24", GW: "192.168.1.1", DNS: "1.1.1.1 9.9.9.9"}
	c := conf()
	c.set(e1, want, true)
	c, s := again(c)
	if c.get(e1) != want || !c.get(e2).DHCP || c.get(e3).Addr != "10.9.0.2/24" || strings.Contains(s, "en*") {
		t.Fatal(s)
	}
	c.set(e3, Net{Addr: "10.9.0.7/24"}, false)
	c, s = again(c)
	for _, x := range []string{"10.9.0.7/24", "10.9.0.3/24", "fd00::2/64", "9000", "10.10.0.0/16", "br5"} {
		if !strings.Contains(s, x) {
			t.Fatal(x, s)
		}
	}
	if strings.Contains(s, "10.9.0.2/24") {
		t.Fatal(s)
	}
	c.team("bond0", e1, []*Link{e1, e2}, true)
	c, s = again(c)
	b := &Link{name: "bond0", kind: "bond", mac: e1.mac}
	if c.get(b) != want || c.get(e1) != (Net{}) || c.get(e2) != (Net{}) || !strings.Contains(s, "802.3ad") || !strings.Contains(s, "dhcp6: true") {
		t.Fatal(s)
	}
	c.split(b, e2, []*Link{e1, e2})
	c, s = again(c)
	if c.get(e2) != want || c.has(b) || strings.Contains(s, "802.3ad") || c.get(e1) != (Net{}) {
		t.Fatal(s)
	}
}

func TestInterfaces(t *testing.T) {
	src := `# made by the installer
source /etc/network/interfaces.d/*

auto lo
iface lo inet loopback

# The primary network interface
allow-hotplug ens16 ens17
iface ens16 inet static
	address 192.168.1.9
	netmask 255.255.255.0
	gateway 192.168.1.1
	# dns-* options are for resolvconf
	mtu 9000
	up echo hello
iface ens16 inet6 auto

# kept as it is
iface ens17 inet dhcp
`
	conf := func(s string) *ifConf {
		l, err := parseIfaces(s)
		if err != nil {
			t.Fatal(err)
		}
		if g := writeIfaces(l); g != s {
			t.Fatalf("changed on its own:\n%s", g)
		}
		return &ifConf{at: map[string][]*stanza{ifaceFile: l}}
	}
	e1, e2, e3 := &Link{name: "ens16", mac: "52:54:00:00:00:01", main: true}, &Link{name: "ens17"}, &Link{name: "ens18"}
	c := conf(src)
	if v := c.get(e1); v.Addr != "192.168.1.9/24" || v.GW != "192.168.1.1" || !c.get(e2).DHCP || c.has(e3) {
		t.Fatal(v)
	}
	want := Net{Addr: "192.168.1.5/24", GW: "192.168.1.1", DNS: "1.1.1.1 9.9.9.9"}
	c.set(e1, want, true)
	c.set(e3, Net{Addr: "10.0.9.1/24"}, false)
	s := writeIfaces(c.at[ifaceFile])
	c = conf(s)
	for _, x := range []string{"mtu 9000", "up echo hello", "iface ens16 inet6 auto", "# kept as it is\niface ens17 inet dhcp", "allow-hotplug ens18\niface ens18 inet static", "# made by"} {
		if !strings.Contains(s, x) {
			t.Fatal(x, "\n", s)
		}
	}
	if c.get(e1) != want || c.get(e3).Addr != "10.0.9.1/24" || strings.Contains(s, "netmask") {
		t.Fatal(s)
	}
	c.team("bond0", e1, []*Link{e1, e2}, false)
	s = writeIfaces(c.at[ifaceFile])
	c = conf(s)
	b := &Link{name: "bond0", kind: "bond"}
	if c.get(b) != want || c.has(e1) || c.has(e2) || strings.Contains(s, "allow-hotplug ens1[67]") || !strings.Contains(s, "bond-slaves ens16 ens17") || !strings.Contains(s, "iface bond0 inet6 auto") || !strings.Contains(s, "auto bond0") {
		t.Fatal(s)
	}
	c.split(b, e2, []*Link{e1, e2})
	s = writeIfaces(c.at[ifaceFile])
	if c = conf(s); c.get(e2) != want || c.has(b) || strings.Contains(s, "bond") || !strings.Contains(s, "mtu 9000") {
		t.Fatal(s)
	}
	for _, bad := range []string{"iface a inet static \\\n address 1.2.3.4\n", "mapping eth0\n script x\n", "iface a inet static inherits b\n"} {
		if _, err := parseIfaces(bad); err == nil {
			t.Error("took", bad)
		}
	}
}

func TestLeftOut(t *testing.T) {
	info := func(up, agg, churn string) string {
		return "Bonding Mode: IEEE 802.3ad Dynamic link aggregation\nMII Status: up\n\n802.3ad info\nActive Aggregator Info:\n\tAggregator ID: 1\n\tNumber of ports: 1\n" +
			"\nSlave Interface: ens18\nMII Status: up\nAggregator ID: 1\nActor Churn State: none\nPartner Churn State: churned\n" +
			"\nSlave Interface: ens19\nMII Status: " + up + "\nAggregator ID: " + agg + "\nActor Churn State: churned\nPartner Churn State: " + churn + "\n"
	}
	for _, c := range []struct{ up, agg, churn, want string }{
		{"up", "2", "churned", "ens19"},
		{"up", "2", "monitoring", ""}, // just plugged in
		{"down", "2", "churned", ""},  // the cable alert is enough
		{"up", "1", "none", ""},
	} {
		if got := strings.Join(leftOut(info(c.up, c.agg, c.churn)), " "); got != c.want {
			t.Errorf("%v: got %q", c, got)
		}
	}
}

func TestPoolDamage(t *testing.T) {
	n := fake()
	p := n.pools[0]
	p.state, p.errors = "DEGRADED", 3
	o := problems(n)
	a := o["pool-state:"+p.name+":DEGRADED"]
	if a == nil || o["pool-errors:"+p.name] == nil || strings.Contains(a.Detail, "files are fine") {
		t.Fatalf("%+v", o)
	}
	p.state = "ONLINE"
	if o = problems(n); o["pool-errors:"+p.name] == nil || o["pool-state:"+p.name+":ONLINE"] != nil {
		t.Fatalf("%+v", o)
	}
}

func TestTeamTrouble(t *testing.T) {
	a, b := &Link{name: "ens18", carrier: true, on: true}, &Link{name: "ens19", carrier: true, on: true}
	n := &NAS{links: []*Link{a, b, {name: "bond0", kind: "bond", on: true, lacp: true, ports: []string{"ens18", "ens19"}}}}
	sev := func() string {
		s := ""
		for _, x := range n.teamTrouble() {
			s += x.Sev
		}
		return s
	}
	if s := sev(); s != "" {
		t.Error("all up:", s)
	}
	a.carrier = false
	if s := sev(); s != "warn" {
		t.Error("one down:", s)
	}
	b.carrier, n.links[2].deaf = false, true
	if s := sev(); s != "bad" {
		t.Error("all down:", s)
	}
}

func TestSelfTests(t *testing.T) {
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	h := &Health{}
	step := func(ok bool) string {
		k := dueTest(h, now)
		if k != "" {
			h.tested(k, now, ok)
		}
		return k
	}
	for i, c := range []struct {
		after time.Duration
		ok    bool
		want  string
	}{
		{0, false, "short"}, {10 * time.Minute, false, "long"},
		{10 * time.Minute, true, ""}, // not over and over in one night
		{24 * time.Hour, true, "long"}, {24 * time.Hour, true, ""}, {7 * 24 * time.Hour, true, "short"},
	} {
		now = now.Add(c.after)
		if got := step(c.ok); got != c.want {
			t.Fatalf("step %d: %q, not %q", i, got, c.want)
		}
	}
	code := func(n string) error { _, err := read("sh", "-c", "echo words; exit "+n); return err }
	if !started(nil) || !started(code("8")) || started(code("4")) || started(code("2")) || started(errors.New("no smartctl")) {
		t.Fatal("exit codes")
	}
}

func TestSmartGone(t *testing.T) {
	h := &Health{Smart: true, Failing: true, Hot: true, Temp: 60, TestPct: .4, Pending: 2}
	h.readSmart(nil)
	if h.Smart || h.Hot || h.Temp != 0 || h.TestPct != -1 || !h.Failing || h.Pending != 2 {
		t.Fatalf("%+v", h)
	}
}

func TestOpenName(t *testing.T) {
	at := time.Date(2026, 12, 5, 14, 30, 0, 0, time.UTC)
	n := &NAS{pools: []*Pool{{name: "tank"}}}
	long := "a23456789-123456789-123456789-1"
	for in, want := range map[string]string{"media": "media-dec05-1430", long: "a23456789-123456789-dec05-1430", "2024 Pictures": "old-dec05-1430"} {
		if got := n.openName(in, at); got != want || !goodName.MatchString(got) {
			t.Errorf("%s: %s, not %s", in, got, want)
		}
	}
	n.shares = []*Share{{name: "a23456789-123456789-dec05-1430", path: "tank/a23456789-123456789-dec05-1430"}}
	if got := n.openName(long, at); got == n.shares[0].name || !goodName.MatchString(got) {
		t.Error(got)
	}
}

func TestSnapClicks(t *testing.T) {
	a := newApp(fake())
	a.w, a.h, a.focus, a.full = 160, 45, pSnaps, true
	for i, s := range a.n.shares {
		if len(a.n.snaps[s.path]) > 1 {
			a.cur[pSnaps] = i
		}
	}
	was := a.cur[pSnaps]
	a.inner = 0
	a.render()
	other := (was + 1) % len(a.n.shares)
	// The list of shares is drawn first, so its rows come first as well.
	var rows []int
	for i, h := range a.hits {
		if h.h == 1 && h.w > 10 {
			rows = append(rows, i)
		}
	}
	a.hits[rows[other]].do()
	if a.cur[pSnaps] != other || a.inner != -1 {
		t.Fatal("share", a.cur[pSnaps], a.inner)
	}
	a.cur[pSnaps], a.inner = was, 0
	a.hits[rows[len(a.n.shares)+1]].do()
	if a.cur[pSnaps] != was || a.inner != 1 {
		t.Fatal("snapshot", a.cur[pSnaps], a.inner)
	}
}

func TestWorkEnds(t *testing.T) {
	var w Work
	began, done := make(chan bool), false
	go w.do(func() { close(began); time.Sleep(50 * time.Millisecond); done = true })
	<-began
	w.end()
	if !done {
		t.Fatal("did not wait")
	}
	if w.do(func() { t.Fatal("started after the end") }); !w.ended {
		t.Fatal()
	}
}

func TestForgetKeepsComments(t *testing.T) {
	l, _ := parseIfaces("# top\nauto lo\niface lo inet loopback\n\n# about ens16\nauto ens16\n# why it is fixed\niface ens16 inet dhcp\n# the end\n")
	c := &ifConf{at: map[string][]*stanza{ifaceFile: l}}
	c.forget("ens16")
	if s := writeIfaces(c.at[ifaceFile]); !strings.Contains(s, "# about ens16\n# why it is fixed\n# the end") || strings.Contains(s, "auto ens16") {
		t.Fatal(s)
	}
	l, _ = parseIfaces("auto lo\niface lo inet loopback\n\nauto ens16\niface ens16 inet dhcp\n\nauto ens17\niface ens17 inet dhcp\n")
	c = &ifConf{at: map[string][]*stanza{ifaceFile: l}}
	c.forget("ens16")
	if s := writeIfaces(c.at[ifaceFile]); s != "auto lo\niface lo inet loopback\n\nauto ens17\niface ens17 inet dhcp\n" {
		t.Fatal(s)
	}
}

func TestStatusAPI(t *testing.T) {
	n, key, looks := fake(), newKey(), 0
	n.pools[0].errors = 0
	n.cfg.Pools = append(n.cfg.Pools, "away")
	n.cfg.API.Keys = []APIKey{{Name: "homepage", Hash: keyHash(key)}}
	var blind error
	s := &apiServer{settings: func() (*Config, error) { return n.cfg, nil }, look: func(*Config) *apiStatus {
		looks++
		return newStatus(n, blind)
	}}
	ask := func(method, path, header, val string) (int, string) {
		r := httptest.NewRequest(method, path, nil)
		if header != "" {
			r.Header.Set(header, val)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for _, x := range []struct {
		method, path, header, val string
		code                      int
		want                      string
	}{
		{"GET", "/", "", "", 200, "Platter"},
		{"GET", "/api/status", "", "", 401, "key"},
		{"GET", "/api/status", "Authorization", "Bearer ", 401, "key"},
		{"GET", "/api/status", "Authorization", "Bearer " + key[:len(key)-1], 401, "key"},
		{"GET", "/api/status", "Authorization", "Bearer " + keyHash(key), 401, "key"},
		{"GET", "/api/status", "Authorization", "Basic " + key, 401, "key"},
		{"GET", "/api/status?key=" + key, "", "", 401, "key"},
		{"POST", "/api/status", "X-API-Key", key, 405, "only"},
		{"DELETE", "/api/v2.0/pool", "X-API-Key", key, 405, "only"},
		{"GET", "/api/v2.0/user", "X-API-Key", key, 404, "nothing"},
		{"GET", "/api/status", "X-API-Key", key, 200, `"alerts":1,"pools":[{"name":"fast","state":"ONLINE","healthy":true,"used":2199023255552,"free":5497558138880,"total":7696581394432,"percent":28.6},{"name":"tank","state":"DEGRADED","healthy":false`},
		{"GET", "/api/status", "Authorization", "bearer " + key, 200, `{"name":"away","state":"MISSING","healthy":false,"used":0`},
		{"GET", "/api/v2.0/alert/list", "Authorization", "Bearer " + key, 200, `[{"dismissed":false,"level":"CRITICAL"}]`},
		{"GET", "/api/v2.0/system/info", "Authorization", "Bearer " + key, 200, `"loadavg":[0,0,0],"uptime_seconds":0`},
		{"GET", "/api/v2.0/pool", "Authorization", "Bearer " + key, 200, `{"healthy":true,"name":"fast","status":"ONLINE"}`},
		{"GET", "/api/v2.0/pool/dataset", "Authorization", "Bearer " + key, 200, `"available":{"parsed":5497558138880},"id":"fast"`},
	} {
		if code, got := ask(x.method, x.path, x.header, x.val); code != x.code || !strings.Contains(got, x.want) {
			t.Errorf("%s %s %s: %d %s", x.method, x.path, x.header, code, got)
		}
	}
	if looks != 1 {
		t.Errorf("looked %d times", looks)
	}
	s.until, blind = time.Time{}, errors.New("x")
	if code, got := ask("GET", "/api/v2.0/pool", "X-API-Key", key); code != 503 {
		t.Error(code, got)
	}
	if code, got := ask("GET", "/api/v2.0/alert/list", "X-API-Key", key); code != 200 {
		t.Error(code, got)
	}
	n.cfg.API.Keys = nil
	if code, _ := ask("GET", "/api/status", "X-API-Key", key); code != 401 {
		t.Error("a removed key still works")
	}
	if code, _ := ask("GET", "/api/status", "", ""); code != 401 {
		t.Error("no keys means nobody gets in")
	}
}

func TestOwnCert(t *testing.T) {
	crt, priv := t.TempDir()+"/c", t.TempDir()+"/k"
	for range 2 { // the second time it stays as it is
		if err := ownCert(crt, priv, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	p, err := tls.LoadX509KeyPair(crt, priv)
	if err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	c, _ := x509.ParseCertificate(p.Certificate[0])
	if err := c.VerifyHostname(host); err != nil || time.Until(c.NotAfter) < 19*365*24*time.Hour {
		t.Fatal(err, c.NotAfter)
	}
	os.Remove(priv)
	if ownCert(crt, priv, time.Now()) == nil {
		t.Fatal("half a pair is not fine")
	}
}
