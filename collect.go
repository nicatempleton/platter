package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- What zpool status and lsblk report ----

type zVdev struct {
	Name  string            `json:"name"`
	Type  string            `json:"vdev_type"`
	Class string            `json:"class"`
	State string            `json:"state"`
	Path  string            `json:"path"`
	GUID  json.Number       `json:"guid"`
	R     json.Number       `json:"read_errors"`
	W     json.Number       `json:"write_errors"`
	C     json.Number       `json:"checksum_errors"`
	Done  json.Number       `json:"scan_processed"` // what a resilver wrote to it
	Kids  map[string]*zVdev `json:"vdevs"`
}

type zPool struct {
	Name   string            `json:"name"`
	State  string            `json:"state"`
	GUID   json.Number       `json:"pool_guid"`
	Errors json.Number       `json:"error_count"`
	Vdevs  map[string]*zVdev `json:"vdevs"`
	Logs   map[string]*zVdev `json:"logs"`
	Cache  map[string]*zVdev `json:"l2cache"`
	Spares map[string]*zVdev `json:"spares"`
	Scan   *struct {
		Func   string      `json:"function"`
		State  string      `json:"state"`
		Start  json.Number `json:"start_time"`
		End    json.Number `json:"end_time"`
		Total  json.Number `json:"to_examine"`
		Skip   json.Number `json:"skipped"`
		Issued json.Number `json:"issued"`
		Errors json.Number `json:"errors"`
	} `json:"scan_stats"`
	Expand *struct {
		State string      `json:"state"`
		Start json.Number `json:"start_time"`
		Total json.Number `json:"to_reflow"`
		Done  json.Number `json:"reflowed"`
	} `json:"raidz_expand_stats"`
}

func num(j json.Number) float64 { f, _ := strconv.ParseFloat(string(j), 64); return f }
func atof(s string) float64     { f, _ := strconv.ParseFloat(s, 64); return f }

type blk struct {
	Name   string   `json:"name"`
	Path   string   `json:"path"`
	Type   string   `json:"type"`
	Size   float64  `json:"size"`
	Model  string   `json:"model"`
	Serial string   `json:"serial"`
	Rota   bool     `json:"rota"`
	RO     bool     `json:"ro"`
	Tran   string   `json:"tran"`
	FS     string   `json:"fstype"`
	Label  string   `json:"label"`
	PT     string   `json:"pttype"`
	Mounts []string `json:"mountpoints"`
	Kids   []blk    `json:"children"`
}

const tib = 1 << 40

func collect() *NAS {
	n := &NAS{on: map[string]bool{}, snaps: map[string][]Snap{}}
	n.host, _ = os.Hostname()
	var err error
	if n.cfg, err = loadConfig(); err != nil {
		n.cfgErr = err.Error()
	}
	if f := strings.Fields(readStr("/proc/uptime")); len(f) > 0 {
		n.up = time.Duration(atof(f[0])) * time.Second
	}
	health := loadHealth()
	n.checks = health.At
	n.readDisks(health)
	if e := n.readPools(health); e != nil {
		n.blind = e.Error()
		if n.err == "" {
			n.err = n.blind
		}
	}
	if e := n.readShares(); e != nil && n.err == "" {
		n.err = e.Error()
	}
	n.readClients()
	n.alerts = loadAlerts()
	n.readNet()
	n.on["smb"] = exists("/run/samba/smbd.pid") || active("smbd")
	n.on["nfs"] = strings.TrimSpace(readStr("/proc/fs/nfsd/threads")) > "0"
	n.on["iscsi"] = len(glob("/sys/kernel/config/target/iscsi/iqn.*")) > 0
	for _, p := range n.cfg.Pools {
		if n.pool(p) == nil && n.blind == "" {
			n.lost = append(n.lost, p)
		}
	}
	n.drift = drift(n.cfg)
	return n
}

func glob(p string) []string { m, _ := filepath.Glob(p); return m }

func active(unit string) bool {
	_, err := read("systemctl", "is-active", "--quiet", unit)
	return err == nil
}

