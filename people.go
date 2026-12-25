package main

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
)

// ---- People ----

func (a *App) peopleMenu() {
	n := a.n
	var it []item
	for _, p := range n.cfg.People {
		c := 0
		for _, s := range n.cfg.Shares {
			if s.SMB && s.Access[p.Name] > 0 {
				c++
			}
		}
		desc := "can use " + count(c, "share", "shares")
		home := "none"
		if h := n.home(p.Name); h != nil && h.c().SMB {
			home = size(h.used) + " used"
			if h.missing {
				home = "missing"
			}
			desc += ", one is their home"
		}
		it = append(it, item{p.Name, desc, func() {
			a.push(&Menu{title: p.Name, items: []item{
				{"New password", "", func() { a.password(p.Name) }},
				{"Home folder", home, func() { a.push(a.homeForm(p.Name)) }},
				{"Remove", "their access goes, the files stay", func() {
					plan := dropPerson(a.n.cfg.clone(), p.Name)
					a.push(&Confirm{title: "Remove " + p.Name + "?", danger: true, text: []string{"They lose access to every share. No files are deleted, also not in their home folder."},
						cmds: show(plan), yes: func() { a.run(plan, p.Name+" is gone", nil) }})
				}},
			}})
		}})
	}
	it = append(it, item{"Add someone", "a name and a password, nothing else", func() {
		a.push(&Form{title: "Add someone", button: "add", fields: append([]*Field{{label: "Name", kind: kText}, {label: "Password", kind: kText, secret: true}}, a.homeFields(false, 0)...),
			note: func(f *Form) string {
				if s := a.homeNote(f, f.get("Name").text); s != "" {
					return s
				}
				return "They start with no access. Give them some from each share. They can use shares but not log in to this server."
			},
			submit: func(f *Form) string {
				name, pass := f.get("Name").text, f.get("Password").text
				if !goodName.MatchString(name) || name == "guests" || name == owner {
					return nameHelp
				}
				if a.n.cfg.person(name) {
					return name + " is already here"
				}
				if u, err := user.Lookup(name); err == nil {
					if id, _ := strconv.Atoi(u.Uid); id < 1000 || id >= 60000 {
						return "This server uses that name itself"
					}
				} else if _, err := user.LookupGroup(name); err == nil {
					return "This server uses that name itself"
				}
				if !plainText.MatchString(pass) {
					return "They need a password"
				}
				c := a.n.cfg.clone()
				plan := addPerson(c, name, pass)
				if f.get(homeBox).on[0] {
					more, e := a.homeOn(c, f, name)
					if e != "" {
						return e
					}
					plan = append(plan, more...)
				}
				a.pop()
				a.run(plan, name+" added", nil)
				return ""
			}})
	}})
	a.push(&Menu{title: "People", items: it})
}

// ---- Home folders ----

// A home folder is a share like any other, in one place that is picked once.
// Only its owner has access, and nobody else sees that it is there.

const homeBox = "Home folder"

// homeOf says whose home folder something is.
func (c *Config) homeOf(path string) string {
	if c.Homes == "" {
		return ""
	}
	who, ok := strings.CutPrefix(path, c.Homes+"/")
	if !ok || strings.Contains(who, "/") {
		return ""
	}
	return who
}

func (n *NAS) home(who string) *Share {
	if n.cfg.Homes == "" {
		return nil
	}
	return n.byPath(n.cfg.Homes + "/" + who)
}

// homesFixed says if there are home folders already, so the place for them stays.
func (n *NAS) homesFixed() bool {
	for path := range n.cfg.Shares {
		if n.cfg.homeOf(path) != "" {
			return true
		}
	}
	return false
}

func (a *App) homeFields(on bool, limit float64) []*Field {
	n := a.n
	yes := func(f *Form) bool { return f.get(homeBox).on[0] }
	first := func(f *Form) bool { return yes(f) && !n.homesFixed() }
	var pools []string
	for _, p := range n.pools {
		pools = append(pools, p.name)
	}
	l, dir := "", "homes"
	sel := 0
	if limit > 0 {
		l = fmt.Sprintf("%.6g", limit)
	}
	if p, d, ok := strings.Cut(n.cfg.Homes, "/"); ok {
		dir = d
		for i, x := range pools {
			if x == p {
				sel = i
			}
		}
	}
	return []*Field{
		{label: homeBox, kind: kToggle, on: []bool{on}},
		{label: "Limit in GB", kind: kText, text: l, show: yes, hint: "Empty for no limit."},
		{label: "Where all home folders go. You pick this once", kind: kInfo, show: first},
		{label: "Pool", kind: kChoice, opts: pools, sel: sel, show: first},
		{label: "Folder", kind: kText, text: dir, show: first},
	}
}

func (a *App) homeNote(f *Form, who string) string {
	if !f.get(homeBox).on[0] {
		return ""
	}
	if len(a.n.pools) == 0 {
		return "Home folders need a pool first."
	}
	if who == "" {
		who = "their name"
	}
	return "A private folder that shows up over SMB as " + who + ". Nobody else can open it or see it, except whoever runs this server."
}

