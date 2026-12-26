package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// `platter check` runs from a timer every ten minutes, so disks are watched
// and alerts go out whether or not anybody has the app open.

const (
	healthPath = varDir + "/health.json"
	alertsPath = varDir + "/alerts.json"
)

type Sample struct {
	At      time.Time `json:"at"`
	Temp    float64   `json:"temp,omitempty"`
	Lat     float64   `json:"ms,omitempty"`
	Realloc int       `json:"realloc,omitempty"`
}

// Health is what is remembered about one disk between checks.
type Health struct {
	Dev, Model, ID, Bay string
	Bytes               float64
	Smart               bool // the disk reports its health at all
	Failing             bool // SMART itself says so
	Temp, Lat           float64
	Realloc, Pending    int
	Uncorr, Hours       int
	LastTest            string
	TestBad             bool
	TestPct             float64 // below zero when idle
	Days                []Sample
	IOs, Ms             float64 // counters at the last check
	Slow                int     // goes up with each check it lags its siblings, down when not
	Hot                 bool    // until it is well below the limit again
	Short, Long         time.Time
}

// reallocWeek is how many sectors were swapped out in the last seven days.
func (h *Health) reallocWeek() int {
	for _, s := range h.Days {
		if time.Since(s.At) < 7*24*time.Hour {
			return max(0, h.Realloc-s.Realloc)
		}
	}
	return 0
}

func (h *Health) trouble() bool {
	return h.Failing || h.TestBad || h.Pending > 0 || h.Uncorr > 0 || h.reallocWeek() > 0 || h.Slow >= 3
}

type HealthFile struct {
	At    time.Time
	Boot  string
	Disks map[string]*Health
	Scans map[string]string // last finished scrub or resilver per pool
	Open  map[string]string // problems already reported, so each is sent once
}

func loadHealth() *HealthFile {
	h := &HealthFile{}
	loadJSON(healthPath, h)
	if h.Disks == nil {
		h.Disks = map[string]*Health{}
	}
	if h.Scans == nil {
		h.Scans = map[string]string{}
	}
	if h.Open == nil {
		h.Open = map[string]string{}
	}
	return h
}

type smartOut struct {
	Smart *struct{ Passed bool }    `json:"smart_status"`
	Temp  struct{ Current float64 } `json:"temperature"`
	Power struct{ Hours int }       `json:"power_on_time"`
	Attrs struct {
		Table []struct {
			ID  int
			Raw struct{ Value float64 }
		}
	} `json:"ata_smart_attributes"`
	Data struct {
		Test struct {
			Status struct {
				Value  int
				String string
				Left   *float64 `json:"remaining_percent"`
			}
		} `json:"self_test"`
	} `json:"ata_smart_data"`
	Log struct {
		Std struct {
			Table []struct {
				Type   struct{ String string }
				Status struct {
					String string
					Passed bool
				}
				Hours int `json:"lifetime_hours"`
			}
		} `json:"standard"`
	} `json:"ata_smart_self_test_log"`
	NVMe *struct {
		Warn  int     `json:"critical_warning"`
		Media float64 `json:"media_errors"`
	} `json:"nvme_smart_health_information_log"`
	Grown int `json:"scsi_grown_defect_list"`
}

func (h *Health) readSmart(out []byte) {
	var v smartOut
	if json.Unmarshal(out, &v) != nil || v.Smart == nil {
		// What it said about itself still counts, because a disk that stops answering did not
		// get better. What it was doing at that moment does not.
		h.Smart, h.Hot, h.Temp, h.TestPct = false, false, 0, -1
		return
	}
	h.Smart, h.Failing = true, !v.Smart.Passed
	h.Temp, h.Hours = v.Temp.Current, v.Power.Hours
	h.Realloc, h.Pending, h.Uncorr = v.Grown, 0, 0
	for _, a := range v.Attrs.Table {
		switch a.ID {
		case 5:
			h.Realloc = int(a.Raw.Value)
		case 197:
			h.Pending = int(a.Raw.Value)
		case 198:
			h.Uncorr = int(a.Raw.Value)
		}
	}
	if v.NVMe != nil {
		h.Uncorr = int(v.NVMe.Media)
		h.Failing = h.Failing || v.NVMe.Warn != 0
	}
	h.TestPct = -1
	if l := v.Data.Test.Status.Left; l != nil && v.Data.Test.Status.Value>>4 == 15 {
		h.TestPct = clamp(1-*l/100, 0, 1)
	}
	h.LastTest, h.TestBad = "none yet", false
	if t := v.Log.Std.Table; len(t) > 0 {
		h.LastTest = strings.ToLower(t[0].Type.String + ": " + t[0].Status.String)
		if d := (h.Hours - t[0].Hours) / 24; d > 0 {
			h.LastTest += ", " + count(d, "day", "days") + " of use ago"
		}
		h.TestBad = !t[0].Status.Passed && strings.Contains(strings.ToLower(t[0].Status.String), "failure")
	}
}

