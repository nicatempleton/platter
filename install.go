package main

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"
)

var packages = []string{"zfs-dkms", "zfsutils-linux", "zfs-zed", "samba", "nfs-kernel-server", "targetcli-fb", "smartmontools", "tzdata"}

var units = map[string]string{
	"platter-check.service": `[Unit]
Description=Platter: check disks and pools, send alerts
After=platter-boot.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/platter check
`,
	"platter-check.timer": `[Unit]
Description=Platter: check disks and pools every ten minutes

[Timer]
OnBootSec=2min
OnUnitActiveSec=10min

[Install]
WantedBy=timers.target
`,
	"platter-space.service": `[Unit]
Description=Platter: warn when a pool fills up
After=platter-boot.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/platter space
LogLevelMax=notice
`,
	"platter-space.timer": `[Unit]
Description=Platter: check free space every minute

[Timer]
OnBootSec=2min
OnUnitActiveSec=1min
AccuracySec=5s

[Install]
WantedBy=timers.target
`,
	"platter-snapshots.service": `[Unit]
Description=Platter: take and clear out snapshots
After=platter-boot.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/platter snapshots
`,
	"platter-snapshots.timer": `[Unit]
Description=Platter: snapshots, every hour

[Timer]
OnCalendar=hourly
Persistent=true

[Install]
WantedBy=timers.target
`,
	"platter-updates.service": `[Unit]
Description=Platter: look for system updates
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/bin/platter updates
`,
	"platter-updates.timer": `[Unit]
Description=Platter: look for system updates once a day

[Timer]
OnCalendar=*-*-* 08:00
RandomizedDelaySec=30min
Persistent=true

[Install]
WantedBy=timers.target
`,
	// Pools on disks that need the network, or that are slow to appear, miss
	// the normal ZFS import. This picks them up before anything is shared, and
	// lets go of them again before the network goes away.
	"platter-boot.service": `[Unit]
Description=Platter: bring up late pools before sharing them
After=zfs-import.target zfs-mount.service open-iscsi.service network-online.target
Wants=network-online.target
Before=smbd.service nfs-server.service rtslib-fb-targetctl.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/bin/platter boot
ExecStop=/usr/local/bin/platter shutdown
TimeoutStartSec=5min

[Install]
WantedBy=multi-user.target
`,
	// It reads what only root can, and nothing else: no capabilities, a read-only
	// system, and of all devices only the one to ask ZFS.
	apiUnit: `[Unit]
Description=Platter: tell dashboards how things are
After=network.target platter-boot.service

[Service]
ExecStart=/usr/local/bin/platter api
Restart=on-failure
RestartSec=10
CapabilityBoundingSet=
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
InaccessiblePaths=-/etc/shadow -/etc/gshadow -/etc/ssh -/var/lib/samba
PrivateTmp=yes
DevicePolicy=closed
DeviceAllow=/dev/zfs rw
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
MemoryMax=256M

[Install]
WantedBy=multi-user.target
`,
}

const contrib = `# Added by Platter: ZFS is in Debian's contrib section.
Types: deb
URIs: http://deb.debian.org/debian
Suites: %[1]s %[1]s-updates
Components: contrib
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
`