// bestID maps kernel names to the most readable stable name for each disk.
func bestID() map[string]string {
	rank := func(s string) int {
		for i, p := range []string{"ata-", "nvme-eui.", "nvme-nvme.", "nvme-", "scsi-S", "scsi-3", "wwn-", "scsi-", "virtio-", "usb-"} {
			if strings.HasPrefix(s, p) {
				if strings.HasPrefix(p, "nvme-e") || strings.HasPrefix(p, "nvme-n") {
					return 9 // valid, but unreadable
				}
				return i
			}
		}
		return 20
	}
	o := map[string]string{}
	pick := func(dir string) {
		links := glob(dir + "/*")
		sort.Slice(links, func(i, j int) bool {
			a, b := filepath.Base(links[i]), filepath.Base(links[j])
			if rank(a) != rank(b) {
				return rank(a) < rank(b)
			}
			return a < b
		})
		for _, l := range links {
			t, err := filepath.EvalSymlinks(l)
			if err != nil || strings.Contains(filepath.Base(l), "-part") {
				continue
			}
			if k := filepath.Base(t); o[k] == "" {
				o[k] = l
			}
		}
	}
	pick("/dev/disk/by-id")
	pick("/dev/disk/by-path") // only for disks without a serial number
	return o
}

// holds says what is on a disk, or "" when it is blank.
func (b blk) holds() (what string, system bool) {
	var walk func(b blk)
	seen := map[string]bool{}
	var parts []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			parts = append(parts, s)
		}
	}
	walk = func(b blk) {
		for _, m := range b.Mounts {
			if m != "" {
				system = true
				add("mounted on " + m)
			}
		}
		if b.FS != "" {
			s := b.FS
			if s == "zfs_member" {
				s = "a ZFS pool"
				if b.Label != "" {
					s += " called " + b.Label
				}
			}
			add(s)
		}
		for _, k := range b.Kids {
			walk(k)
		}
	}
	walk(b)
	if len(parts) == 0 && len(b.Kids) > 0 {
		add(count(len(b.Kids), "partition", "partitions"))
	}
	if len(parts) == 0 && b.PT != "" {
		add("an empty partition table")
	}
	if b.RO {
		add("read-only")
	}
	return strings.Join(parts, ", "), system
}

func lsblk(dev ...string) ([]blk, error) {
	out, err := read(append([]string{"lsblk", "-J", "-b", "-o", "NAME,PATH,TYPE,SIZE,MODEL,SERIAL,ROTA,RO,TRAN,FSTYPE,LABEL,PTTYPE,MOUNTPOINTS"}, dev...)...)
	if err != nil {
		return nil, err
	}
	var v struct {
		Devs []blk `json:"blockdevices"`
	}
	return v.Devs, json.Unmarshal(out, &v)
}

func (n *NAS) readDisks(h *HealthFile) {
	devs, err := lsblk()
	if err != nil {
		n.err = "lsblk: " + err.Error()
		return
	}
	ids := bestID()
	for _, b := range devs {
		if b.Type != "disk" || b.Size == 0 || strings.HasPrefix(b.Name, "zd") || strings.HasPrefix(b.Name, "zram") ||
			strings.HasPrefix(b.Name, "nbd") || strings.HasPrefix(b.Name, "loop") || strings.HasPrefix(b.Name, "fd") {
			continue
		}
		d := &Disk{dev: b.Name, path: b.Path, id: ids[b.Name], model: strings.TrimSpace(b.Model), serial: strings.TrimSpace(b.Serial),
			bytes: b.Size, tb: b.Size / 1e12, ssd: !b.Rota, tran: b.Tran}
		if d.id == "" {
			d.id = b.Path
		}
		if d.model == "" {
			d.model = "disk"
		}
		d.bay, d.blink = bay(b.Name)
		d.holds, d.system = b.holds()
		d.h = h.Disks[d.key()]
		n.disks = append(n.disks, d)
	}
	sort.Slice(n.disks, func(i, j int) bool { return devLess(n.disks[i].dev, n.disks[j].dev) })
}

func devLess(a, b string) bool {
	if len(a) != len(b) && strings.HasPrefix(a, "sd") && strings.HasPrefix(b, "sd") {
		return len(a) < len(b)
	}
	return a < b
}

// key names a disk in the health file. It must not change between boots.
func (d *Disk) key() string {
	if d.serial != "" {
		return d.serial
	}
	return filepath.Base(d.id)
}

// bay finds the slot and light of a disk in an enclosure that has them.
func bay(dev string) (string, bool) {
	for _, p := range glob("/sys/class/enclosure/*/*/device/block/" + dev) {
		slot := filepath.Dir(filepath.Dir(filepath.Dir(p)))
		return filepath.Base(slot), readStr(slot+"/locate") == "1"
	}
	return "", false
}