func diskCounters() map[string][2]float64 {
	o := map[string][2]float64{}
	for _, ln := range strings.Split(readStr("/proc/diskstats"), "\n") {
		if x := strings.Fields(ln); len(x) >= 11 {
			o[x[2]] = [2]float64{atof(x[3]) + atof(x[7]), atof(x[6]) + atof(x[10])}
		}
	}
	return o
}

// check looks at every disk and pool, remembers what it saw and raises alerts
// for anything new.
func check() error {
	unlock, err := lock("check")
	if err != nil {
		return err
	}
	defer unlock()
	hf := loadHealth()
	n := collect()
	boot := readStr("/proc/sys/kernel/random/boot_id")
	io := diskCounters()
	for _, d := range n.disks {
		if d.missing {
			continue
		}
		h := hf.Disks[d.key()]
		if h == nil {
			h = &Health{TestPct: -1}
			hf.Disks[d.key()] = h
		}
		h.Dev, h.Model, h.ID, h.Bay, h.Bytes = d.dev, d.model, d.id, d.bay, d.bytes
		// Exit codes describe the disk, not the command, so only the output counts.
		out, _ := smartctl("-j", "-a", "-n", "standby", d.path)
		if !bytes.Contains(out, []byte("STANDBY")) {
			h.readSmart(out)
		}
		c := io[d.dev]
		if hf.Boot == boot && c[0]-h.IOs >= 50 && c[1] >= h.Ms {
			h.Lat = (c[1] - h.Ms) / (c[0] - h.IOs)
		}
		h.IOs, h.Ms = c[0], c[1]
		if len(h.Days) == 0 || time.Since(h.Days[len(h.Days)-1].At) > 11*time.Hour+55*time.Minute {
			h.Days = append(h.Days, Sample{time.Now(), h.Temp, h.Lat, h.Realloc})
			if len(h.Days) > 60 {
				h.Days = h.Days[len(h.Days)-60:]
			}
		}
		d.h = h
	}
	for _, d := range n.disks {
		if d.h == nil {
			continue
		}
		if s, ok := n.siblingLat(d); ok && d.h.Lat > 3*s && d.h.Lat > 10 {
			d.h.Slow = min(d.h.Slow+1, 6)
		} else {
			d.h.Slow = max(d.h.Slow-1, 0)
		}
		if limit := map[bool]float64{true: 70, false: 52}[d.ssd]; d.h.Temp >= limit {
			d.h.Hot = true
		} else if d.h.Temp < limit-4 {
			d.h.Hot = false // a disk that hovers at the limit is one alert, not fifty
		}
	}
	hf.Boot, hf.At = boot, time.Now()
	scheduledTests(n, time.Now())

	found := problems(n)
	var fresh []*Alert
	for k, a := range found {
		if !known(hf.Open, k) {
			fresh = append(fresh, a)
		}
	}
	fresh = append(fresh, recovered(n, hf.Open)...)
	was := hf.Open
	hf.Open = map[string]string{}
	for k, t := range was {
		if n.blind != "" && strings.HasPrefix(k, "pool-") {
			hf.Open[k] = t // nothing is known about these now
		}
	}
	for k, a := range found {
		hf.Open[k] = a.Text
	}
	for _, p := range n.pools {
		if p.scan != "" && hf.Scans[p.name] != p.scan {
			if _, had := hf.Scans[p.name]; had || time.Since(p.lastScrub) < time.Hour || p.scanKind == "resilver" {
				fresh = append(fresh, scanAlert(p))
			}
		}
		hf.Scans[p.name] = p.scan
	}
	if err := saveJSON(healthPath, hf, 0600); err != nil {
		return err
	}
	return raise(n, fresh)
}

func smartctl(argv ...string) ([]byte, error) { return read(append([]string{"smartctl"}, argv...)...) }

