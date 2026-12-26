package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Net is how one connection gets its IPv4 address.
type Net struct {
	DHCP bool   `json:"dhcp"`
	Addr string `json:"address"`
	GW   string `json:"gateway"`
	DNS  string `json:"dns"`
}

func (n Net) String() string {
	switch {
	case n.DHCP:
		return "DHCP"
	case n.Addr == "":
		return "no address"
	}
	return n.Addr
}

const (
	netWait    = 60 * time.Second
	netplanDir = "/etc/netplan"
	ourNetplan = netplanDir + "/50-platter.yaml"
	ifaceFile  = "/etc/network/interfaces"
	resolvConf = "/etc/resolv.conf"
	netPending = varDir + "/net-pending.json"
	undoUnit   = "platter-net-undo"
)

// Pending is a network change nobody has confirmed yet. It is on disk, so
// logging back in at the new address finds the question waiting. Everything
// needed to go back is in it.
type Pending struct {
	Was, Now string
	Until    time.Time
	Old      map[string]string // the network files as they were
	New      []string          // the network files that replaced them
	Down, Up []string          // connections to stop and to start when going back
	Gone     string            // a team that was made, so it has to go again
	Debian   bool              // kept in /etc/network/interfaces, not in netplan
}

// ---- What there is ----

// Link is one connection: a network card, a team of them, or something built on top.
type Link struct {
	name, mac string
	kind      string // "" for a card, or bond, bridge, vlan, ...
	master    string // the team or bridge it is part of
	carrier   bool   // a cable with something on the other end
	on        bool   // switched on, without which nobody knows about the cable
	speed     int    // Mb/s, 0 when unknown
	under     bool   // something else than a team is built on top of it
	main      bool   // the way out of this network, where the gateway is
	dhcp      bool
	addrs     []string
	lacp      bool     // a team that needs the switch to play along
	deaf      bool     // and the switch does not
	idle      []string // ports of a team the switch leaves out, though their cable is fine
	ports     []string // of a team
}

func (l *Link) addr() string {
	if len(l.addrs) == 0 {
		return ""
	}
	return l.addrs[0]
}

func readLinks() (o []*Link) {
	out, err := read("ip", "-j", "-d", "addr", "show")
	var v []struct {
		Name   string   `json:"ifname"`
		Mac    string   `json:"address"`
		Perm   string   `json:"permaddr"`
		Master string   `json:"master"`
		Flags  []string `json:"flags"`
		Link   struct {
			Kind string `json:"info_kind"`
		} `json:"linkinfo"`
		Info []struct {
			Family string `json:"family"`
			Local  string `json:"local"`
			Len    int    `json:"prefixlen"`
			Scope  string `json:"scope"`
			Dyn    bool   `json:"dynamic"`
		} `json:"addr_info"`
	}
	if err != nil || json.Unmarshal(out, &v) != nil {
		return nil
	}
	gate, _ := defaultRoute()
	for _, x := range v {
		sys := "/sys/class/net/" + x.Name
		if x.Name == "lo" || x.Name == "" || x.Link.Kind == "" && !exists(sys+"/device") {
			continue
		}
		l := &Link{name: x.Name, mac: x.Mac, kind: x.Link.Kind, master: x.Master, main: x.Name == gate}
		if exists(sys + "/device") {
			l.kind = ""
		}
		if x.Perm != "" {
			l.mac = x.Perm
		}
		for _, f := range x.Flags {
			l.carrier = l.carrier || f == "LOWER_UP"
			l.on = l.on || f == "UP"
		}
		if s, _ := strconv.Atoi(readStr(sys + "/speed")); s > 0 {
			l.speed = s
		}
		for _, i := range x.Info {
			if i.Family == "inet" && i.Scope == "global" {
				l.addrs = append(l.addrs, fmt.Sprintf("%s/%d", i.Local, i.Len))
				l.dhcp = l.dhcp || i.Dyn
			}
		}
		for _, u := range glob(sys + "/upper_*") {
			l.under = l.under || filepath.Base(u) != "upper_"+x.Master
		}
		if l.kind == "bond" {
			l.ports = strings.Fields(readStr(sys + "/bonding/slaves"))
			l.lacp = strings.HasPrefix(readStr(sys+"/bonding/mode"), "802.3ad")
			l.deaf = l.lacp && strings.Trim(readStr(sys+"/bonding/ad_partner_mac"), "0:") == ""
			if l.lacp && !l.deaf {
				l.idle = leftOut(readStr("/proc/net/bonding/" + l.name))
			}
		}
		o = append(o, l)
	}
	return
}

