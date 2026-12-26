package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The two ways Debian keeps its network settings: netplan, which cloud images
// use, and /etc/network/interfaces, which the installer writes.

func is4(addr string) bool {
	p, err := netip.ParsePrefix(addr)
	if err != nil {
		a, err := netip.ParseAddr(addr)
		return err == nil && a.Is4()
	}
	return p.Addr().Is4()
}

// ---- netplan ----

type dict = map[string]any

type planConf struct {
	root  dict
	links []*Link
}

func readPlan(links []*Link) (*planConf, error) {
	out, err := read("netplan", "get") // all the files put together
	if err != nil {
		return nil, err
	}
	return parsePlan(out, links)
}

func parsePlan(b []byte, links []*Link) (*planConf, error) {
	c := &planConf{root: dict{}, links: links}
	if err := yaml.Unmarshal(b, &c.root); err != nil {
		return nil, err
	}
	if _, ok := c.root["network"].(dict); !ok {
		return nil, errors.New("no network section")
	}
	return c, nil
}

func (c *planConf) section(kind string) dict {
	n := c.root["network"].(dict)
	s, ok := n[kind].(dict)
	if !ok {
		s = dict{}
		n[kind] = s
	}
	return s
}

var planKinds = []string{"ethernets", "bonds", "bridges", "vlans", "wifis"}

// find returns the entry for a connection. A card can go by its name, by a
// pattern, or by its hardware address.
func (c *planConf) find(l *Link) (kind, id string, e dict) {
	loose := func() (string, string, dict) { return "", "", nil }
	for _, k := range planKinds {
		for id, v := range c.section(k) {
			e, ok := v.(dict)
			if !ok {
				e = dict{}
			}
			m, _ := e["match"].(dict)
			mac, _ := m["macaddress"].(string)
			set, _ := e["set-name"].(string)
			name, _ := m["name"].(string)
			hit, _ := path.Match(name, l.name)
			switch { // a team borrows its hardware address from a port, so that says nothing
			case mac != "" && l.kind == "" && strings.EqualFold(mac, l.mac) || set == l.name || m == nil && id == l.name:
				return k, id, e
			case hit && l.kind == "":
				loose = func() (string, string, dict) { return k, id, e }
			}
		}
	}
	return loose()
}

func (c *planConf) has(l *Link) bool { _, _, e := c.find(l); return e != nil }

func list(v any) []any { l, _ := v.([]any); return l }

// isDefault says if a route is the IPv4 way out.
func isDefault(v any) bool {
	r, _ := v.(dict)
	via, _ := r["via"].(string)
	return (r["to"] == "default" || r["to"] == "0.0.0.0/0") && is4(via)
}

func (c *planConf) get(l *Link) (v Net) {
	_, _, e := c.find(l)
	v.DHCP, _ = e["dhcp4"].(bool)
	for _, a := range list(e["addresses"]) {
		if s, ok := a.(string); ok && is4(s) && v.Addr == "" {
			v.Addr = s
		}
	}
	for _, r := range list(e["routes"]) {
		if isDefault(r) {
			v.GW, _ = r.(dict)["via"].(string)
		}
	}
	if g, ok := e["gateway4"].(string); ok && v.GW == "" {
		v.GW = g
	}
	if ns, ok := e["nameservers"].(dict); ok {
		var d []string
		for _, a := range list(ns["addresses"]) {
			d = append(d, fmt.Sprint(a))
		}
		v.DNS = strings.Join(d, " ")
	}
	return
}