func bayLight(dev string) string {
	for _, p := range glob("/sys/class/enclosure/*/*/device/block/" + dev) {
		if l := filepath.Dir(filepath.Dir(filepath.Dir(p))) + "/locate"; exists(l) {
			return l
		}
	}
	return ""
}

var partSuffix = regexp.MustCompile(`-part\d+$`)
var devPart = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|nvme\d+n\d+|mmcblk\d+)p?\d*$`)

func (n *NAS) findDisk(path string) *Disk {
	if t, err := filepath.EvalSymlinks(path); err == nil {
		if m := devPart.FindStringSubmatch(filepath.Base(t)); m != nil {
			return n.disk(m[1])
		}
		return n.disk(filepath.Base(t))
	}
	return nil
}

func (n *NAS) readPools(h *HealthFile) error {
	if !exists("/sys/module/zfs") {
		return fmt.Errorf("ZFS is not loaded")
	}
	out, err := read("zpool", "status", "-j", "--json-int", "-P")
	if err != nil {
		return fmt.Errorf("zpool status: %w", err)
	}
	zs, err := parseStatus(out)
	if err != nil {
		return err
	}
	for _, z := range zs {
		p := &Pool{name: z.Name, state: z.State, guid: string(z.GUID), errors: int(num(z.Errors))}
		resilver := z.Scan != nil && z.Scan.State == "SCANNING" && z.Scan.Func == "RESILVER"
		add := func(v *zVdev, class string) {
			g := &Vdev{name: v.Name, kind: v.Type, state: v.State, class: class}
			var walk func(v *zVdev, filling bool)
			walk = func(v *zVdev, filling bool) {
				if len(v.Kids) > 0 {
					ks := kids(v.Kids)
					fresh := -1 // the one that takes over
					if v.Type == "replacing" || v.Type == "spare" {
						fresh = len(ks) - 1
						for i, k := range ks {
							if num(k.Done) > 0 || k.Class == "spare" {
								fresh = i
							}
						}
					}
					from := len(g.disks)
					for i, k := range ks {
						// A spare that has everything stays on until the dead disk is replaced.
						walk(k, i == fresh && (v.Type == "replacing" || resilver) || filling && fresh < 0)
					}
					if now := g.disks[from:]; v.Type == "spare" {
						for _, d := range now {
							d.covered = d.failed() && len(now) > 1
						}
						for _, d := range now {
							if d.covered {
								for _, o := range now {
									d.covered = d.covered && (o == d || !o.failed() && !o.filling)
								}
							}
						}
					}
					return
				}
				d := n.findDisk(v.Path)
				if class == "spare" && v.State == "INUSE" {
					return // it is in the list already, at the place where it helps out
				}
				if d == nil || d.pool != "" {
					d = &Disk{missing: true, dev: "gone", id: partSuffix.ReplaceAllString(v.Path, "")}
					if d.id == "" {
						d.id = v.Name
					}
					d.model, d.path = filepath.Base(d.id), d.id
					for k, x := range h.Disks {
						if x.ID == d.id {
							d.h, d.serial, d.model, d.bay, d.bytes = x, k, x.Model, x.Bay, x.Bytes
							d.dev = "was " + x.Dev
						}
					}
					n.disks = append(n.disks, d)
				}
				d.pool, d.vdev, d.zstate, d.guid, d.zpath = z.Name, g.name, v.State, string(v.GUID), v.Path
				d.zr, d.zw, d.zc = int(num(v.R)), int(num(v.W)), int(num(v.C))
				d.stale = !filling && resilver && num(v.Done) > 0
				d.filling, d.holds, d.role = filling || d.stale, "", class
				switch {
				case v.Class == "spare" && class != "spare":
					d.role = "standing in"
				case class != "log" && class != "cache" && class != "spare":
					d.role = "" // it holds data
				}
				g.disks = append(g.disks, d)
			}
			walk(v, false)
			if len(g.disks) > 0 {
				p.vdevs = append(p.vdevs, g)
			}
		}
		for _, root := range z.Vdevs {
			for _, v := range kids(root.Kids) {
				add(v, v.Class)
			}
		}
		for _, x := range []struct {
			class string
			m     map[string]*zVdev
		}{{"log", z.Logs}, {"cache", z.Cache}, {"spare", z.Spares}} {
			for _, v := range kids(x.m) {
				add(v, x.class)
			}
		}
		if s := z.Scan; s != nil {
			kind := strings.ToLower(s.Func)
			if s.State == "SCANNING" {
				p.job = progress(kind, num(s.Issued), num(s.Total)-num(s.Skip), num(s.Start))
			} else if s.State == "FINISHED" {
				p.scan, p.scanKind = fmt.Sprintf("%s-%s", kind, s.End), kind
				p.scrubErrs = int(num(s.Errors))
				if kind == "scrub" {
					p.lastScrub = time.Unix(int64(num(s.End)), 0)
				}
			}
		}
		if e := z.Expand; e != nil && e.State == "SCANNING" {
			p.job = progress("expand", num(e.Done), num(e.Total), num(e.Start))
		}
		n.pools = append(n.pools, p)
	}
	sort.Slice(n.pools, func(i, j int) bool { return n.pools[i].name < n.pools[j].name })
	return nil
}

func parseStatus(out []byte) ([]*zPool, error) {
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, nil
	}
	var v struct {
		Pools map[string]*zPool `json:"pools"`
	}
	d := json.NewDecoder(strings.NewReader(string(out)))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, fmt.Errorf("could not read zpool status: %w", err)
	}
	var o []*zPool
	for _, p := range v.Pools {
		o = append(o, p)
	}
	return o, nil
}

// kids puts vdevs in a steady order; JSON objects have none.
func kids(m map[string]*zVdev) (o []*zVdev) {
	for _, v := range m {
		o = append(o, v)
	}
	sort.Slice(o, func(i, j int) bool {
		if len(o[i].Name) != len(o[j].Name) && len(o[i].Kids) > 0 {
			return len(o[i].Name) < len(o[j].Name)
		}
		return o[i].Name < o[j].Name
	})
	return
}

func progress(kind string, done, total, start float64) *Job {
	j := &Job{kind: kind}
	if total > 0 {
		j.pct = clamp(done/total, 0, 1)
	}
	if el := float64(time.Now().Unix()) - start; j.pct > .01 && el > 5 {
		j.left = time.Duration(el*(1-j.pct)/j.pct) * time.Second
	}
	return j
}

func zfsList(kinds string) ([][]string, error) {
	out, err := read("zfs", "list", "-Hp", "-t", kinds, "-o", "name,type,used,avail,volsize,mountpoint,mounted,origin,creation,refquota")
	if err != nil {
		if strings.Contains(err.Error(), "no datasets available") {
			return nil, nil
		}
		return nil, fmt.Errorf("zfs list: %w", err)
	}
	var o [][]string
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Split(l, "\t"); len(f) == 10 {
			o = append(o, f)
		}
	}
	return o, nil
}

var ourSnap = regexp.MustCompile(`^(hourly|daily|weekly|monthly|manual)-\d{8}-\d{4}$`)

func (n *NAS) readShares() error {
	rows, err := zfsList("filesystem,volume,snapshot")
	seen := map[string]bool{}
	n.cfg.mounts = map[string]string{}
	n.nested, n.opened = map[string]int{}, map[string]bool{}
	names := map[string]bool{}
	for _, c := range n.cfg.Shares {
		names[c.Name] = true
	}
	for _, f := range rows {
		name, kind := f[0], f[1]
		pool, rest, _ := strings.Cut(name, "/")
		if kind == "snapshot" {
			ds, sn, _ := strings.Cut(name, "@")
			s := Snap{name: sn, kind: "other", at: time.Unix(int64(atof(f[8])), 0), used: atof(f[2]) / tib}
			if m := ourSnap.FindStringSubmatch(sn); m != nil {
				s.kind = m[1]
			}
			n.snaps[ds] = append(n.snaps[ds], s)
			continue
		}
		if rest == "" {
			if p := n.pool(pool); p != nil {
				p.used = atof(f[2]) / tib
				p.size = p.used + atof(f[3])/tib
			}
			continue
		}
		if f[7] != "-" {
			n.opened[f[7]] = true
		}
		for i := range name {
			if name[i] == '/' && i > len(pool) {
				n.nested[name[:i]]++
			}
		}
		c := n.cfg.Shares[name]
		if c == nil && name == n.cfg.Homes {
			continue // only there to hold the home folders
		}
		if c == nil && (strings.Contains(rest, "/") || strings.HasPrefix(rest, ".") || strings.HasPrefix(rest, "ix-")) {
			continue // nested or somebody else's housekeeping
		}
		s := &Share{name: rest, path: name, pool: pool, block: kind == "volume", cfg: c, used: atof(f[2]) / tib,
			mount: f[5], mounted: f[6] == "yes", limitG: atof(f[9]) / (1 << 30)}
		if f[7] != "-" {
			s.origin = f[7]
		}
		if s.block {
			s.sizeG = atof(f[4]) / (1 << 30)
		}
		if c != nil {
			s.name = c.Name
		} else if names[rest] || n.share(rest) != nil {
			s.name = pool + "-" + rest
		}
		seen[name] = true
		if !s.block && strings.HasPrefix(s.mount, "/") {
			n.cfg.mounts[name] = s.mount
		}
		n.shares = append(n.shares, s)
	}
	for _, p := range n.cfg.paths() {
		if !seen[p] {
			c := n.cfg.Shares[p]
			pool, _, _ := strings.Cut(p, "/")
			n.shares = append(n.shares, &Share{name: c.Name, path: p, pool: pool, block: c.Target != "", cfg: c, missing: true})
		}
	}
	sort.Slice(n.shares, func(i, j int) bool { return n.shares[i].path < n.shares[j].path })
	for _, l := range n.snaps {
		sort.SliceStable(l, func(i, j int) bool { return l[i].at.After(l[j].at) })
	}
	return err
}

// ---- Who is connected ----

func (n *NAS) readClients() {
	if n.cfg.any(hasSMB) {
		n.smbClients()
	}
	if n.cfg.any(hasNFS) {
		n.nfsClients()
	}
	for _, s := range n.shares {
		if s.block && s.c().Target != "" {
			s.live, s.clients = iscsiClients(s.c().Target)
		}
	}
}

func (n *NAS) smbClients() {
	out, err := read("smbstatus", "-j")
	if err != nil {
		return
	}
	var v struct {
		Sessions map[string]struct {
			User string `json:"username"`
			Host string `json:"hostname"`
			Mach string `json:"remote_machine"`
		} `json:"sessions"`
		Tcons map[string]struct {
			Service string `json:"service"`
			Session string `json:"session_id"`
			Machine string `json:"machine"`
		} `json:"tcons"`
		Files map[string]struct {
			Dir string `json:"service_path"`
		} `json:"open_files"`
	}
	if json.Unmarshal(out, &v) != nil {
		return
	}
	files := map[string]int{}
	for _, f := range v.Files {
		files[f.Dir]++
	}
	for _, t := range v.Tcons {
		s := n.share(t.Service)
		if s == nil {
			continue
		}
		c := Client{host: t.Machine, ip: t.Machine, proto: "SMB", doing: "idle"}
		if x, ok := v.Sessions[t.Session]; ok {
			c.doing = "as " + x.User
			if h, _, ok := strings.Cut(strings.TrimPrefix(x.Host, "ipv4:"), ":"); ok {
				c.ip = h
			}
		}
		if k := files[s.mount]; k > 0 {
			c.doing += ", " + count(k, "file open here", "files open here")
			c.busy = true
		}
		s.clients = append(s.clients, c)
	}
	for _, s := range n.shares {
		sort.Slice(s.clients, func(i, j int) bool {
			return s.clients[i].host+s.clients[i].doing < s.clients[j].host+s.clients[j].doing
		})
	}
}

var nfsAddr = regexp.MustCompile(`(?m)^address: "\[?([^"\]]+)\]?:\d+"`)
var nfsName = regexp.MustCompile(`(?m)^name: "Linux NFSv[\d.]+ ([^"\s/]+)`)