// leftOut finds the ports the switch does not want in an LACP team. The kernel calls a port churned
// when it had a minute to agree with the switch and did not, so a cable that was just plugged in is not one.
func leftOut(info string) (o []string) {
	port, active, mine, up := "", "", "", false
	for _, line := range strings.Split(info, "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), ": ")
		switch {
		case k == "Slave Interface":
			port, mine, up = v, "", false
		case k == "MII Status":
			up = v == "up"
		case k == "Aggregator ID" && port == "":
			active = v
		case k == "Aggregator ID":
			mine = v
		case k == "Partner Churn State" && v == "churned" && up && mine != active:
			o = append(o, port)
		}
	}
	return
}

func defaultRoute() (iface, gw string) {
	out, err := read("ip", "-j", "-4", "route", "show", "default")
	var rt []struct{ Dev, Gateway string }
	if err != nil || json.Unmarshal(out, &rt) != nil || len(rt) == 0 {
		return
	}
	return rt[0].Dev, rt[0].Gateway // the one with the lowest metric comes first
}

func (n *NAS) link(name string) *Link {
	for _, l := range n.links {
		if l.name == name {
			return l
		}
	}
	return nil
}

func (n *NAS) mainLink() *Link {
	for _, l := range n.links {
		if l.main {
			return l
		}
	}
	return nil
}

// readNet fills in the connections, and the address people reach this server on.
func (n *NAS) readNet() {
	n.links = readLinks()
	var gw string
	n.iface, gw = defaultRoute()
	if l := n.link(n.iface); l != nil {
		n.net4 = Net{DHCP: l.dhcp, Addr: l.addr(), GW: gw, DNS: dnsOf(l.name)}
	}
}

func dnsOf(iface string) string {
	if out, err := read("resolvectl", "dns", iface); err == nil {
		if _, s, ok := strings.Cut(string(out), "):"); ok && strings.TrimSpace(s) != "" {
			return strings.Join(strings.Fields(s), " ")
		}
	}
	var o []string
	for _, l := range strings.Split(readRaw(resolvConf), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "nameserver" && f[1] != "127.0.0.53" {
			o = append(o, f[1])
		}
	}
	return strings.Join(o, " ")
}

// checkNet returns a message when the settings could not work. Only the main
// connection has a gateway and DNS.
func checkNet(v Net, main bool) string {
	if v.DHCP {
		return ""
	}
	p, err := netip.ParsePrefix(v.Addr)
	if err != nil || !p.Addr().Is4() {
		return "Address should look like 192.168.1.10/24"
	}
	if p.Bits() < 31 && p.Bits() > 0 {
		last := p.Masked().Addr().As4()
		for b := p.Bits(); b < 32; b++ {
			last[b/8] |= 1 << (7 - b%8)
		}
		if p.Addr() == p.Masked().Addr() || p.Addr() == netip.AddrFrom4(last) {
			return "That is the network itself, not an address in it"
		}
	}
	if !main {
		return ""
	}
	g, err := netip.ParseAddr(v.GW)
	if err != nil {
		return "Gateway should look like 192.168.1.1"
	}
	if !p.Contains(g) || g == p.Addr() {
		return "The gateway has to be another address on the same network"
	}
	if len(splitList(v.DNS)) == 0 {
		return "DNS should look like 192.168.1.1"
	}
	for _, d := range splitList(v.DNS) {
		if _, err := netip.ParseAddr(d); err != nil {
			return "DNS should look like 192.168.1.1"
		}
	}
	return ""
}

// ---- Changing it ----

