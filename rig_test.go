//go:build rig

package main

// Drives the real app against real ZFS, Samba, NFS and iSCSI. It erases disks,
// so it refuses to run anywhere but a throwaway VM whose disks are called RIG.
//
//	sudo -E go test -tags rig -run TestRig -v .

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type rig struct {
	*testing.T
	a *App
}

func (r *rig) pump() {
	for len(r.a.cmds) > 0 {
		c := r.a.cmds[0]
		r.a.cmds = r.a.cmds[1:]
		if m := c(); m != nil {
			if _, ok := m.(tea.BatchMsg); !ok {
				r.a.update(m)
			}
		}
	}
	r.a.render()
}

func (r *rig) screen() string {
	c := r.a.render()
	var b strings.Builder
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; x++ {
			b.WriteRune(c.cells[y*c.w+x].r)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (r *rig) keys(ks ...string) {
	r.Helper()
	for _, k := range ks {
		if s, ok := strings.CutPrefix(k, "'"); ok {
			for _, c := range s {
				r.a.press(string(c), string(c))
			}
		} else {
			t := ""
			if len(k) == 1 {
				t = k
			}
			r.a.press(k, t)
		}
		r.pump()
	}
}

// clean checks that the last change worked and no window is left open.
func (r *rig) clean() {
	r.Helper()
	if len(r.a.over) > 0 {
		r.Fatalf("window left open:\n%s", r.screen())
	}
}

func (r *rig) refresh() { r.a.take(collect()) }

func (r *rig) sh(f string, v ...any) string {
	r.Helper()
	c := fmt.Sprintf(f, v...)
	out, err := exec.Command("sh", "-c", c).CombinedOutput()
	if err != nil {
		r.Fatalf("%s: %v\n%s", c, err, out)
	}
	return string(out)
}
func (r *rig) fails(f string, v ...any) {
	r.Helper()
	c := fmt.Sprintf(f, v...)
	if out, err := exec.Command("sh", "-c", c).CombinedOutput(); err == nil {
		r.Fatalf("%s: should have failed\n%s", c, out)
	}
}
func (r *rig) form() *Form {
	r.Helper()
	f, ok := r.a.over[len(r.a.over)-1].(*Form)
	if !ok {
		r.Fatalf("no form:\n%s", r.screen())
	}
	return f
}
func (r *rig) home(id string) { // the full screen of one panel
	r.a.over, r.a.full, r.a.inner = nil, false, -1
	r.a.focus, r.a.full = int(id[0]-'1'), true
	r.refresh()
}
func (r *rig) pickDisks(serials ...string) {
	r.Helper()
	d := r.form().get("Disks")
	for _, s := range serials {
		hit := false
		for i, o := range d.opts {
			if strings.HasSuffix(o, s) {
				d.on[i], hit = true, true
			}
		}
		if !hit {
			r.Fatalf("%s not offered in %v", s, d.opts)
		}
	}
}
func (r *rig) pick(label, end string) {
	r.Helper()
	x := r.form().get(label)
	for i, o := range x.opts {
		if strings.Contains(o, end) {
			x.sel = i
			return
		}
	}
	r.Fatalf("%s not in %v", end, x.opts)
}
func (r *rig) bySerial(s string) *Disk {
	for _, d := range r.a.n.disks {
		if d.serial == s {
			return d
		}
	}
	r.Fatalf("no disk %s", s)
	return nil
}
func (r *rig) sel(id int, name string) {
	r.Helper()
	switch id {
	case pDisks:
		for i, d := range r.a.n.disks {
			if d.serial == name {
				r.a.cur[id] = i
				return
			}
		}
	case pShares, pSnaps:
		for i, s := range r.a.n.shares {
			if s.name == name {
				r.a.cur[id] = i
				return
			}
		}
	case pPool:
		for i, p := range r.a.n.pools {
			if p.name == name {
				r.a.cur[id] = i
				return
			}
		}
	}
	r.Fatalf("no %s", name)
}

func setup(t *testing.T) *rig {
	if os.Geteuid() != 0 {
		t.Fatal("needs root")
	}
	n := collect()
	c := 0
	for _, d := range n.disks {
		if strings.HasPrefix(d.serial, "RIG") {
			c++
		} else if !d.system {
			t.Fatalf("%s is not a rig disk", d.serial)
		}
	}
	if c < 6 {
		t.Fatal("this is not the rig")
	}
	a := newApp(n)
	a.w, a.h = 130, 44
	return &rig{t, a}
}

// TestRigEnd takes down what TestRig left standing with KEEP=1.
func TestRigEnd(t *testing.T) { takeDown(setup(t)) }

func TestRig(t *testing.T) {
	r := setup(t)
	if len(r.a.n.pools) > 0 {
		t.Fatal("start without pools")
	}
	step := func(name string, f func(r *rig)) {
		if !t.Run(name, func(t *testing.T) { r.T = t; f(r) }) {
			t.Fatalf("stopped at %s\n%s", name, r.screen())
		}
	}

	step("refuses a disk with data", func(r *rig) {
		t := r.T
		_ = t
		d := r.bySerial("RIG0006")
		r.sh("mkfs.ext4 -q -F %s && udevadm settle", d.path)
		r.home("3")
		if s := r.bySerial("RIG0006").status(); s != "HAS DATA" {
			t.Fatal(s)
		}
		if err := runPlan([]Step{blank(d)}); err == nil {
			t.Fatal("blank() let an ext4 disk through")
		}
		r.sel(pDisks, "RIG0006")
		r.keys("x", "enter") // name not typed
		if r.bySerial("RIG0006").status() != "HAS DATA" {
			t.Fatal("erased without the name")
		}
		r.keys("'"+r.bySerial("RIG0006").dev, "enter")
		r.clean()
		if s := r.bySerial("RIG0006").status(); s != "UNUSED" {
			t.Fatal(s)
		}
		// The disk the server runs from is never offered.
		for _, d := range r.a.n.disks {
			if d.system {
				r.home("3")
				for i, x := range r.a.n.disks {
					if x == d {
						r.a.cur[pDisks] = i
					}
				}
				r.keys("x")
				if len(r.a.over) > 0 {
					t.Fatal("offered to erase the system disk")
				}
				ds, _ := r.a.unused()
				for _, u := range ds {
					if u.system {
						t.Fatal("system disk offered for a pool")
					}
				}
			}
		}
	})

	step("create a raidz pool", func(r *rig) {
		t := r.T
		_ = t
		r.home("1")
		r.keys("n", "'tank")
		r.pickDisks("RIG0001", "RIG0002", "RIG0003")
		r.pick("Layout", "raidz1")
		r.keys("enter", "'tank", "enter")
		r.clean()
		p := r.a.n.pool("tank")
		if p == nil || p.state != "ONLINE" || p.layout() != "raidz1" || p.spare() != 1 || len(p.members()) != 3 {
			t.Fatalf("%+v", p)
		}
		r.sh("systemctl is-active zfs-scrub-monthly@tank.timer")
		if !strings.Contains(r.sh("zpool status -P tank"), "by-id") {
			t.Fatal("not by id")
		}
	})

	step("people", func(r *rig) {
		t := r.T
		_ = t
		r.home("4")
		r.keys("p", "enter", "'nic", "tab", "'pw one$", "enter")
		r.clean()
		r.keys("p", "down", "enter", "'kid", "tab", "'pw2", "enter")
		r.clean()
		if len(r.a.n.cfg.People) != 2 {
			t.Fatalf("%+v", r.a.n.cfg.People)
		}
		if strings.Contains(readRaw(logPath), "pw one") {
			t.Fatal("password in the log")
		}
	})

	step("SMB and NFS share", func(r *rig) {
		t := r.T
		_ = t
		r.sh("! systemctl is-active smbd nfs-server")
		r.home("4")
		r.keys("n", "'media")
		f := r.form()
		f.get("NFS").on[0], f.get("NFS access").sel, f.get("NFS devices").text = true, 1, "127.0.0.1 10.0.2.0/24"
		f.get("kid").sel = accRead
		r.keys("enter", "enter")
		r.clean()
		r.sh("systemctl is-active smbd && systemctl is-active nfs-server")
		u := "smbclient //127.0.0.1/media -U 'nic%pw one$' -c "
		r.sh("echo hello > /tmp/h.txt")
		r.sh("%s'put /tmp/h.txt h.txt'", u)
		r.sh("smbclient //127.0.0.1/media -U kid%%pw2 -c 'get h.txt /tmp/h2.txt' && cmp /tmp/h.txt /tmp/h2.txt")
		r.fails("smbclient //127.0.0.1/media -U kid%%pw2 -c 'put /tmp/h.txt no.txt'")
		r.fails("smbclient //127.0.0.1/media -U 'nic%%wrong' -c ls")
		r.fails("smbclient //127.0.0.1/media -N -c ls")
		if o := strings.TrimSpace(r.sh("stat -c %%U:%%a /tank/media/h.txt")); o != "platter:664" {
			t.Fatal(o)
		}
		r.sh("mkdir -p /mnt/t && mount -t nfs 127.0.0.1:/tank/media /mnt/t && cat /mnt/t/h.txt && echo nfs > /mnt/t/n.txt")
		if o := strings.TrimSpace(r.sh("stat -c %%U /tank/media/n.txt")); o != "platter" {
			t.Fatal(o)
		}
		c := exec.Command("sh", "-c", "(echo ls; sleep 4) | smbclient //127.0.0.1/media -U 'nic%pw one$'")
		c.Start()
		time.Sleep(1500 * time.Millisecond)
		r.refresh()
		s := r.a.n.share("media")
		got := fmt.Sprint(s.clients)
		c.Wait()
		if !strings.Contains(got, "SMB") || !strings.Contains(got, "NFS") {
			t.Fatalf("clients: %s\n%s", got, r.sh("cat /proc/fs/nfsd/clients/*/info; smbstatus -j"))
		}
		t.Log(got)
		r.sh("umount /mnt/t")
		if len(r.a.n.drift) > 0 {
			t.Fatal(r.a.n.drift)
		}
		r.sh("echo '# x' >> %s", smbPath)
		r.refresh()
		if len(r.a.n.drift) != 1 {
			t.Fatal("hand edit not noticed")
		}
	})

	step("access changes", func(r *rig) {
		t := r.T
		_ = t
		r.home("4")
		r.sel(pShares, "media")
		r.keys("e")
		f := r.form()
		f.get("kid").sel, f.get("NFS").on[0] = accNone, false
		r.keys("enter", "enter")
		r.clean()
		r.fails("smbclient //127.0.0.1/media -U kid%%pw2 -c ls")
		r.sh("! systemctl is-active nfs-server")
		if len(r.a.n.drift) > 0 {
			t.Fatal("not repaired")
		}
	})

	step("snapshots", func(r *rig) {
		t := r.T
		_ = t
		if err := takeSnapshots(); err != nil {
			t.Fatal(err)
		}
		r.home("5")
		r.sel(pSnaps, "media")
		if l := r.a.n.snaps["tank/media"]; len(l) != 4 {
			t.Fatalf("%v", l)
		}
		if err := takeSnapshots(); err != nil {
			t.Fatal(err)
		}
		r.refresh()
		if l := r.a.n.snaps["tank/media"]; len(l) != 4 {
			t.Fatalf("took them twice: %v", l)
		}
		// Windows' "previous versions" goes through this.
		if o := r.sh("smbclient //127.0.0.1/media -U 'nic%%pw one$' -c 'allinfo h.txt'"); !strings.Contains(o, "@GMT-") {
			t.Fatalf("no previous versions:\n%s", o)
		}
		r.sh("echo changed > /tank/media/h.txt")
		nowFn = func() time.Time { return time.Now().Add(2 * time.Minute) } // names have minutes
		time.Sleep(time.Second)
		r.keys("n")
		nowFn = time.Now
		r.clean()
		if l := r.a.n.snaps["tank/media"]; len(l) != 5 || l[0].kind != "manual" {
			t.Fatalf("%v", l)
		}
	})

	step("open an old version beside", func(r *rig) {
		t := r.T
		_ = t
		r.home("5")
		r.sel(pSnaps, "media")
		r.keys("enter", "down", "r", "enter", "enter")
		r.clean()
		var c *Share
		for _, s := range r.a.n.shares {
			if s.origin != "" {
				c = s
			}
		}
		if c == nil {
			t.Fatal("no clone")
		}
		if o := r.sh("cat %s/h.txt", c.mount); o != "hello\n" {
			t.Fatal(o)
		}
		r.sh("smbclient //127.0.0.1/%s -U 'nic%%pw one$' -c 'get h.txt /tmp/h3.txt' && grep hello /tmp/h3.txt", c.name)
		r.home("4")
		r.sel(pShares, "media")
		r.keys("d")
		if len(r.a.over) > 0 {
			t.Fatal("should refuse while a copy is open")
		}
		r.sel(pShares, c.name)
		r.keys("d", "'"+c.name, "enter")
		r.clean()
		if r.a.n.share(c.name) != nil {
			t.Fatal("still there")
		}
	})

	step("roll back", func(r *rig) {
		t := r.T
		_ = t
		r.home("5")
		r.sel(pSnaps, "media")
		r.keys("enter", "down", "r", "down", "enter", "'media", "enter")
		r.clean()
		if o := r.sh("cat /tank/media/h.txt"); o != "hello\n" {
			t.Fatal(o)
		}
	})

	step("iSCSI disk", func(r *rig) {
		t := r.T
		_ = t
		me := strings.TrimSpace(strings.TrimPrefix(r.sh("grep ^InitiatorName /etc/iscsi/initiatorname.iscsi"), "InitiatorName="))
		r.home("4")
		r.keys("n", "'vm-a")
		f := r.form()
		f.get("Type").sel, f.get("Size in GB").text, f.get("Allowed").text = 1, "2", me
		r.keys("enter", "enter")
		r.clean()
		s := r.a.n.share("vm-a")
		if s == nil || !s.live || s.sizeG != 2 {
			t.Fatalf("%+v", s)
		}
		r.sh("iscsiadm -m discovery -t st -p 127.0.0.1 && iscsiadm -m node -T %s -p 127.0.0.1 --login && udevadm settle && sleep 1", s.c().Target)
		r.refresh()
		s = r.a.n.share("vm-a")
		if len(s.clients) != 1 || s.clients[0].ip == "" {
			t.Fatalf("clients %v\n%s", s.clients, r.sh("cat /sys/kernel/config/target/iscsi/iqn*/tpgt_1/acls/*/info"))
		}
		t.Log(s.clients)
		r.home("4")
		r.sel(pShares, "vm-a")
		r.keys("d") // in use, so the impact comes first
		if _, ok := r.a.over[0].(*Impact); !ok {
			t.Fatal("no warning")
		}
		r.keys("esc", "e")
		r.form().get("Size in GB").text = "3"
		r.form().get("Allowed").text = me + " iqn.2020-01.com.example:other"
		r.keys("enter", "enter")
		r.clean()
		r.sh("iscsiadm -m session --rescan && sleep 1")
		if o := r.sh("lsblk -bdno SIZE,TRAN | grep iscsi"); !strings.Contains(o, "3221225472") {
			t.Fatal(o)
		}
		// Platter must not offer its own exported disk for a pool in this loop.
		r.sh("iscsiadm -m node -T %s --logout", s.c().Target)
		r.refresh()
	})

	step("pull a disk and replace it", func(r *rig) {
		t := r.T
		_ = t
		d := r.bySerial("RIG0002")
		r.sh("echo 1 > /sys/block/%s/device/delete; sync; dd if=/dev/urandom of=/tank/media/f bs=1M count=20 status=none; sync; sleep 2", d.dev)
		r.home("1")
		p := r.a.n.pool("tank")
		if p.state != "DEGRADED" || p.spare() != 0 {
			t.Fatalf("%s spare %d", p.state, p.spare())
		}
		if err := check(); err != nil {
			t.Fatal(err)
		}
		r.home("6")
		if al := r.a.n.alerts; len(al) == 0 || al[0].Sev != "bad" {
			t.Fatalf("no alert: %v", al)
		}
		t.Log(r.a.n.alerts[0].Text, "/", r.a.n.alerts[0].Detail)
		r.home("3")
		hit := false
		for i, x := range r.a.n.disks {
			if x.failed() {
				r.a.cur[pDisks], hit = i, true
				t.Logf("shown as %q serial %q", x.dev, x.serial)
			}
		}
		if !hit {
			t.Fatal("missing disk not shown")
		}
		r.keys("r")
		r.pick("New disk", "RIG0004")
		r.keys("enter", "'"+r.bySerial("RIG0004").dev, "enter")
		r.clean()
		r.sh("zpool wait -t resilver tank")
		r.refresh()
		if p := r.a.n.pool("tank"); p.state != "ONLINE" || r.bySerial("RIG0004").pool != "tank" {
			t.Fatal(p.state)
		}
		check()
		r.refresh()
		if !strings.Contains(r.a.n.alerts[0].Text+r.a.n.alerts[1].Text, "tank is online again") {
			t.Fatal("no all-clear")
		}
		r.sh("for h in /sys/class/scsi_host/host*/scan; do echo '- - -' > $h; done; udevadm settle; sleep 1")
	})

	step("space alerts", func(r *rig) {
		t := r.T
		level := func(pct int, want string) {
			r.refresh()
			had := len(r.a.n.alerts)
			p := r.a.n.pool("tank")
			r.sh("zfs create -o reservation=%.0f tank/ballast", (p.size*float64(pct)/100-p.used)*tib)
			for range 2 { // the second look must stay quiet
				if err := space(); err != nil {
					t.Fatal(err)
				}
			}
			r.sh("zfs destroy tank/ballast")
			r.refresh()
			got := ""
			for _, a := range r.a.n.alerts[:len(r.a.n.alerts)-had] {
				got += a.Text + "; "
			}
			if got != want {
				t.Fatalf("at %d%%: %q, want %q", pct, got, want)
			}
		}
		level(70, "")
		level(82, "tank is over 80% full; ")
		level(92, "tank is over 90% full; ")
		level(99, "tank is full; ")
		level(82, "")
		check() // clears what no longer holds
		level(82, "tank is over 80% full; ")
		check()
	})

	step("scrub and grow", func(r *rig) {
		t := r.T
		_ = t
		r.home("1")
		r.keys("s")
		r.sh("zpool wait -t scrub tank")
		r.refresh()
		if r.a.n.pool("tank").lastScrub.IsZero() {
			t.Fatal("scrub not seen")
		}
		was := r.a.n.pool("tank").size
		r.keys("a")
		r.pick("Disk", "RIG0005")
		r.keys("enter", "'"+r.bySerial("RIG0005").dev, "enter")
		r.clean()
		t.Log(r.sh("zpool status -j --json-int tank | grep -o 'raidz_expand[^}]*}' || true"))
		r.sh("zpool wait -t raidz_expand tank; zpool wait -t scrub tank")
		for i := 0; i < 20 && r.a.n.pool("tank").size < was*1.2; i++ {
			time.Sleep(500 * time.Millisecond)
			r.refresh()
		}
		if now := r.a.n.pool("tank").size; now < was*1.2 {
			t.Fatalf("%f to %f", was, now)
		}
	})

	step("alert delivery", func(r *rig) {
		t := r.T
		_ = t
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			b, _ := io.ReadAll(q.Body)
			got = append(got, string(b))
		}))
		defer srv.Close()
		r.home("6")
		r.keys("s")
		f := r.form()
		f.get("ntfy").on[0], f.get("Server").text, f.get("Topic").text = true, srv.URL, "nas"
		r.keys("enter")
		r.clean()
		if len(got) != 1 || !strings.Contains(got[0], `"topic":"nas"`) {
			t.Fatal(got)
		}
		if err := raise(r.a.n, []*Alert{{Sev: "bad", Text: "boo"}, {Sev: "info", Text: "quiet"}}); err != nil || len(got) != 2 {
			t.Fatal(err, got)
		}
		srv.Close()
		raise(r.a.n, []*Alert{{Sev: "bad", Text: "later"}})
		r.refresh()
		if len(r.a.n.alerts[0].Todo) != 1 {
			t.Fatal("lost an undelivered alert")
		}
		r.keys("s")
		r.form().get("ntfy").on[0] = false
		r.keys("enter")
		r.clean()
	})

	step("screens", func(r *rig) {
		t := r.T
		_ = t
		r.a.full, r.a.over = false, nil
		r.a.live.sample(r.a.n.pools)
		time.Sleep(200 * time.Millisecond)
		r.a.live.sample(r.a.n.pools)
		t.Log("\n" + r.screen())
		for _, k := range []string{"1", "3", "4", "5"} {
			r.home(k)
			t.Log("\n" + r.screen())
		}
		r.keys("w")
		t.Log("\n" + r.screen())
	})
	if os.Getenv("KEEP") != "" {
		return
	}

	step("delete, destroy, import", takeDown)
}