// nfsClients lists NFS 4 clients. The kernel knows who is connected but not
// which folder they mounted, so each shows under every share it may use.
func (n *NAS) nfsClients() {
	for _, f := range glob("/proc/fs/nfsd/clients/*/info") {
		b := readStr(f)
		m := nfsAddr.FindStringSubmatch(b)
		if m == nil {
			continue
		}
		c := Client{host: m[1], ip: m[1], proto: "NFS", doing: "connected, may be using this"}
		if h := nfsName.FindStringSubmatch(b); h != nil {
			c.host = h[1]
		}
		for _, s := range n.shares {
			if s.c().NFS && nfsAllows(s.c().NFSNet, m[1]) {
				s.clients = append(s.clients, c)
			}
		}
	}
}

func nfsAllows(list, ip string) bool {
	a := net.ParseIP(ip)
	for _, w := range splitList(list) {
		if _, nw, err := net.ParseCIDR(w); err == nil && nw.Contains(a) {
			return true
		}
		if w == ip || w == "*" {
			return true
		}
		if x := net.ParseIP(w); x == nil && !strings.Contains(w, "/") {
			return true // a host name; assume it matches
		}
	}
	return false
}

func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' })
}

var liName = regexp.MustCompile(`InitiatorName: (\S+)`)
var liAddr = regexp.MustCompile(`(?m)^\s*\S*\s*Address\s+\[?([0-9a-fA-F.:]+?)\]?(?::\d+)?\s+TCP`)