// own makes sure a card has an entry that is about that card only. A pattern
// can stand for several, and those must not all get the same address, so it
// makes way for one entry per card.
func (c *planConf) own(l *Link) dict {
	k, id, e := c.find(l)
	m, _ := e["match"].(dict)
	pattern := e != nil && k == "ethernets" && m["name"] != nil
	if e != nil && !pattern {
		c.section(k)[id] = e
		return e
	}
	all := []*Link{l}
	for _, o := range c.links {
		if _, oid, _ := c.find(o); pattern && o != l && o.kind == "" && oid == id {
			all = append(all, o)
		}
	}
	if pattern {
		delete(c.section(k), id)
	}
	for _, o := range all {
		x := dict{}
		for k, v := range e {
			x[k] = v
		}
		if o.mac != "" {
			// The name alone is not enough: cloud images rename the card at
			// boot, and only because a file like this one says so.
			x["match"], x["set-name"] = dict{"macaddress": o.mac}, o.name
		}
		if o != l {
			x["optional"] = true
		}
		c.section("ethernets")[o.name] = x
	}
	return c.section("ethernets")[l.name].(dict)
}

func (c *planConf) set(l *Link, v Net, main bool) {
	was := c.get(l)
	e := c.own(l)
	var addrs, routes []any
	if v.Addr != "" && !v.DHCP {
		addrs = append(addrs, v.Addr)
	}
	for _, a := range list(e["addresses"]) {
		if a != any(was.Addr) && a != any(v.Addr) {
			addrs = append(addrs, a)
		}
	}
	for _, r := range list(e["routes"]) {
		if !isDefault(r) {
			routes = append(routes, r)
		}
	}
	if v.GW != "" && main && !v.DHCP {
		routes = append([]any{dict{"to": "default", "via": v.GW}}, routes...)
	}
	put := func(k string, l []any) {
		if delete(e, k); len(l) > 0 {
			e[k] = l
		}
	}
	put("addresses", addrs)
	put("routes", routes)
	delete(e, "gateway4")
	e["dhcp4"] = v.DHCP
	ns, _ := e["nameservers"].(dict)
	if ns == nil {
		ns = dict{}
	}
	delete(ns, "addresses")
	if main && !v.DHCP {
		var d []any
		for _, x := range splitList(v.DNS) {
			d = append(d, x)
		}
		ns["addresses"] = d
	}
	if delete(e, "nameservers"); len(ns) > 0 {
		e["nameservers"] = ns
	}
	if !main {
		// A side connection must not become the way out, or hold up the boot
		// while its cable is out.
		e["optional"] = true
		if delete(e, "dhcp4-overrides"); v.DHCP {
			e["dhcp4-overrides"] = dict{"use-routes": false, "use-dns": false}
		}
	}
}

// about are the keys that belong to the card and not to its address.
var about = []string{"match", "set-name", "wakeonlan"}

// bare leaves a card with nothing but the fact that it exists.
func (c *planConf) bare(l *Link) dict {
	e := c.own(l)
	if e["match"] == nil && l.mac != "" {
		e["match"], e["set-name"] = dict{"macaddress": l.mac}, l.name
	}
	o := dict{}
	for _, k := range about {
		if e[k] != nil {
			o[k] = e[k]
		}
	}
	o["dhcp4"] = false
	k, id, _ := c.find(l)
	c.section(k)[id] = o
	return e
}

func (c *planConf) id(l *Link) string { _, id, _ := c.find(l); return id }

func (c *planConf) team(name string, from *Link, ports []*Link, lacp bool) {
	b := dict{}
	var ids []any
	for _, p := range ports {
		e := c.bare(p)
		if p == from {
			for k, v := range e {
				b[k] = v
			}
		}
		ids = append(ids, c.id(p))
	}
	for _, k := range about {
		delete(b, k)
	}
	par := dict{"mode": "active-backup", "mii-monitor-interval": 100}
	if lacp {
		par = dict{"mode": "802.3ad", "mii-monitor-interval": 100, "lacp-rate": "fast", "transmit-hash-policy": "layer3+4"}
	}
	// The team keeps the hardware address, so a reserved DHCP address stays the same.
	b["interfaces"], b["parameters"], b["macaddress"] = ids, par, from.mac
	c.section("bonds")[name] = b
}

func (c *planConf) split(team, to *Link, ports []*Link) {
	_, id, b := c.find(team)
	delete(c.section("bonds"), id)
	e := c.own(to)
	for k, v := range b {
		if k != "interfaces" && k != "parameters" && k != "macaddress" {
			e[k] = v
		}
	}
	for _, p := range ports {
		if p != to {
			c.own(p)["optional"] = true
		}
	}
}

