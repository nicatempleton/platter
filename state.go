package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Everything the screens draw. collect.go fills it from the running system;
// nothing in here is remembered between refreshes except the graphs.

type Disk struct {
	dev, bay, model, serial, pool string
	id                            string // /dev/disk/by-id/...
	path                          string // /dev/sda
	tran                          string
	bytes                         float64
	tb                            float64
	ssd                           bool
	busy                          float64
	h                             *Health // nil until the first health check
	zr, zw, zc                    int
	zstate                        string // what ZFS says about it, "" when not in a pool
	guid                          string
	zpath                         string // the path ZFS knows it by
	vdev                          string
	filling                       bool   // does not have all its data yet
	stale                         bool   // filling, and no other disk stands in for it
	covered                       bool   // dead, but a spare does its work
	role                          string // log, cache, spare or standing in, for disks that hold no part of the pool
	missing                       bool   // ZFS expects it but it is not there
	holds                         string // why it cannot be used: system, or what is on it
	system                        bool   // the running system lives here
	blink                         bool
}

func (d *Disk) failed() bool {
	switch d.zstate {
	case "", "ONLINE", "DEGRADED", "AVAIL":
		return d.missing
	}
	return true
}

func (d *Disk) smart() bool { return d.h != nil && d.h.Smart }

func (d *Disk) status() string {
	switch {
	case d.failed():
		return "FAILED"
	case d.zstate == "DEGRADED" || d.zr+d.zw+d.zc > 0:
		return "WARN"
	case d.h != nil && d.h.trouble():
		return "WARN"
	case d.system:
		return "SYSTEM"
	case d.role == "spare":
		return "SPARE"
	case d.pool != "":
		return "OK"
	case d.holds != "":
		return "HAS DATA"
	}
	return "UNUSED"
}

// heat is 0 for cool and 1 for too hot. SSDs run warmer than spinning disks.
func (d *Disk) heat() float64 {
	if d.h == nil {
		return 0
	}
	if d.ssd {
		return (d.h.Temp - 35) / 40
	}
	return (d.h.Temp - 28) / 20
}

func (d *Disk) size() string { return diskSize(d.bytes) }

func diskSize(b float64) string {
	if b >= 1e12 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", b/1e12), ".0") + "TB"
	}
	return fmt.Sprintf("%.0fGB", b/1e9)
}

type Job struct {
	kind string // scrub, resilver, expand
	pct  float64
	left time.Duration // zero when unknown
}

func (j *Job) String() string {
	if j.left <= 0 {
		return fmt.Sprintf("%.0f%%", j.pct*100)
	}
	m := int(j.left.Minutes())
	switch {
	case m >= 60:
		return fmt.Sprintf("%.0f%%, %dh %02dm left", j.pct*100, m/60, m%60)
	case m >= 1:
		return fmt.Sprintf("%.0f%%, %dm left", j.pct*100, m)
	}
	return fmt.Sprintf("%.0f%%, under a minute left", j.pct*100)
}

type Vdev struct {
	name, kind, state string
	class             string
	disks             []*Disk
}

// spare is how many more disks this group can lose. A disk that is still being
// filled protects nothing yet.
func (v *Vdev) spare() int {
	n := 0
	switch {
	case v.kind == "mirror":
		for _, d := range v.disks {
			if !d.failed() && !d.filling {
				n++
			}
		}
		return n - 1
	case strings.HasPrefix(v.name, "raidz1"):
		n = 1
	case strings.HasPrefix(v.name, "raidz2"):
		n = 2
	case strings.HasPrefix(v.name, "raidz3"):
		n = 3
	}
	for _, d := range v.disks {
		if d.failed() && !d.covered || d.stale {
			n--
		}
	}
	return n
}

type Pool struct {
	name, state string
	size, used  float64 // TiB
	vdevs       []*Vdev
	job         *Job
	lastScrub   time.Time
	scrubErrs   int
	errors      int
	guid        string
	scan        string // identifies the last finished scan
	scanKind    string
	ashift      string
}