// recovered says which pools came back. A pool that got worse or went away also
// leaves its old alert behind, so only one that is online now counts. A disk
// that was gone for a while is still behind at that point.
func recovered(n *NAS, open map[string]string) (o []*Alert) {
	for _, p := range n.pools {
		if p.state != "ONLINE" {
			continue
		}
		for k := range open {
			if strings.HasPrefix(k, "pool-state:"+p.name+":") {
				o = append(o, &Alert{Sev: "info", Text: p.name + " is online again",
					Detail: "If a disk was away, ZFS now copies what it missed. You get a message when that is done, and until then that disk is no full backup for the others."})
				break
			}
		}
	}
	return o
}

func scanAlert(p *Pool) *Alert {
	a := &Alert{Sev: "info", Text: p.name + ": " + p.scanKind + " finished, nothing to repair", Detail: "No errors."}
	if p.scanKind == "resilver" {
		a.Text, a.Detail = p.name+": rebuild finished", "The pool has all its copies again. Check the pools screen for the state of each disk."
	}
	if p.scrubErrs > 0 {
		a.Sev, a.Text = "bad", fmt.Sprintf("%s: %s found %s it could not repair", p.name, p.scanKind, count(p.scrubErrs, "error", "errors"))
		a.Detail = "Some files may be damaged. zpool status -v " + p.name + " lists them. Restore those from a snapshot or a backup."
	}
	return a
}

// fullness warns about space. The key changes with each level, so every level
// is sent once.
func fullness(p *Pool, iscsi bool) (string, *Alert) {
	det := size(p.free()) + " left."
	if iscsi {
		det += " When it is full, machines using an iSCSI disk here get write errors."
	}
	switch f := p.full(); {
	case f >= .98:
		return "pool-full:" + p.name + ":98", &Alert{Sev: "bad", Text: p.name + " is full", Detail: det + " Delete files or old snapshots, or add disks."}
	case f >= .9:
		return "pool-full:" + p.name + ":90", &Alert{Sev: "bad", Text: p.name + " is over 90% full", Detail: det + " ZFS slows down badly as it fills. Free some space or add disks."}
	case f >= .8:
		return "pool-full:" + p.name + ":80", &Alert{Sev: "warn", Text: p.name + " is over 80% full", Detail: det}
	}
	return "", nil
}

// known says if a problem was sent before. A pool that drops from 90% to 80%
// is getting better, so the lower level is no news.
func known(open map[string]string, key string) bool {
	if open[key] != "" {
		return true
	}
	if !strings.HasPrefix(key, "pool-full:") {
		return false
	}
	at := strings.LastIndex(key, ":") + 1
	for k := range open {
		if len(k) == len(key) && k[:at] == key[:at] && k[at:] > key[at:] {
			return true
		}
	}
	return false
}