func (c *planConf) files() (map[string]string, error) {
	for _, k := range planKinds {
		if len(c.section(k)) == 0 {
			delete(c.root["network"].(dict), k)
		}
	}
	var b strings.Builder
	b.WriteString("# Written by Platter.\n")
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(c.root); err != nil {
		return nil, err
	}
	return map[string]string{ourNetplan: b.String()}, nil
}

func (c *planConf) apply(down, up []string, gone string) []Step {
	plan := []Step{{}, brief(cmd("netplan", "generate"))}
	if gone != "" {
		plan = append(plan, try("ip", "link", "delete", gone))
	}
	return append(plan, brief(cmd("netplan", "apply")))
}

// ---- /etc/network/interfaces ----

// stanza is a keyword at the start of a line with everything that belongs to
// it, comments included, so what is not changed is written back as it was.
type stanza struct {
	before []string // comments and empty lines above it
	head   []string // the words of its first line
	body   []string
	raw    string // the first line itself, while nobody has changed it
}

type ifConf struct {
	at  map[string][]*stanza
	dns *string // what resolv.conf has to say, when that is up to Platter
}

var ifWords = map[string]bool{"auto": true, "iface": true, "mapping": true, "source": true, "source-directory": true,
	"template": true, "no-auto-down": true, "no-scripts": true, "rename": true}

func readIfaces() (*ifConf, error) {
	c := &ifConf{at: map[string][]*stanza{}}
	for f, s := range netFiles() {
		if strings.HasPrefix(f, "/etc/network/") {
			l, err := parseIfaces(s)
			if err != nil {
				return nil, fmt.Errorf("%s %w", f, err)
			}
			c.at[f] = l
		}
	}
	return c, nil
}

func parseIfaces(s string) (o []*stanza, err error) {
	var loose []string
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		f := strings.Fields(l)
		if strings.HasSuffix(l, "\\") {
			return nil, errors.New("has a line that goes on in the next one, which Platter cannot change safely")
		}
		switch {
		case len(f) == 0 || strings.HasPrefix(f[0], "#"):
			loose = append(loose, l)
		case ifWords[f[0]] || strings.HasPrefix(f[0], "allow-"):
			if f[0] == "mapping" || f[0] == "template" || f[0] == "rename" || len(f) > 4 && f[0] == "iface" {
				return nil, fmt.Errorf("uses %q, which Platter cannot change safely", l)
			}
			o = append(o, &stanza{before: loose, head: f, raw: l})
			loose = nil
		case len(o) == 0:
			return nil, fmt.Errorf("starts with %q, which makes no sense there", l)
		default:
			x := o[len(o)-1]
			x.body = append(append(x.body, loose...), l)
			loose = nil
		}
	}
	return append(o, &stanza{before: loose}), nil
}

func writeIfaces(l []*stanza) string {
	var o []string
	for _, s := range l {
		o = append(o, s.before...)
		if s.raw != "" {
			o = append(o, s.raw)
		} else if s.head != nil {
			o = append(o, strings.Join(s.head, " "))
		}
		o = append(o, s.body...)
	}
	return strings.TrimRight(strings.Join(o, "\n"), "\n") + "\n"
}

// inet finds the IPv4 part of a connection.
func (c *ifConf) inet(name string) *stanza {
	for _, f := range c.order() {
		for _, s := range c.at[f] {
			if len(s.head) == 4 && s.head[0] == "iface" && s.head[1] == name && s.head[2] == "inet" {
				return s
			}
		}
	}
	return nil
}

func (c *ifConf) order() (o []string) {
	if c.at[ifaceFile] != nil {
		o = append(o, ifaceFile)
	}
	for f := range c.at {
		if f != ifaceFile {
			o = append(o, f)
		}
	}
	return
}

func (s *stanza) opt(k string) string {
	for _, l := range s.body {
		if f := strings.Fields(l); len(f) > 1 && f[0] == k {
			return strings.Join(f[1:], " ")
		}
	}
	return ""
}

