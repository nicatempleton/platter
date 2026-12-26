package main

import (
	"fmt"
	"net/netip"
	"strings"
)

// The network screens: addresses, and teams of network cards.

func (a *App) netText() string {
	n := a.n
	if n.iface == "" {
		return "no way out"
	}
	s := n.net4.Addr + " on " + n.iface
	if n.net4.DHCP {
		s += ", from DHCP"
	}
	return s
}

func speed(mb int) string {
	switch {
	case mb <= 0:
		return ""
	case mb%1000 == 0:
		return fmt.Sprintf("%d Gb/s", mb/1000)
	case mb > 1000:
		return fmt.Sprintf("%.1f Gb/s", float64(mb)/1000)
	}
	return fmt.Sprintf("%d Mb/s", mb)
}

func (l *Link) state(n *NAS) string {
	var o []string
	add := func(s string) {
		if s != "" {
			o = append(o, s)
		}
	}
	if m := n.link(l.master); m != nil {
		add("part of " + m.name)
	} else if l.addr() == "" {
		add("no address")
	} else {
		add(l.addr())
	}
	if l.kind == "bond" {
		up := 0
		for _, p := range l.ports {
			if x := n.link(p); x != nil && x.carrier {
				up++
			}
		}
		add(fmt.Sprintf("%d of %s up", up, count(len(l.ports), "port", "ports")))
		if l.deaf {
			add("no LACP from the switch")
		}
		if len(l.idle) > 0 {
			add("the switch leaves out " + strings.Join(l.idle, " and "))
		}
	} else if !l.on {
		o = []string{"not in use"}
	} else if !l.carrier {
		add("no cable")
	} else {
		add(speed(l.speed))
	}
	return strings.Join(o, ", ")
}

func (a *App) network() {
	n := a.n
	c, why := readNetConf(n)
	if c == nil {
		a.push(&Viewer{title: "Network", lines: append(wrap(why, 80), "", "Now: "+a.netText())})
		return
	}
	var it []item
	spare := 0
	for _, l := range n.links {
		if l.kind != "" && l.kind != "bond" && !c.has(l) {
			continue // made by a VM host or containers, which look after it themselves
		}
		if l.kind == "" && l.master == "" && !l.under {
			spare++
		}
		it = append(it, item{l.name, l.state(n), func() {
			switch {
			case l.master != "":
				a.say("%s is part of %s, change it there", l.name, l.master)
			case l.kind == "bond" && c.has(l):
				a.push(&Menu{title: l.name, items: []item{
					{"Address", l.state(n), func() { a.push(a.address(l)) }},
					{"Split it up", "back to separate connections", func() { a.split(l) }},
				}})
			default:
				a.push(a.address(l))
			}
		}})
	}
	if spare >= 2 {
		it = append(it, item{"Team ports", "two or more working as one", func() { a.push(a.team()) }})
	}
	if len(it) == 0 {
		a.say("No network cards found")
		return
	}
	a.push(&Menu{title: "Network", items: it})
}

// overlaps names another connection that is on the same network already.
func (n *NAS) overlaps(l *Link, v Net) string {
	p, err := netip.ParsePrefix(v.Addr)
	if err != nil || v.DHCP {
		return ""
	}
	for _, o := range n.links {
		for _, x := range o.addrs {
			if q, err := netip.ParsePrefix(x); err == nil && o != l && q.Overlaps(p) {
				return o.name
			}
		}
	}
	return ""
}

