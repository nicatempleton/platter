package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Net struct {
	DHCP bool   `json:"dhcp"`
	Addr string `json:"address"`
	GW   string `json:"gateway"`
	DNS  string `json:"dns"`
}

func (n Net) String() string {
	if n.DHCP {
		return "DHCP"
	}
	return n.Addr
}

const (
	netWait    = 60 * time.Second
	netplanDir = "/etc/netplan"
	ourNetplan = netplanDir + "/50-platter.yaml"
	netBackup  = varDir + "/netplan-before"
	netPending = varDir + "/net-pending.json"
	undoUnit   = "platter-net-undo"
)

// Pending is a network change nobody has confirmed yet. It is on disk, so
// logging back in at the new address finds the question waiting.
type Pending struct {
	Old, New Net
	Until    time.Time
	Iface    string
}

func readNet() (iface string, v Net) {
	out, err := read("ip", "-j", "-4", "route", "show", "default")
	if err != nil {
		return
	}
	var rt []struct{ Dev, Gateway, Protocol string }
	if json.Unmarshal(out, &rt) != nil || len(rt) == 0 {
		return
	}
	iface, v.GW, v.DHCP = rt[0].Dev, rt[0].Gateway, rt[0].Protocol == "dhcp"
	out, _ = read("ip", "-j", "-4", "addr", "show", "dev", iface)
	var ad []struct {
		Info []struct {
			Local string
			Len   int `json:"prefixlen"`
			Scope string
		} `json:"addr_info"`
	}
	json.Unmarshal(out, &ad)
	for _, a := range ad {
		for _, i := range a.Info {
			if i.Scope == "global" && v.Addr == "" {
				v.Addr = fmt.Sprintf("%s/%d", i.Local, i.Len)
			}
		}
	}
	if out, err = read("resolvectl", "dns", iface); err == nil {
		if _, s, ok := strings.Cut(string(out), "):"); ok {
			v.DNS = strings.Join(strings.Fields(s), " ")
		}
	}
	return
}

// checkNet returns a message when the settings could not work.
func checkNet(v Net) string {
	if v.DHCP {
		return ""
	}
	p, err := netip.ParsePrefix(v.Addr)
	if err != nil {
		return "Address should look like 192.168.1.10/24"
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

// netplan ties the settings to the network card itself. The name alone is not
// enough: cloud images rename the card at boot, and only because a file like
// this one says so.
func netplan(iface, mac string, v Net) string {
	s := "# Written by Platter.\nnetwork:\n  version: 2\n  ethernets:\n    " + iface + ":\n"
	if mac != "" {
		s += "      match:\n        macaddress: \"" + mac + "\"\n      set-name: \"" + iface + "\"\n"
	}
	if v.DHCP {
		return s + "      dhcp4: true\n"
	}
	s += "      addresses: [\"" + v.Addr + "\"]\n      routes:\n        - to: default\n          via: \"" + v.GW + "\"\n      nameservers:\n        addresses: ["
	for i, d := range splitList(v.DNS) {
		if i > 0 {
			s += ", "
		}
		s += "\"" + d + "\""
	}
	return s + "]\n"
}

func netSupported() bool { return len(glob(netplanDir+"/*.yaml")) > 0 }

// oneCard says if the network is one plain card. Anything more would lose its
// settings, because Platter writes the whole network file itself.
func oneCard(iface string) bool {
	out, err := read("ip", "-j", "addr", "show", "scope", "global")
	var l []struct {
		Name string `json:"ifname"`
	}
	if err != nil || json.Unmarshal(out, &l) != nil {
		return false
	}
	for _, x := range l {
		if x.Name != "" && x.Name != iface && exists("/sys/class/net/"+x.Name) {
			return false
		}
	}
	return exists("/sys/class/net/" + iface + "/device")
}

// changeNetPlan starts the undo timer before it touches anything, so even a
// crash half way through ends with the old network back.
func changeNetPlan(iface string, old, v Net) []Step {
	plan := []Step{
		try("systemctl", "stop", undoUnit+".timer"),
		cmd("rm", "-rf", netBackup),
		// Written through to the disk, because a power cut a moment later needs it.
		do("copy "+netplanDir+" to "+netBackup, func() error {
			for _, f := range glob(netplanDir + "/*.yaml") {
				b, err := os.ReadFile(f)
				if err == nil {
					err = writeFile(netBackup+"/"+filepath.Base(f), b, 0600)
				}
				if err != nil {
					return err
				}
			}
			return nil
		}),
		do("remember the change until it is confirmed", func() error {
			return saveJSON(netPending, Pending{old, v, time.Now().Add(netWait), iface}, 0600)
		}),
		cmd("systemd-run", "--unit="+undoUnit, "--on-active=60", "--timer-property=AccuracySec=1s", binPath, "net-undo"),
	}
	for _, f := range glob(netplanDir + "/*.yaml") {
		if f != ourNetplan {
			plan = append(plan, cmd("rm", f))
		}
	}
	return append(plan, file(ourNetplan, netplan(iface, readStr("/sys/class/net/"+iface+"/address"), v), 0600), cmd("netplan", "apply"))
}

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

func undoNetPlan() []Step {
	return []Step{
		do("put "+netplanDir+" back from "+netBackup, func() error {
			old := map[string]bool{}
			bad := len(glob(netBackup+"/*.yaml")) == 0
			for _, f := range glob(netBackup + "/*.yaml") {
				bad = bad || !strings.Contains(readRaw(f), "network:")
			}
			if bad {
				// The copy did not survive, but what was in use is known as well.
				p := pending()
				if p == nil || p.Iface == "" || checkNet(p.Old) != "" {
					return fmt.Errorf("the saved network settings are gone")
				}
				y := netplan(p.Iface, readStr("/sys/class/net/"+p.Iface+"/address"), p.Old)
				if err := writeFile(ourNetplan, []byte(y), 0600); err != nil {
					return err
				}
				old[filepath.Base(ourNetplan)] = true
			}
			for _, f := range glob(netBackup + "/*.yaml") {
				if bad {
					break
				}
				b, err := os.ReadFile(f)
				if err != nil {
					return err
				}
				old[filepath.Base(f)] = true
				if err := writeFile(netplanDir+"/"+filepath.Base(f), b, 0600); err != nil {
					return err
				}
			}
			for _, f := range glob(netplanDir + "/*.yaml") {
				if !old[filepath.Base(f)] {
					os.Remove(f)
				}
			}
			return nil
		}),
		cmd("netplan", "apply"),
		cmd("rm", "-f", netPending),
	}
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
	if err := runPlan(undoNetPlan()); err != nil {
		return err
	}
	n := collect()
	return raise(n, []*Alert{{Sev: "warn", Text: "Network change undone, nobody confirmed it",
		Detail: fmt.Sprintf("Tried %s and heard nothing for %.0f seconds, so this server went back to %s.", p.New, netWait.Seconds(), p.Old)}})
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