// homeOn plans a home folder with what the form says. One that is there from
// before is given back with everything in it.
func (a *App) homeOn(c *Config, f *Form, who string) ([]Step, string) {
	n := a.n
	limit := 0.0
	if s := strings.TrimSpace(f.get("Limit in GB").text); s != "" {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || !(v >= 1 && v < 1e7) {
			return nil, "The limit should be a number of GB, 1 or more, or empty"
		}
		limit = v
	}
	if len(n.pools) == 0 {
		return nil, "Make a pool first"
	}
	if !n.homesFixed() {
		dir := f.get("Folder").text
		if !goodName.MatchString(dir) {
			return nil, "Give the folder a short name: lowercase letters, digits and dashes"
		}
		c.Homes = n.pools[f.get("Pool").sel].name + "/" + dir
		if s := n.byPath(c.Homes); s != nil && (s.block || s.c().SMB || s.c().NFS) {
			return nil, c.Homes + " is in use as a share, pick another name"
		}
		delete(c.Shares, c.Homes)
	}
	pool, dir, _ := strings.Cut(c.Homes, "/")
	if n.pool(pool) == nil {
		return nil, "Home folders are on " + pool + ", which is not here"
	}
	path := c.Homes + "/" + who
	s := c.Shares[path]
	if s == nil {
		if e := a.shareName(who); e != "" {
			return nil, e + ", and the home folder would have that name"
		}
		s = &ShareCfg{Name: who}
		s.defaults()
		c.Shares[path] = s
	}
	s.SMB, s.Private, s.Access = true, true, map[string]int{who: accWrite}

	where := func(ds string) string {
		out, err := read("zfs", "list", "-H", "-t", "filesystem", "-o", "mountpoint", ds)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	var plan []Step
	top := where(c.Homes)
	if top == "" {
		top = strings.TrimRight(n.poolMount(pool), "/") + "/" + dir
		plan = append(plan, cmd("zfs", "create", c.Homes))
	}
	mount := where(path)
	if mount == "" {
		mount = top + "/" + who
		plan = append(plan, cmd("zfs", "create", path), cmd("chown", owner+":"+owner, mount))
	} else if h := n.home(who); h != nil && !h.mounted {
		return nil, path + " is there but not mounted"
	} else if strings.HasPrefix(mount, "/") && !ownedByUs(mount) {
		plan = append(plan, takeOver(path, mount)...)
	}
	if !strings.HasPrefix(mount, "/") || systemDir(mount) || !safePath.MatchString(mount[1:]) {
		return nil, "Platter cannot share a folder at " + mount
	}
	quota := "refquota=none"
	if limit > 0 {
		quota = fmt.Sprintf("refquota=%dM", int(limit*1024))
	}
	plan = append(plan, cmd("zfs", "set", quota, path)) // first, because a full one refuses everything else
	if st, err := os.Stat(mount); err != nil || st.Mode().Perm() != 0700 {
		plan = append(plan, cmd("chmod", "0700", mount))
	}
	m := map[string]string{path: mount}
	for k, v := range n.cfg.mounts {
		if k != path {
			m[k] = v
		}
	}
	c.mounts = m
	return append(plan, publish(c)...), ""
}

// homeForm is the checkbox for somebody who is here already.
func (a *App) homeForm(who string) *Form {
	n := a.n
	h := n.home(who)
	on, limit := h != nil && h.c().SMB, 0.0
	if h != nil {
		limit = h.limitG
	}
	return &Form{title: "Home folder of " + who, button: "continue", fields: a.homeFields(on, limit),
		note: func(f *Form) string {
			if on && !f.get(homeBox).on[0] {
				return "It stops being shared. The files and snapshots stay, and ticking this again brings it back. To delete it, press d on it in shares."
			}
			if !on && h != nil && f.get(homeBox).on[0] {
				return who + " gets back the home folder from before, with " + size(h.used) + " in it."
			}
			return a.homeNote(f, who)
		},
		submit: func(f *Form) string {
			c := n.cfg.clone()
			if h != nil && h.missing {
				return "It is on " + h.pool + ", which is not here"
			}
			if f.get(homeBox).on[0] {
				plan, e := a.homeOn(c, f, who)
				if e != "" {
					return e
				}
				text := "Snapshots are on by default: " + defaultsText + "."
				if h != nil {
					text = ""
				}
				a.pop()
				a.confirmSave("the home folder of "+who, plan, text)
				return ""
			}
			a.pop()
			if !on {
				a.say("Nothing changed")
				return ""
			}
			c.Shares[h.path].SMB = false
			c.Shares[h.path].Access = nil
			plan := publish(c)
			if c.any(hasSMB) {
				plan = append(plan, try("smbcontrol", "smbd", "close-share", h.c().Name))
			}
			a.ifUsed(h, "What will this break?", who+" is cut off straight away.", func() {
				a.push(&Confirm{title: "Stop sharing the home folder of " + who + "?", text: []string{"The files stay."}, cmds: show(plan),
					yes: func() { a.run(plan, "Not shared any more", nil) }})
			})
			return ""
		}}
}