func (a *App) address(l *Link) *Form {
	n := a.n
	// With no way out at all, whatever is set up now becomes it.
	main := l.main || n.mainLink() == nil
	now := Net{DHCP: l.dhcp, Addr: l.addr()}
	if c, _ := readNetConf(n); c != nil && c.has(l) {
		if g := c.get(l); now.Addr == "" || g.DHCP {
			now.DHCP = g.DHCP
			if now.Addr == "" {
				now.Addr = g.Addr
			}
		}
	}
	if l.main {
		now.GW, now.DNS = n.net4.GW, n.net4.DNS
	}
	opts, from := []string{"fixed address", "DHCP"}, 0
	if !main {
		opts = append(opts, "not used")
		if now.Addr == "" && !now.DHCP {
			from = 2
		}
	}
	if now.DHCP {
		from = 1
	}
	fixed := func(f *Form) bool { return f.get("Network").sel == 0 }
	way := func(f *Form) bool { return main && fixed(f) }
	return &Form{title: "Address of " + l.name, button: "continue", fields: []*Field{
		{label: "Network", kind: kChoice, opts: opts, sel: from},
		{label: "Address", kind: kText, text: now.Addr, show: fixed},
		{label: "Gateway", kind: kText, text: now.GW, show: way},
		{label: "DNS", kind: kText, text: now.DNS, show: way},
	}, note: func(*Form) string {
		if !main {
			return "The gateway and DNS stay on " + n.iface + ". This one only reaches its own network."
		}
		return "Network changes undo themselves unless you confirm them, so a typo can't lock you out."
	}, submit: func(f *Form) string {
		v := Net{}
		switch f.get("Network").sel {
		case 0:
			v.Addr = strings.TrimSpace(f.get("Address").text)
			if main {
				v.GW, v.DNS = strings.TrimSpace(f.get("Gateway").text), strings.Join(splitList(f.get("DNS").text), " ")
			}
			if e := checkNet(v, main); e != "" {
				return e
			}
		case 1:
			v.DHCP = true
		}
		was := now
		if was.DHCP {
			was = Net{DHCP: true}
		}
		if v == was {
			a.pop()
			a.say("Nothing changed")
			return ""
		}
		c, why := readNetConf(n)
		if c == nil {
			return why
		}
		c.set(l, v, main)
		plan, err := changeNetPlan(c, l.name+" on "+was.String(), l.name+" on "+v.String(), []string{l.name}, []string{l.name}, "", "")
		if err != nil {
			return oneLine(err.Error())
		}
		if !main && v != (Net{}) {
			plan = append(quietCards(), plan...)
		}
		text := []string{fmt.Sprintf("%s goes from %s to %s.", l.name, was, v)}
		if o := n.overlaps(l, v); o != "" {
			text = append(text, o+" is on that same network already. Two connections to one network confuse other machines, and make nothing faster. Team the ports instead.")
		}
		a.pop()
		a.changeNet("What will this network change break?", text, main || len(l.addrs) > 0, plan)
		return ""
	}}
}

func (a *App) team() *Form {
	n := a.n
	var ports []*Link
	var labels []string
	for _, l := range n.links {
		if l.kind == "" && l.master == "" && !l.under && !exists("/sys/class/net/"+l.name+"/wireless") {
			ports = append(ports, l)
			labels = append(labels, pad(l.name, 9)+l.state(n))
		}
	}
	picked := func(f *Form) (o []*Link) {
		for i, on := range f.get("Ports").on {
			if on {
				o = append(o, ports[i])
			}
		}
		return
	}
	// The team takes over from the port that matters most.
	lead := func(l []*Link) *Link {
		best := l[0]
		for _, x := range l {
			if x.main || !best.main && best.addr() == "" && x.addr() != "" {
				best = x
			}
		}
		return best
	}
	return &Form{title: "Team ports", button: "continue", fields: []*Field{
		{label: "Ports", kind: kMulti, opts: labels, on: make([]bool, len(ports))},
		{label: "How", kind: kList, opts: []string{"One works, the others stand by. Any switch will do", "All work together (LACP). The switch has to be set up for it"}},
	}, note: func(f *Form) string {
		l := picked(f)
		if len(l) < 2 {
			return "Pick two or more ports."
		}
		s := "The team takes over what " + lead(l).name + " has now. "
		if lead(l).addr() == "" {
			s = "None of these has an address, so give the team one afterwards. "
		}
		if f.get("How").sel == 1 {
			return s + "More machines at once go faster, but one copy still goes over one cable."
		}
		return s + "If a cable or port fails, another takes over within a second."
	}, submit: func(f *Form) string {
		l := picked(f)
		if len(l) < 2 {
			return "Pick two or more ports"
		}
		c, why := readNetConf(n)
		if c == nil {
			return why
		}
		if len(l) > 8 {
			return "Eight ports is the most"
		}
		from, name := lead(l), ""
		for i := 0; name == "" || n.link(name) != nil || exists("/sys/class/net/"+name); i++ {
			name = fmt.Sprintf("bond%d", i)
		}
		lacp := f.get("How").sel == 1
		var ids []string
		lost := []string{}
		for _, p := range l {
			ids = append(ids, p.name)
			if p != from && p.addr() != "" {
				lost = append(lost, p.addr()+" on "+p.name)
			}
		}
		c.team(name, from, l, lacp)
		was := "separate ports, " + from.name + " on " + (Net{Addr: from.addr()}).String()
		plan, err := changeNetPlan(c, was, name+", a team of "+strings.Join(ids, " and "), ids, []string{name}, name, "")
		if err != nil {
			return oneLine(err.Error())
		}
		text := []string{strings.Join(ids, " and ") + " become one connection called " + name + "."}
		if from.addr() != "" {
			text = append(text, "It keeps the address "+from.addr()+".")
		}
		if len(lost) > 0 {
			text = append(text, "These addresses go away: "+strings.Join(lost, ", ")+".")
		}
		if lacp {
			text = append(text, "Set up LACP on the switch for these ports first.")
		}
		shared := false
		for _, p := range l {
			shared = shared || p.addr() != ""
		}
		a.pop()
		a.changeNet("What will teaming these ports break?", text, shared, plan)
		return ""
	}}
}