func takeDown(r *rig) {
	t := r.T
	r.home("4")
	r.sel(pShares, "vm-a")
	r.keys("d", "'vm-a", "enter")
	r.clean()
	r.sh("zpool export tank && sleep 1")
	r.home("1")
	if len(r.a.n.lost) != 1 {
		t.Fatal("missing pool not noticed")
	}
	r.keys("i", "enter", "enter")
	r.clean()
	if r.a.n.pool("tank") == nil {
		t.Fatal("not imported")
	}
	r.keys("x", "enter", "enter")
	if r.a.n.pool("tank") == nil {
		t.Fatal("destroyed without the name")
	}
	r.keys("'tank", "enter")
	r.clean()
	if len(r.a.n.pools) != 0 || len(r.a.n.shares) != 0 || len(r.a.n.cfg.Pools) != 0 {
		t.Fatal("something left behind")
	}
	for _, d := range r.a.n.disks {
		if d.serial == "RIG0002" && d.holds != "" { // pulled out earlier, so it still has its old copy
			r.home("3")
			r.sel(pDisks, "RIG0002")
			r.keys("x", "'"+d.dev, "enter")
			r.clean()
			d = r.bySerial("RIG0002")
		}
		if s := d.status(); strings.HasPrefix(d.serial, "RIG") && s != "UNUSED" {
			t.Fatalf("%s %s %s", d.serial, s, d.holds)
		}
	}
	r.sh("! systemctl is-active smbd")
	r.home("4")
	for range 2 {
		r.keys("p", "enter", "down", "enter", "enter")
		r.clean()
	}
	if len(r.a.n.cfg.People) != 0 {
		t.Fatal("people left")
	}
	r.fails("id kid")
}

// The next two run on either side of a dead network, so each stands alone.
func netTo(t *testing.T, addr string) *rig {
	r := setup(t)
	r.a.press("esc", "")
	r.a.push(r.a.system())
	f := r.form()
	f.get("Network").sel, f.get("Address").text = 0, addr
	if f.get("DNS").text == "" {
		f.get("DNS").text = "10.0.2.3"
	}
	r.keys("enter", "enter")
	if _, ok := r.a.over[len(r.a.over)-1].(*NetCheck); !ok {
		t.Fatalf("no question:\n%s", r.screen())
	}
	return r
}

func TestRigNetMove(t *testing.T) { netTo(t, "10.0.2.99/24") } // then nobody answers

func TestRigNetKeep(t *testing.T) {
	r := netTo(t, "10.0.2.15/24")
	r = &rig{t, newApp(collect())} // as if logging in again
	r.refresh()
	if _, ok := r.a.over[0].(*NetCheck); !ok {
		t.Fatal("not asked again after logging back in")
	}
	r.keys("enter")
	if pending() != nil || r.a.n.net4.DHCP {
		t.Fatal(r.a.n.net4)
	}
}
