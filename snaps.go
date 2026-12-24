package main

import (
	"fmt"
	"strings"
	"time"
)

func snapName(kind string, t time.Time) string { return kind + "-" + t.Format("20060102-1504") }

// due says which kinds of snapshot a folder needs now.
func due(c *ShareCfg, have []Snap, now time.Time) (o []string) {
	newest := map[string]time.Time{}
	for _, s := range have {
		if s.at.After(newest[s.kind]) {
			newest[s.kind] = s.at
		}
	}
	sameDay := func(a, b time.Time) bool { return a.Format("20060102") == b.Format("20060102") }
	if c.Hourly > 0 && now.Sub(newest["hourly"]) > 50*time.Minute {
		o = append(o, "hourly")
	}
	if c.Daily > 0 && !sameDay(newest["daily"], now) {
		o = append(o, "daily")
	}
	if c.Weekly > 0 && now.Sub(newest["weekly"]) > 7*24*time.Hour-2*time.Hour {
		o = append(o, "weekly")
	}
	if c.Monthly > 0 && newest["monthly"].Format("200601") != now.Format("200601") {
		o = append(o, "monthly")
	}
	return
}

// extra lists the snapshots past what should be kept. It only ever names
// automatic ones, and turning a kind off leaves the old ones alone.
func extra(c *ShareCfg, have []Snap) (o []string) {
	keep := map[string]int{"hourly": c.Hourly, "daily": c.Daily, "weekly": c.Weekly, "monthly": c.Monthly}
	seen := map[string]int{}
	for _, s := range have { // newest first
		k := keep[s.kind]
		if k == 0 || !ourSnap.MatchString(s.name) {
			continue
		}
		if seen[s.kind]++; seen[s.kind] > k {
			o = append(o, s.name)
		}
	}
	return
}

// takeSnapshots is `platter snapshots`, run from an hourly timer.
func takeSnapshots() error {
	n := collect()
	if n.cfgErr != "" {
		return fmt.Errorf("%s", n.cfgErr)
	}
	now := time.Now()
	var failed []string
	for _, s := range n.shares {
		if s.cfg == nil || s.missing {
			continue
		}
		for _, k := range due(s.cfg, n.snaps[s.path], now) {
			// One at a time: ZFS will not take two of the same folder at once.
			if err := runPlan([]Step{cmd("zfs", "snapshot", s.path+"@"+snapName(k, now))}); err != nil && !strings.Contains(err.Error(), "already exists") {
				failed = append(failed, s.name+": "+err.Error())
			}
		}
	}
	if failed != nil {
		text := "Snapshots are failing"
		said := false
		for _, a := range n.alerts {
			said = said || a.Text == text && now.Sub(a.At) < 24*time.Hour
		}
		if !said {
			raise(n, []*Alert{{Sev: "bad", Text: text, Detail: oneLine(failed[0])}})
		}
	}
	// Clear out old ones only after reading back what is really there.
	n = collect()
	var plan []Step
	for _, s := range n.shares {
		if s.cfg == nil || s.missing {
			continue
		}
		if x := extra(s.cfg, n.snaps[s.path]); len(x) > 0 {
			plan = append(plan, try("zfs", "destroy", s.path+"@"+strings.Join(x, ",")))
		}
	}
	return runPlan(plan)
}