func iscsiClients(target string) (live bool, o []Client) {
	base := "/sys/kernel/config/target/iscsi/" + target
	if !exists(base) {
		return false, nil
	}
	for _, f := range glob(base + "/tpgt_1/acls/*/info") {
		b := readStr(f)
		if strings.HasPrefix(b, "No active") || b == "" {
			continue
		}
		c := Client{host: filepath.Base(filepath.Dir(f)), proto: "iSCSI", doing: "disk attached", busy: true}
		if i := strings.LastIndex(c.host, ":"); i > 0 {
			c.host = c.host[i+1:]
		}
		if m := liAddr.FindStringSubmatch(b); m != nil {
			c.ip = m[1]
		}
		o = append(o, c)
	}
	return true, o
}

// ---- Fast counters, read once a second ----

func (l *Live) sample(pools []*Pool) {
	now := time.Now()
	el := now.Sub(l.at).Seconds()
	var r, w float64
	for _, p := range pools {
		for _, f := range glob("/proc/spl/kstat/zfs/" + p.name + "/objset-*") {
			for _, ln := range strings.Split(readStr(f), "\n") {
				if x := strings.Fields(ln); len(x) == 3 {
					switch x[0] {
					case "nread":
						r += atof(x[2])
					case "nwritten":
						w += atof(x[2])
					}
				}
			}
		}
	}
	ticks := map[string]float64{}
	for _, ln := range strings.Split(readStr("/proc/diskstats"), "\n") {
		if x := strings.Fields(ln); len(x) >= 13 {
			ticks[x[2]] = atof(x[12])
		}
	}
	nn := 0.0
	for _, ln := range strings.Split(readStr("/proc/net/dev"), "\n") {
		name, v, ok := strings.Cut(ln, ":")
		if x := strings.Fields(v); ok && len(x) >= 9 && exists("/sys/class/net/"+strings.TrimSpace(name)+"/device") {
			nn += atof(x[0]) + atof(x[8])
		}
	}
	all, off := 0.0, 0.0
	if f := strings.Fields(strings.SplitN(readStr("/proc/stat"), "\n", 2)[0]); len(f) > 8 {
		for i, x := range f[1:9] {
			all += atof(x)
			if i == 3 || i == 4 {
				off += atof(x)
			}
		}
	}
	if !l.at.IsZero() && el > .05 {
		rate := func(now, old float64) float64 { return max(0, now-old) / el }
		l.rd, l.wr = push(l.rd, rate(r, l.nr)/1e6), push(l.wr, rate(w, l.nw)/1e6)
		l.net = push(l.net, rate(nn, l.nn)*8/1e9)
		if all > l.cpuAll {
			l.cpu = clamp(100*(1-(off-l.cpuOff)/(all-l.cpuAll)), 0, 100)
		}
		l.busy = map[string]float64{}
		for k, v := range ticks {
			l.busy[k] = clamp(rate(v, l.ticks[k])/1000, 0, 1)
		}
	}
	l.at, l.nr, l.nw, l.nn, l.ticks, l.cpuAll, l.cpuOff = now, r, w, nn, ticks, all, off

	mem := map[string]float64{}
	for _, ln := range strings.Split(readStr("/proc/meminfo"), "\n") {
		if f := strings.Fields(ln); len(f) > 1 {
			mem[f[0]] = atof(f[1]) * 1024
		}
	}
	arc := 0.0
	for _, ln := range strings.Split(readStr("/proc/spl/kstat/zfs/arcstats"), "\n") {
		if f := strings.Fields(ln); len(f) == 3 && f[0] == "size" {
			arc = atof(f[2])
		}
	}
	if t := mem["MemTotal:"]; t > 0 {
		// ZFS gives its cache back when asked, so it does not count as used.
		l.mem = clamp(100*(t-mem["MemAvailable:"]-arc)/t, 0, 100)
	}
}
