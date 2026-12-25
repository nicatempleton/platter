package main

import (
	"fmt"
	"strings"
)

// showWork shows the real files and commands behind the screen in front.
func (a *App) showWork() *Viewer {
	n := a.n
	var o []string
	p := func(f string, v ...any) { o = append(o, strings.Split(fmt.Sprintf(f, v...), "\n")...) }
	raw := func(path string) {
		p("== %s", path)
		if b := readRaw(path); b != "" {
			o = append(o, strings.Split(strings.TrimRight(b, "\n"), "\n")...)
		} else {
			p("# not there")
		}
		p("")
	}
	switch a.focus {
	case pPool:
		p("# Read with: zpool status -j --json-int -P   and   zfs list -Hp")
		p("# Each pool has a zfs-scrub-monthly@NAME.timer from Debian's ZFS package.\n")
		for _, x := range n.pools {
			p("== %s", x.name)
			for _, d := range x.members() {
				p("%-8s %s", d.dev, d.id)
			}
			p("")
		}
		if len(n.pools) == 0 {
			p("# No pools. Press n on the pools screen and the exact zpool command is shown\n# before anything runs.")
		}
	case pIO:
		p("# Read live once a second, nothing is stored\n/proc/spl/kstat/zfs/POOL/objset-*    reads and writes, as programs see them\n/proc/diskstats                      how busy each disk is\n/proc/net/dev                        network")
	case pDisks:
		p("# platter-check.timer runs `platter check` every ten minutes, and `platter space` looks at\n# how full the pools are every minute. Per disk:\n#   smartctl -j -a -n standby DISK\n# Short self tests weekly and long ones monthly, between 02:00 and 05:00.\n# History is kept in %s\n", healthPath)
		for _, d := range n.disks {
			p("%-8s %s", d.dev, d.id)
		}
	case pShares:
		raw(smbPath)
		raw(exportsPath)
		p("== iSCSI, kept by targetcli in /etc/rtslib-fb-target/saveconfig.json")
		for _, path := range n.cfg.paths() {
			if s := n.cfg.Shares[path]; s.Target != "" {
				o = append(o, show(targetUp(path, s))...)
				p("")
			}
		}
		p("# Extra Samba settings: %s\n# Extra NFS exports: /etc/exports", smbOverride)
	case pSnaps:
		p("# platter-snapshots.timer runs `platter snapshots` every hour.\n")
		for _, path := range n.cfg.paths() {
			s := n.cfg.Shares[path]
			p("== %s\nkeep hourly=%d daily=%d weekly=%d monthly=%d", path, s.Hourly, s.Daily, s.Weekly, s.Monthly)
			p("zfs snapshot %s@hourly-YYYYMMDD-HHMM\nzfs destroy  %s@...    # automatic ones past the limit, oldest first\n", path, path)
		}
	case pAlerts:
		p("# `platter check` sends alerts, from a timer and whenever ZFS reports a change\n# (/etc/zfs/zed.d/*-platter.sh), so they go out when this app is closed.\n# Alerts that cannot be delivered are tried again for two days.\n")
		d := n.cfg.Deliver
		if d.Discord {
			p("== Discord\nPOST to the webhook in %s, which only root can read\n", cfgPath)
		}
		if d.Ntfy {
			p("== ntfy\nPOST to %s, topic %s", d.URL, d.Topic)
		}
	}
	return &Viewer{title: "Behind this screen: " + panelNames[a.focus], lines: o}
}