func (p *Pool) data() (o []*Vdev) {
	for _, v := range p.vdevs {
		if v.class == "" || v.class == "normal" {
			o = append(o, v)
		}
	}
	return
}

// vital are the groups the pool cannot live without.
func (p *Pool) vital() (o []*Vdev) {
	for _, v := range p.vdevs {
		if v.class != "log" && v.class != "cache" && v.class != "spare" {
			o = append(o, v)
		}
	}
	return
}

func (p *Pool) layout() string {
	d := p.data()
	if len(d) == 0 {
		return ""
	}
	k := strings.SplitN(d[0].name, "-", 2)[0]
	if d[0].kind == "disk" || d[0].kind == "file" {
		k = "single"
		if len(d) > 1 {
			return fmt.Sprintf("%d disks, no copies", len(d))
		}
	}
	if len(d) > 1 {
		return fmt.Sprintf("%dx %s", len(d), k)
	}
	return k
}

func (p *Pool) spare() int {
	n := 99
	for _, v := range p.vital() {
		n = min(n, v.spare())
	}
	if n == 99 {
		return 0
	}
	if p.job != nil && p.job.kind == "resilver" && n > 0 {
		for _, d := range p.members() {
			if d.filling {
				return n
			}
		}
		return n - 1 // it has only just begun, ZFS does not say yet which disk it fills
	}
	return n
}

func (p *Pool) members() (o []*Disk) {
	for _, v := range p.vdevs {
		o = append(o, v.disks...)
	}
	return
}

func (p *Pool) free() float64 { return math.Max(0, p.size-p.used) }
func (p *Pool) full() float64 {
	if p.size <= 0 {
		return 0
	}
	return p.used / p.size
}

const (
	accNone = iota
	accRead
	accWrite
)

// Client is a machine using a share. Platter can see the connection, not what
// runs on the other end, so a Proxmox host shows up but its VMs do not.
type Client struct {
	host, ip, proto, doing string
	busy                   bool
}

// addr is empty when the address already stands in for a missing name.
func (c Client) addr() string {
	if c.host == c.ip {
		return ""
	}
	return c.ip
}

type Share struct {
	name, path, pool string
	block            bool
	cfg              *ShareCfg // nil when Platter has no settings for it
	used             float64   // TiB
	sizeG            float64   // GiB, volumes only
	limitG           float64   // GiB, 0 when it may use the whole pool
	mount            string
	mounted          bool
	origin           string // the snapshot it was opened from
	live             bool   // iSCSI target exists in the kernel
	missing          bool   // in the settings but not on any pool
	clients          []Client
}

// c never returns nil, so the screens can read settings without checking.
// defaults turns on the usual snapshots for something Platter starts to look after.
func (c *ShareCfg) defaults() { c.Hourly, c.Daily, c.Weekly, c.Monthly = 24, 14, 8, 6 }

const defaultsText = "24 hourly, 14 daily, 8 weekly and 6 monthly"

func (s *Share) c() ShareCfg {
	if s.cfg == nil {
		return ShareCfg{Name: s.name}
	}
	return *s.cfg
}

func (s *Share) kinds() string {
	if s.missing {
		return "missing"
	}
	c := s.c()
	if s.block {
		if c.Target == "" {
			return "off"
		}
		return "iSCSI"
	}
	var k []string
	if c.SMB {
		k = append(k, "SMB")
	}
	if c.NFS {
		k = append(k, "NFS")
	}
	if len(k) == 0 {
		return "off"
	}
	return strings.Join(k, " ")
}

type Snap struct {
	name string // the part after @
	kind string
	at   time.Time
	used float64 // TiB
}

type NAS struct {
	host   string
	cfg    *Config
	cfgErr string
	disks  []*Disk
	pools  []*Pool
	shares []*Share
	snaps  map[string][]Snap // by dataset, newest first
	alerts []*Alert
	net4   Net
	iface  string
	links  []*Link
	up     time.Duration
	on     map[string]bool // smb, nfs, iscsi
	lost   []string        // expected pools that are not here
	drift  []string        // files that no longer match what Platter wrote
	err    string          // trouble reading the system
	blind  string          // why the pools could not be read, which is not the same as having none
	nested map[string]int  // ZFS folders inside the ones shown, by the one shown
	opened map[string]bool // snapshots that something was opened from
	checks time.Time       // last health check
}