// drop removes options, and says what is left.
func (s *stanza) drop(ks ...string) {
	var keep []string
	for _, l := range s.body {
		f := strings.Fields(l)
		hit := false
		for _, k := range ks {
			hit = hit || len(f) > 0 && f[0] == k
		}
		if !hit {
			keep = append(keep, l)
		}
	}
	s.body = keep
}

func (c *ifConf) has(l *Link) bool { return c.inet(l.name) != nil }

func (c *ifConf) get(l *Link) (v Net) {
	s := c.inet(l.name)
	if s == nil {
		return
	}
	v.DHCP = s.head[3] == "dhcp"
	v.Addr, v.GW, v.DNS = s.opt("address"), s.opt("gateway"), s.opt("dns-nameservers")
	if m := s.opt("netmask"); m != "" && !strings.Contains(v.Addr, "/") {
		v.Addr += "/" + maskBits(m)
	}
	return
}

func maskBits(m string) string {
	a, err := netip.ParseAddr(m)
	if err != nil || !a.Is4() {
		return m
	}
	n := 0
	for _, b := range a.As4() {
		for ; b&0x80 != 0; b <<= 1 {
			n++
		}
	}
	return fmt.Sprint(n)
}

func (c *ifConf) add(s ...*stanza) {
	l := c.at[ifaceFile]
	s[0].before = append([]string{""}, s[0].before...)
	if n := len(l); n > 0 && l[n-1].head == nil { // the end of the file
		s[0].before = append(l[n-1].before, s[0].before...)
		l = l[:n-1]
	}
	c.at[ifaceFile] = append(l, s...)
}

func (c *ifConf) set(l *Link, v Net, main bool) {
	s := c.inet(l.name)
	if s == nil {
		s = &stanza{head: []string{"iface", l.name, "inet", "manual"}}
		start := "allow-hotplug"
		if l.kind != "" {
			start = "auto"
		}
		c.add(&stanza{head: []string{start, l.name}}, s)
	}
	s.raw = ""
	s.drop("address", "netmask", "broadcast", "network", "gateway", "dns-nameservers", "metric", "pointopoint")
	put := func(k, v string) { s.body = append(s.body, "\t"+k+" "+v) }
	switch {
	case v.DHCP:
		s.head[3] = "dhcp"
		if !main {
			put("metric", "5000") // so it does not become the way out
		}
	case v.Addr == "":
		s.head[3] = "manual"
	default:
		s.head[3] = "static"
		put("address", v.Addr)
		if main {
			put("gateway", v.GW)
			put("dns-nameservers", strings.Join(splitList(v.DNS), " "))
			c.resolv(v.DNS)
		}
	}
}

// resolv writes the DNS servers down, unless something here already turns the
// option above into that.
func (c *ifConf) resolv(dns string) {
	old, ours := netFiles()[resolvConf]
	if _, err := os.Lstat(resolvConf); errors.Is(err, fs.ErrNotExist) {
		ours = true // and a link belongs to something else
	}
	if !ours || exists("/usr/sbin/resolvconf") || exists("/sbin/resolvconf") {
		return
	}
	s := "# Written by Platter.\n"
	for _, l := range strings.Split(old, "\n") {
		if f := strings.Fields(l); len(f) > 1 && (f[0] == "search" || f[0] == "domain" || f[0] == "options") {
			s += l + "\n"
		}
	}
	for _, d := range splitList(dns) {
		s += "nameserver " + d + "\n"
	}
	c.dns = &s
}

// remarks hands back lines with a comment in them, and nothing for empty lines alone.
func remarks(l []string) []string {
	if strings.TrimSpace(strings.Join(l, "")) == "" {
		return nil
	}
	return l
}