func (a *App) split(l *Link) {
	n := a.n
	c, why := readNetConf(n)
	if c == nil {
		a.say("%s", why)
		return
	}
	var ports []*Link
	var to *Link
	for _, p := range l.ports {
		if x := n.link(p); x != nil {
			ports = append(ports, x)
			// The address has to go to a port with a cable in it.
			if to == nil || !to.carrier && x.carrier {
				to = x
			}
		}
	}
	if to == nil {
		a.say("%s has no ports", l.name)
		return
	}
	if l.under {
		a.say("Something else is built on top of %s, so it cannot go", l.name)
		return
	}
	c.split(l, to, ports)
	plan, err := changeNetPlan(c, l.name+", a team of "+strings.Join(l.ports, " and "), "separate ports, "+to.name+" on "+(Net{Addr: l.addr()}).String(),
		[]string{l.name}, []string{to.name}, "", l.name)
	if err != nil {
		a.say("%s", oneLine(err.Error()))
		return
	}
	text := []string{l.name + " goes away and " + to.name + " takes over its settings. The other ports are free again."}
	if l.lacp {
		text = append(text, "Turn LACP off on the switch for these ports as well.")
	}
	a.changeNet("What will splitting "+l.name+" break?", text, l.addr() != "", plan)
}

// teamTrouble finds teams that run on fewer ports than they should.
func (n *NAS) teamTrouble() map[string]*Alert {
	o := map[string]*Alert{}
	for _, l := range n.links {
		if l.kind != "bond" || !l.on {
			continue
		}
		var out []string
		for _, p := range l.ports {
			if x := n.link(p); x == nil || !x.carrier {
				out = append(out, p)
			}
		}
		if len(out) > 0 && len(out) == len(l.ports) {
			o["net-port:"+l.name+":all"] = &Alert{Sev: "bad", Text: l.name + " has no connection left",
				Detail: "None of its ports (" + strings.Join(out, ", ") + ") has a working cable. Check the switch first, since they all went."}
		} else if len(out) > 0 {
			o["net-port:"+l.name+":"+strings.Join(out, ",")] = &Alert{Sev: "warn", Text: l.name + " lost " + strings.Join(out, " and "),
				Detail: "The other ports carry on, so everything still works. Check the cable and the switch port."}
		}
		if l.deaf && len(l.ports) > 1 && len(out) < len(l.ports) {
			o["net-lacp:"+l.name] = &Alert{Sev: "warn", Text: l.name + " gets no LACP from the switch",
				Detail: "Only one of its ports is used until LACP is set up for these ports on the switch."}
		}
		if len(l.idle) > 0 {
			o["net-idle:"+l.name+":"+strings.Join(l.idle, ",")] = &Alert{Sev: "warn", Text: l.name + " runs without " + strings.Join(l.idle, " and "),
				Detail: "The cable is fine, but the switch does not count it as part of the team. The other ports carry on. Check on the switch that LACP is on for all of these ports, in the same group."}
		}
	}
	return o
}