func (n *NAS) disk(dev string) *Disk {
	for _, d := range n.disks {
		if d.dev == dev {
			return d
		}
	}
	return nil
}
func (n *NAS) pool(name string) *Pool {
	for _, p := range n.pools {
		if p.name == name {
			return p
		}
	}
	return nil
}
func (n *NAS) share(name string) *Share {
	for _, s := range n.shares {
		if s.name == name {
			return s
		}
	}
	return nil
}
func (n *NAS) byPath(path string) *Share {
	for _, s := range n.shares {
		if s.path == path {
			return s
		}
	}
	return nil
}
func (n *NAS) onPool(p string) (o []*Share) {
	for _, s := range n.shares {
		if s.pool == p {
			o = append(o, s)
		}
	}
	return
}
func (n *NAS) open() (c int) {
	for _, a := range n.alerts {
		if !a.Acked && a.Sev != "info" {
			c++
		}
	}
	return
}

// siblingLat is the average response time of the other disks in the pool.
func (n *NAS) siblingLat(d *Disk) (float64, bool) {
	t, c := 0.0, 0.0
	for _, o := range n.disks {
		if o != d && o.pool == d.pool && d.pool != "" && !o.failed() && o.h != nil && o.h.Lat > 0 {
			t += o.h.Lat
			c++
		}
	}
	if c == 0 {
		return 0, false
	}
	return t / c, true
}

// usable estimates TiB of usable space for a set of disks in a layout.
func usable(layout string, disks []*Disk) float64 {
	if len(disks) == 0 {
		return 0
	}
	small, sum := math.Inf(1), 0.0
	for _, d := range disks {
		small = math.Min(small, d.bytes)
		sum += d.bytes
	}
	const tib = 1 << 40
	if layout == "single" {
		return sum / tib * .965
	}
	parity := map[string]int{"mirror": len(disks) - 1, "raidz1": 1, "raidz2": 2, "raidz3": 3}[layout]
	return math.Max(0, float64(len(disks)-parity)) * small / tib * .965
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }
func last(s []float64) float64 {
	if len(s) == 0 {
		return 0
	}
	return s[len(s)-1]
}
func push(s []float64, v float64) []float64 {
	s = append(s, v)
	if len(s) > 1200 {
		s = s[len(s)-1200:]
	}
	return s
}

// size formats TiB.
func size(t float64) string {
	switch {
	case t >= 1:
		return fmt.Sprintf("%.1fT", t)
	case t*1024 >= 10:
		return fmt.Sprintf("%.0fG", t*1024)
	case t*1024 >= 1:
		return fmt.Sprintf("%.1fG", t*1024)
	case t*1024*1024 >= 1:
		return fmt.Sprintf("%.0fM", t*1024*1024)
	case t > 0:
		return "<1M"
	}
	return "0"
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case t.IsZero():
		return "never"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func uptime(d time.Duration) string {
	switch h := int(d.Hours()); {
	case h >= 48:
		return fmt.Sprintf("up %d days", h/24)
	case h >= 1:
		return fmt.Sprintf("up %d hours", h)
	}
	return fmt.Sprintf("up %d min", int(d.Minutes()))
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// machines returns the distinct hosts connected to a set of shares.
func machines(shares []*Share) (o []string) {
	seen := map[string]bool{}
	for _, s := range shares {
		for _, c := range s.clients {
			if !seen[c.host] {
				seen[c.host] = true
				o = append(o, c.host)
			}
		}
	}
	sort.Strings(o)
	return
}

// Live is the fast-moving part: throughput, load and how busy each disk is.
type Live struct {
	rd, wr, net []float64 // MB/s, MB/s, Gb/s
	cpu, mem    float64
	busy        map[string]float64

	at             time.Time
	nr, nw, nn     float64
	cpuAll, cpuOff float64
	ticks          map[string]float64
}