// netConf is what the network files say, for the two ways Debian keeps them.
// Whatever Platter does not know about in there stays as it is.
type netConf interface {
	has(l *Link) bool
	get(l *Link) Net
	set(l *Link, v Net, main bool)
	team(name string, from *Link, ports []*Link, lacp bool)
	split(team, to *Link, ports []*Link)
	files() (map[string]string, error) // everything that should be there afterwards
	apply(down, up []string, gone string) []Step
}

// netFiles reads the files that describe the network now.
func netFiles() map[string]string {
	o := map[string]string{}
	for _, f := range append(glob(netplanDir+"/*.yaml"), append(glob("/etc/network/interfaces.d/*"), ifaceFile, resolvConf)...) {
		if st, err := os.Lstat(f); err == nil && st.Mode().IsRegular() {
			o[f] = readRaw(f)
		}
	}
	return o
}

// readNetConf finds out how this server keeps its network settings, or says
// why Platter cannot change them.
func readNetConf(n *NAS) (netConf, string) {
	m := n.mainLink()
	why := "Nothing Platter knows sets up the network here."
	if len(glob(netplanDir+"/*.yaml")) > 0 {
		c, err := readPlan(n.links)
		switch {
		case err != nil:
			why = "The files in " + netplanDir + " have a mistake in them: " + oneLine(err.Error())
		case m == nil || c.has(m):
			return c, ""
		}
	}
	if exists(ifaceFile) && exists("/usr/sbin/ifup") {
		c, err := readIfaces()
		switch {
		case err != nil:
			why = oneLine(err.Error())
		case m == nil || c.has(m):
			return c, ""
		}
	}
	if active("NetworkManager") {
		why = "NetworkManager looks after the network here. Platter can't change that, use nmtui for it."
	} else if len(glob("/etc/systemd/network/*.network")) > 0 {
		why = "The network is set up by hand in /etc/systemd/network, so change it there."
	}
	return nil, why
}

// changeNetPlan starts the undo timer before it touches anything, so even a
// crash half way through ends with the old network back.
func changeNetPlan(c netConf, was, now string, down, up []string, made, gone string) ([]Step, error) {
	files, err := c.files()
	if err != nil {
		return nil, err
	}
	old := netFiles()
	_, isIf := c.(*ifConf)
	p := Pending{Was: was, Now: now, Old: old, Down: up, Up: down, Gone: made, Debian: isIf}
	var names []string
	for f := range files {
		names = append(names, f)
	}
	sort.Strings(names)
	var plan, write []Step
	for _, f := range names {
		if o, ok := old[f]; !ok || o != files[f] {
			mode := os.FileMode(0600)
			if !strings.HasPrefix(f, netplanDir) {
				mode = 0644
			}
			p.New = append(p.New, f)
			write = append(write, file(f, files[f], mode))
		}
	}
	for f := range old {
		if _, ok := files[f]; !ok && strings.HasPrefix(f, netplanDir) {
			write = append(write, cmd("rm", f))
		}
	}
	if made != "" && isIf && !exists("/etc/network/if-pre-up.d/ifenslave") {
		plan = append(plan, cmd("apt-get", "install", "-y", "--no-install-recommends", "ifenslave"))
	}
	plan = append(plan,
		try("systemctl", "stop", undoUnit+".timer"),
		try("systemctl", "reset-failed", undoUnit+".service"), // or an undo that went wrong once blocks the next
		cmd("systemd-run", "--unit="+undoUnit, "--collect", "--on-active=60", "--timer-property=AccuracySec=1s", binPath, "net-undo"),
		// Written through to the disk, because a power cut a moment later needs it.
		do("remember the change until it is confirmed", func() error {
			p.Until = time.Now().Add(netWait)
			return saveJSON(netPending, p, 0600)
		}))
	steps := c.apply(down, up, gone)
	for _, s := range steps {
		if s.fn == nil && s.argv == nil && s.path == "" { // where the files go in between
			plan = append(plan, write...)
			continue
		}
		plan = append(plan, s)
	}
	return plan, nil
}