func osRelease(k string) string {
	for _, l := range strings.Split(readStr("/etc/os-release"), "\n") {
		if v, ok := strings.CutPrefix(l, k+"="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// install puts the app and what it needs in place. It creates no pool, folder,
// share or user account anyone can log in with, and leaves the network alone.
func install() error {
	say := func(f string, v ...any) { fmt.Printf("==> "+f+"\n", v...) }
	if osRelease("ID") != "debian" {
		return errors.New("this needs Debian")
	}
	step := func(what string, plan ...Step) error {
		say("%s", what)
		return runPlan(plan)
	}
	first := !exists(cfgPath)
	if first {
		for _, p := range []string{smbPath, "/etc/exports"} {
			for _, l := range strings.Split(readStr(p), "\n") {
				l = strings.TrimSpace(l)
				if p == "/etc/exports" && l != "" && l[0] != '#' {
					return errors.New("this server already has NFS exports. Platter wants a clean one")
				}
				if p == smbPath && strings.HasPrefix(l, "[") && !strings.Contains("[global] [homes] [printers] [print$]", l) {
					return errors.New("this server already has Samba shares. Platter wants a clean one")
				}
			}
		}
	}
	if !strings.Contains(readRaw("/etc/apt/sources.list")+readAll("/etc/apt/sources.list.d/*"), "contrib") {
		if err := step("Turning on Debian's contrib section, where ZFS lives",
			file("/etc/apt/sources.list.d/platter.sources", fmt.Sprintf(contrib, osRelease("VERSION_CODENAME")), 0644)); err != nil {
			return err
		}
	}
	if err := step("Refreshing the package list", cmd("apt-get", "update")); err != nil {
		return err
	}
	// The kernel module is rebuilt with each kernel, so the headers have to
	// follow the same package the kernel does. When Debian has already dropped
	// the headers for the running kernel, the newest kernel comes along too.
	kernel := readStr("/proc/sys/kernel/osrelease")
	headers := []string{"linux-headers-" + kernel}
	_, gone := read("apt-cache", "show", headers[0])
	if gone != nil {
		headers = nil
	}
	for _, flavour := range []string{"cloud-amd64", "rt-amd64", "amd64", "cloud-arm64", "arm64"} {
		if strings.HasSuffix(kernel, "-"+flavour) {
			headers = append(headers, "linux-headers-"+flavour)
			if gone != nil {
				headers = append(headers, "linux-image-"+flavour)
			}
			break
		}
	}
	if err := step("Installing ZFS, Samba, NFS, iSCSI and disk tools. Building the ZFS module takes a few minutes",
		cmd(append([]string{"apt-get", "install", "-y", "--no-install-recommends", "-o", "Dpkg::Options::=--force-confold"}, append(headers, packages...)...)...)); err != nil {
		return err
	}
	if err := step("Loading ZFS", cmd("modprobe", "zfs")); err != nil {
		if gone != nil {
			return errors.New("ZFS was built for a newer kernel than the one running. Restart this server and run platter install again")
		}
		return err
	}
	var plan []Step
	if me, err := os.Executable(); err == nil && me != binPath {
		plan = append(plan, cmd("install", "-m", "0755", me, binPath))
	}
	if _, err := user.Lookup(owner); err != nil {
		plan = append(plan, cmd("useradd", "--system", "--user-group", "--no-create-home", "--home-dir", "/nonexistent",
			"--shell", "/usr/sbin/nologin", "--comment", "Owns files in Platter shares", owner))
	}
	plan = append(plan, cmd("install", "-d", "-m", "0700", etcDir, varDir), cmd("install", "-d", "-m", "0755", etcDir+"/override"))
	if !exists(smbOverride) {
		plan = append(plan, file(smbOverride, "# Your own Samba settings. Platter includes this file and never changes it.\n", 0644))
	}
	if !exists(smbPath+".before-platter") && exists(smbPath) {
		plan = append(plan, cmd("cp", "-a", smbPath, smbPath+".before-platter"))
	}
	for name, body := range units {
		plan = append(plan, file("/etc/systemd/system/"+name, body, 0644))
	}
	plan = append(plan,
		// ZFS tells us straight away when a disk drops out.
		file("/etc/zfs/zed.d/statechange-platter.sh", "#!/bin/sh\nexec systemctl start --no-block platter-check.service\n", 0755),
		file("/etc/zfs/zed.d/scrub_finish-platter.sh", "#!/bin/sh\nexec systemctl start --no-block platter-check.service\n", 0755),
		file("/etc/zfs/zed.d/resilver_finish-platter.sh", "#!/bin/sh\nexec systemctl start --no-block platter-check.service\n", 0755),
		cmd("systemctl", "daemon-reload"),
		cmd("systemctl", "start", "zfs.target"),
		cmd("systemctl", "enable", "--now", "zfs-zed", "platter-boot.service", "platter-check.timer", "platter-space.timer", "platter-snapshots.timer", "platter-updates.timer"),
		// Platter reads SMART itself, and nobody needs NetBIOS or Active Directory.
		try("systemctl", "disable", "--now", "smartmontools", "nmbd", "winbind"),
		try("systemctl", "disable", "rpcbind.socket", "rpcbind.service"), // the NFS server starts it when needed
	)
	if err := step("Putting Platter in place", plan...); err != nil {
		return err
	}
	c, err := loadConfig()
	if err != nil {
		return err
	}
	if err := step("Handing Samba and NFS over to Platter, off until a share needs them", publish(c)...); err != nil {
		return err
	}
	if len(c.API.Keys) > 0 {
		c.disk = readRaw(cfgPath) // it was saved just now
		if err := step("Starting the status page for dashboards", apiSteps(c)...); err != nil {
			return err
		}
	}
	if err := step("First look at the disks", cmd("systemctl", "start", "platter-check.service")); err != nil {
		return err
	}
	say("Done. Run: platter")
	return nil
}

func readAll(pattern string) (s string) {
	for _, f := range glob(pattern) {
		s += readRaw(f)
	}
	return
}

// boot is `platter boot`: finish what a restart interrupted, then import any
// expected pool the normal ZFS services missed.
func boot() error {
	byBoot = true
	if pending() != nil {
		if err := netUndo(); err != nil {
			logLine("boot: network undo failed: %s", err)
		}
	}
	c, err := loadConfig()
	if err != nil {
		return err
	}
	if exists(halfWay) {
		// Where things are mounted matters for these files, so this comes last.
		defer func() {
			n := collect()
			if n.cfgErr != "" {
				return
			}
			if err := runPlan(finish(n.cfg)); err != nil {
				logLine("boot: %s", err)
			}
		}()
	}
	missing := func() (o []string) {
		n := &NAS{}
		if e := n.readPools(loadHealth()); e != nil {
			logLine("boot: %s", e)
		}
		for _, p := range c.Pools {
			if n.pool(p) == nil {
				o = append(o, p)
			}
		}
		return
	}
	var errs []error
	for i := 0; ; i++ {
		m := missing()
		if len(m) == 0 {
			return nil
		}
		errs = nil
		for _, p := range m {
			if err := runPlan([]Step{cmd("zpool", "import", "-d", "/dev/disk/by-id", p)}); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) == 0 {
			return nil
		}
		if i == 9 {
			return errors.Join(errs...)
		}
		time.Sleep(3 * time.Second)
	}
}

// shutdown lets go of pools whose disks are reached over the network, while
// there still is one.
func shutdown() error {
	byBoot = true
	n := collect()
	var plan []Step
	for _, p := range n.pools {
		for _, d := range p.members() {
			if d.tran == "iscsi" {
				plan = append(plan, cmd("zpool", "export", p.name))
				break
			}
		}
	}
	return runPlan(plan)
}