// forget takes a card out of the files and hands back what was said about it.
func (c *ifConf) forget(name string) (o []*stanza) {
	for f, l := range c.at {
		var keep []*stanza
		var above []string // comments of what goes stay with the next one
		for _, s := range l {
			if len(s.head) > 1 && s.head[0] == "iface" && s.head[1] == name {
				above = append(above, remarks(s.before)...)
				s.before = nil
				o = append(o, s)
				continue
			}
			if len(s.head) > 1 && s.head[0] == "auto" || len(s.head) > 1 && strings.HasPrefix(s.head[0], "allow-") {
				var h []string
				for _, w := range s.head {
					if w != name {
						h = append(h, w)
					}
				}
				if len(h) == 1 {
					above = append(above, remarks(s.before)...)
					continue
				}
				if len(h) != len(s.head) {
					s.head, s.raw = h, ""
				}
			}
			s.before, above = append(above, s.before...), nil
			keep = append(keep, s)
		}
		c.at[f] = keep
	}
	return
}

func (c *ifConf) move(from, to string, opts []string) {
	var l []*stanza
	for _, s := range c.forget(from) {
		s.head[1], s.raw = to, ""
		l = append(l, s)
	}
	main := false
	for _, s := range l {
		main = main || s.head[2] == "inet"
	}
	if !main {
		l = append([]*stanza{{head: []string{"iface", to, "inet", "manual"}}}, l...)
	}
	for _, s := range l {
		if s.head[2] == "inet" {
			s.body = append(s.body, opts...)
			break
		}
	}
	c.add(append([]*stanza{{head: []string{"auto", to}}}, l...)...)
}

func (c *ifConf) team(name string, from *Link, ports []*Link, lacp bool) {
	var ids []string
	for _, p := range ports {
		ids = append(ids, p.name)
		if p != from {
			c.forget(p.name)
		}
	}
	mode := []string{"\tbond-mode active-backup"}
	if lacp {
		mode = []string{"\tbond-mode 802.3ad", "\tbond-lacp-rate fast", "\tbond-xmit-hash-policy layer3+4"}
	}
	// The team keeps the hardware address, so a reserved DHCP address stays the same.
	c.move(from.name, name, append([]string{"\thwaddress ether " + from.mac, "\tbond-slaves " + strings.Join(ids, " "), "\tbond-miimon 100"}, mode...))
}

func (c *ifConf) split(team, to *Link, ports []*Link) {
	for _, l := range c.at {
		for _, s := range l {
			if len(s.head) > 1 && s.head[0] == "iface" && s.head[1] == team.name {
				var keep []string
				for _, b := range s.body {
					if f := strings.Fields(b); len(f) > 0 && (strings.HasPrefix(f[0], "bond-") || strings.HasPrefix(f[0], "bond_") || f[0] == "slaves" || f[0] == "hwaddress") {
						continue
					}
					keep = append(keep, b)
				}
				s.body = keep
			}
		}
	}
	c.move(team.name, to.name, nil)
}

func (c *ifConf) files() (map[string]string, error) {
	o := map[string]string{}
	for f, l := range c.at {
		o[f] = writeIfaces(l)
	}
	if c.dns != nil {
		o[resolvConf] = *c.dns
	}
	return o, nil
}

func ifDown(names []string) (plan []Step) {
	for _, n := range names {
		plan = append(plan, brief(try("ifdown", "--force", n)), try("ip", "addr", "flush", "dev", n))
	}
	return
}

// ifUp starts connections in a scope of their own. The DHCP client stays behind,
// and must not go down with the service or login that happened to start it.
func ifUp(names []string) (plan []Step) {
	for _, n := range names {
		plan = append(plan, brief(cmd("systemd-run", "--quiet", "--collect", "--scope", "ifup", n)))
	}
	return
}

// apply takes the old connections down while the old files are still there,
// because those say how.
func (c *ifConf) apply(down, up []string, gone string) []Step {
	plan := ifDown(down)
	if gone != "" {
		plan = append(plan, try("ip", "link", "delete", gone))
	}
	plan = append(append(plan, Step{}), ifUp(up)...)
	if c.dns != nil {
		plan = append(plan, file(resolvConf, *c.dns, 0644)) // a DHCP client that stops can take it away
	}
	return plan
}