const arpFile = "/etc/sysctl.d/60-platter-arp.conf"

// quietCards keeps each card to its own address. Linux normally answers for all
// of them on every card, and when two cards are on one switch, the DHCP client
// of the first takes that for another machine with its address and lets go of it.
func quietCards() []Step {
	const s = "# Written by Platter: with more than one network card, each only speaks for its own address.\nnet.ipv4.conf.all.arp_ignore = 1\nnet.ipv4.conf.all.arp_announce = 2\n"
	if readRaw(arpFile) == s {
		return nil
	}
	return []Step{file(arpFile, s, 0644), cmd("sysctl", "-q", "-p", arpFile)}
}

// brief stops waiting well before the timer that undoes a network change.
func brief(s Step) Step { s.limit = 45 * time.Second; return s }

func keepNetPlan() []Step {
	return []Step{
		cmd("systemctl", "stop", undoUnit+".timer"),
		cmd("rm", "-f", netPending),
		stopCloudInit(),
	}
}

// stopCloudInit keeps it from putting the old name or address back at boot.
func stopCloudInit() Step {
	return do("touch /etc/cloud/cloud-init.disabled", func() error {
		if !exists("/etc/cloud") {
			return nil
		}
		return writeFile("/etc/cloud/cloud-init.disabled", nil, 0644)
	})
}

func undoNetPlan(p *Pending) []Step {
	var plan []Step
	if p.Debian {
		plan = append(plan, ifDown(p.Down)...)
	}
	plan = append(plan, do("put the old network files back", func() error {
		if len(p.Old) == 0 {
			return fmt.Errorf("the saved network settings are gone")
		}
		for f, s := range p.Old {
			mode := os.FileMode(0600)
			if !strings.HasPrefix(f, netplanDir) {
				mode = 0644
			}
			if err := writeFile(f, []byte(s), mode); err != nil {
				return err
			}
		}
		for _, f := range p.New {
			if _, ok := p.Old[f]; !ok {
				os.Remove(f)
			}
		}
		return nil
	}), cmd("rm", "-f", netPending))
	if p.Gone != "" {
		plan = append(plan, try("ip", "link", "delete", p.Gone))
	}
	if p.Debian {
		for _, s := range ifUp(p.Up) {
			s.soft = true // a port that was not set up before cannot start, and that is fine
			plan = append(plan, s)
		}
		return plan
	}
	return append(plan, brief(cmd("netplan", "apply")))
}

func pending() *Pending {
	p := &Pending{}
	if loadJSON(netPending, p) != nil {
		return nil
	}
	return p
}

// netUndo is `platter net-undo`, started by the timer.
func netUndo() error {
	p := pending()
	if p == nil {
		return nil
	}
	// Whatever holds the lock may go on for hours, and this cannot wait for it.
	if !byBoot {
		if unlock, err := lock("ops"); err == nil {
			defer unlock()
		}
		if p = pending(); p == nil {
			return nil // confirmed in the meantime
		}
	}
	if err := runSteps(undoNetPlan(p)); err != nil {
		return err
	}
	n := collect()
	return raise(n, []*Alert{{Sev: "warn", Text: "Network change undone, nobody confirmed it",
		Detail: fmt.Sprintf("Tried %s and heard nothing for %.0f seconds, so this server went back to %s.", p.Now, netWait.Seconds(), p.Was)}})
}

var goodHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func renamePlan(old, name string) []Step {
	return []Step{
		stopCloudInit(),
		cmd("hostnamectl", "set-hostname", name),
		do("replace "+old+" with "+name+" in /etc/hosts", func() error {
			lines := strings.Split(readRaw("/etc/hosts"), "\n")
			found := false
			for i, l := range lines {
				if f := strings.Fields(l); len(f) > 1 && f[0] == "127.0.1.1" {
					lines[i], found = "127.0.1.1 "+name, true
				}
			}
			if !found {
				lines = append([]string{"127.0.1.1 " + name}, lines...)
			}
			return writeFile("/etc/hosts", []byte(strings.Join(lines, "\n")), 0644)
		}),
	}
}