// space is the part of check that can't wait ten minutes, because a big copy
// fills a pool in less. It reads no disks, so it can run every minute. Levels
// that no longer hold are left for check to clear.
func space() error {
	unlock, err := lock("check")
	if err != nil {
		return err
	}
	defer unlock()
	hf := loadHealth()
	n := &NAS{snaps: map[string][]Snap{}}
	n.host, _ = os.Hostname()
	if n.cfg, err = loadConfig(); err != nil {
		return err
	}
	if err := errors.Join(n.readPools(hf), n.readShares()); err != nil {
		return err
	}
	var fresh []*Alert
	for _, p := range n.pools {
		if k, a := fullness(p, n.cfg.iscsiOn(p.name)); a != nil && hf.Open[k] == "" {
			if !known(hf.Open, k) {
				fresh = append(fresh, a)
			}
			hf.Open[k] = a.Text
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	if err := saveJSON(healthPath, hf, 0600); err != nil {
		return err
	}
	return raise(n, fresh)
}

// problems lists what is wrong right now. The key stays the same for as long
// as the problem lasts and changes when it gets worse.
func problems(n *NAS) map[string]*Alert {
	o := map[string]*Alert{}
	for _, p := range n.pools {
		if p.state != "ONLINE" {
			var who []string
			for _, d := range p.members() {
				if d.failed() && d.role != "cache" {
					who = append(who, d.dev+" ("+d.serial+")")
				}
			}
			det := "Open the pool to see which disk is behind it."
			dev := ""
			if len(who) > 0 {
				det = "Not working: " + strings.Join(who, ", ") + ". "
				if s := p.spare(); p.errors > 0 {
					det += "Some files are damaged. "
				} else if s > 0 {
					det += "Your files are fine and the pool can lose " + count(s, "more disk", "more disks") + ". "
				} else if s == 0 && p.job != nil && p.job.kind == "resilver" {
					det += "Your files are fine. There is no protection left until the new copy is complete. "
				} else if p.state == "DEGRADED" {
					det += "Your files are fine, but there is no protection left. "
				}
				for _, d := range p.members() {
					if d.role == "standing in" {
						det += "The spare " + d.dev + " stands in for it. "
					}
				}
				det += "Open the disk and press r to replace it."
				dev = strings.SplitN(who[0], " (", 2)[0]
			}
			if p.state == "SUSPENDED" {
				det = "Too many of its disks stopped answering at once, so ZFS paused everything on it. That is often a cable, a controller or power. Get the disks back, then open the pool and press c."
			}
			o["pool-state:"+p.name+":"+p.state] = &Alert{Sev: "bad", Text: p.name + " is " + strings.ToLower(p.state), Detail: det, Disk: dev}
		}
		if p.errors > 0 {
			o["pool-errors:"+p.name] = &Alert{Sev: "bad", Text: p.name + " has damaged data", Detail: "ZFS found errors it could not repair. zpool status -v " + p.name + " lists the files."}
		}
		if k, a := fullness(p, n.cfg.iscsiOn(p.name)); a != nil {
			o[k] = a
		}
	}
	for k, x := range n.teamTrouble() {
		o[k] = x
	}
	if n.blind != "" && len(n.cfg.Pools) > 0 {
		o["pools-blind"] = &Alert{Sev: "bad", Text: "ZFS does not answer", Detail: "The state of the pools is unknown: " + oneLine(n.blind) + ". A pool that lost its disks can do this."}
	}
	for _, p := range n.lost {
		o["pool-lost:"+p] = &Alert{Sev: "bad", Text: p + " did not come up", Detail: "Its disks may be missing or slow to appear. Open pools and press i to look for it."}
	}
	for _, d := range n.disks {
		add := func(key, sev, text, detail string) {
			o["disk-"+key+":"+d.key()] = &Alert{Sev: sev, Text: d.dev + ": " + text, Detail: detail + " Serial " + d.serial + ".", Disk: d.dev}
		}
		if e := d.zr + d.zw + d.zc; e > 0 && !d.failed() {
			add("zfs", "warn", count(e, "ZFS error", "ZFS errors"), fmt.Sprintf("Read %d, write %d, checksum %d. ZFS repaired what it could from the other copies. A loose cable is as likely as a bad disk. Once that is sorted out, open the disk and press c to start counting again.", d.zr, d.zw, d.zc))
		}
		if p := n.pool(d.pool); p != nil && d.failed() && (p.state == "ONLINE" || d.role == "cache") {
			what := map[string]string{"cache": "The pool only gets slower without this read cache.", "spare": "It was the spare, so nothing is lost, but nothing takes over either when a disk dies."}[d.role]
			add("out", "warn", "stopped working", what+" Open the disk and press o to take it out of "+d.pool+".")
		}
		h := d.h
		if h == nil || d.missing {
			continue
		}
		if h.Failing {
			add("failing", "bad", "says it is failing", "The disk's own health check has failed. Replace it soon.")
		}
		if w := h.reallocWeek(); w > 0 {
			add(fmt.Sprintf("realloc%d", h.Realloc), "warn", count(w, "new reallocated sector", "new reallocated sectors")+" this week",
				fmt.Sprintf("%d in total. A count that keeps rising means the disk is wearing out.", h.Realloc))
		}
		if h.Pending+h.Uncorr > 0 {
			add("pending", "warn", "has sectors it cannot read", fmt.Sprintf("Pending %d, uncorrectable %d.", h.Pending, h.Uncorr))
		}
		if h.TestBad {
			add("test", "bad", "failed its self test", h.LastTest+".")
		}
		if h.Slow >= 3 {
			s, _ := n.siblingLat(d)
			add("slow", "warn", "much slower than its siblings", fmt.Sprintf("It answers in %.0f ms while the others take %.0f ms.", h.Lat, s))
		}
		if h.Hot {
			add("hot", "warn", fmt.Sprintf("is running at %.0f°C", h.Temp), "Check the fans and the airflow.")
		}
	}
	return o
}

// scheduledTests starts a short self test each week and a long one each month,
// in the small hours and never during a scrub.
func scheduledTests(n *NAS, now time.Time) {
	if now.Hour() < 2 || now.Hour() > 4 {
		return
	}
	for _, d := range n.disks {
		if !d.smart() || d.missing || d.h.TestPct >= 0 {
			continue
		}
		if p := n.pool(d.pool); p != nil && p.job != nil {
			continue
		}
		kind := dueTest(d.h, now)
		if kind == "" {
			continue
		}
		_, err := smartctl("-t", kind, d.path)
		d.h.tested(kind, now, started(err))
		logLine("test  smartctl -t %s %s  (%v)", kind, d.path, err)
	}
}

const longEvery, shortEvery = 30 * 24 * time.Hour, 7*24*time.Hour - 6*time.Hour

func dueTest(h *Health, now time.Time) string {
	switch {
	case now.Sub(h.Long) > longEvery && !h.Short.IsZero():
		return "long"
	case now.Sub(h.Short) > shortEvery:
		return "short"
	}
	return ""
}

// tested remembers a test. A long one covers what the short one looks at. One that
// did not start is tried again the next night, and not every ten minutes.
func (h *Health) tested(kind string, now time.Time, ok bool) {
	ago := func(every time.Duration) time.Time {
		if ok {
			return now
		}
		return now.Add(18*time.Hour - every)
	}
	if kind == "long" {
		h.Long = ago(longEvery)
	}
	if kind == "short" || ok {
		h.Short = ago(shortEvery)
	}
}

// started says if smartctl did what it was asked. Only the lowest three bits of its
// exit code are about that, the others describe the disk.
func started(err error) bool {
	var x *exec.ExitError
	return err == nil || errors.As(err, &x) && x.ExitCode() >= 0 && x.ExitCode()&7 == 0
}

// ---- Alerts ----

type Alert struct {
	At     time.Time
	Sev    string // bad, warn, info
	Text   string
	Detail string
	Disk   string `json:",omitempty"`
	Acked  bool
	Todo   []string `json:",omitempty"` // services it still has to reach
}

func loadAlerts() []*Alert {
	var a []*Alert
	loadJSON(alertsPath, &a)
	return a
}

func editAlerts(f func([]*Alert) []*Alert) error {
	unlock, err := lock("alerts")
	if err != nil {
		return err
	}
	defer unlock()
	a := f(loadAlerts())
	if len(a) > 200 {
		a = a[:200]
	}
	return saveJSON(alertsPath, a, 0600)
}

// raise stores new alerts and sends them, along with any that could not be
// delivered last time.
func raise(n *NAS, fresh []*Alert) error {
	d := n.cfg.Deliver
	return editAlerts(func(all []*Alert) []*Alert {
		for _, a := range fresh {
			a.At = time.Now()
			a.Acked = a.Sev == "info"
			if d.Discord && (d.DiscordAll || a.Sev != "info") {
				a.Todo = append(a.Todo, "discord")
			}
			if d.Ntfy && (d.NtfyAll || a.Sev != "info") {
				a.Todo = append(a.Todo, "ntfy")
			}
			logLine("alert %s: %s", a.Sev, a.Text)
			all = append([]*Alert{a}, all...)
		}
		down := map[string]bool{} // one try each time, or a long list waits on every one
		for _, a := range all {
			var left []string
			for _, to := range a.Todo {
				if time.Since(a.At) > 48*time.Hour {
					continue
				}
				if down[to] {
					left = append(left, to)
					continue
				}
				if err := send(to, d, n.host, a); err != nil {
					logLine("could not send to %s: %s", to, err)
					down[to] = true
					left = append(left, to)
				}
			}
			a.Todo = left
		}
		return all
	})
}

var web = &http.Client{Timeout: 10 * time.Second}

func send(to string, d Delivery, host string, a *Alert) error {
	var req *http.Request
	var err error
	switch to {
	case "discord":
		if !d.Discord {
			return nil
		}
		b, _ := json.Marshal(map[string]any{"username": appName, "allowed_mentions": map[string]any{"parse": []string{}},
			"content": fmt.Sprintf("**%s: %s**\n%s", host, a.Text, a.Detail)})
		if req, err = http.NewRequest("POST", d.Webhook, bytes.NewReader(b)); err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	case "ntfy":
		if !d.Ntfy {
			return nil
		}
		b, _ := json.Marshal(map[string]any{"topic": d.Topic, "title": host + ": " + a.Text, "message": a.Detail,
			"priority": map[string]int{"bad": 5, "warn": 4, "info": 3}[a.Sev]})
		req, err = http.NewRequest("POST", strings.TrimRight(d.URL, "/"), bytes.NewReader(b))
	default:
		return nil
	}
	if err != nil {
		return errors.New("that address is not valid")
	}
	r, err := web.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the full error would put the secret webhook in the log
		}
		return err
	}
	r.Body.Close()
	if r.StatusCode >= 300 {
		return fmt.Errorf("it answered %s", r.Status)
	}
	return nil
}

func (a *Alert) key() string { return a.At.String() + a.Text }
