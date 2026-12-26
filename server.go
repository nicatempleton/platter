package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Looking after the server itself: updates, restarting, and who gets in over SSH.

// ---- Updates ----

const (
	updatesPath = varDir + "/updates.json"
	aptAuto     = "/etc/apt/apt.conf.d/90platter"
)

type Update struct {
	Name, Was, Now string
	Security       bool
}

// UpdateFile is what `platter updates` saw the last time.
type UpdateFile struct {
	At      time.Time
	List    []Update
	Restart string // why a restart is needed
	NoZFS   string // the newest kernel, when ZFS was not built for it
}

var instLine = regexp.MustCompile(`^Inst (\S+) (?:\[(\S+)\] )?\((\S+) (.*)\)`)

// parseUpdates reads what apt-get -s says it would do.
func parseUpdates(out string) (l []Update, held int) {
	back := false
	for _, s := range strings.Split(out, "\n") {
		if m := instLine.FindStringSubmatch(s); m != nil {
			l = append(l, Update{m[1], m[2], m[3], strings.Contains(m[4], "-Security:")})
		}
		if !strings.HasPrefix(s, " ") {
			back = strings.Contains(s, "kept back")
		} else if back {
			held += len(strings.Fields(s))
		}
	}
	return
}

// upgradeArgs never removes a package to make room for another.
var upgradeArgs = []string{"upgrade", "--with-new-pkgs", "-y", "-o", "Dpkg::Options::=--force-confold", "-o", "DPkg::Lock::Timeout=300"}

func waitingUpdates() ([]Update, int, error) {
	out, err := read("apt-get", "-s", "-o", "Debug::NoLocking=1", "upgrade", "--with-new-pkgs")
	if err != nil {
		return nil, 0, err
	}
	l, held := parseUpdates(string(out))
	return l, held, nil
}

func security(l []Update) (n int) {
	for _, u := range l {
		if u.Security {
			n++
		}
	}
	return
}

// verLess compares versions the way people read them: 6.12.9 before 6.12.10.
func verLess(a, b string) bool {
	num := regexp.MustCompile(`\d+|\D+`)
	x, y := num.FindAllString(a, -1), num.FindAllString(b, -1)
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] == y[i] {
			continue
		}
		p, e1 := strconv.Atoi(x[i])
		q, e2 := strconv.Atoi(y[i])
		if e1 == nil && e2 == nil {
			return p < q
		}
		return x[i] < y[i]
	}
	return len(x) < len(y)
}

// nextKernel is the one the server starts with next time.
func nextKernel() string {
	var l []string
	for _, f := range glob("/boot/vmlinuz-*") {
		l = append(l, strings.TrimPrefix(f, "/boot/vmlinuz-"))
	}
	if len(l) == 0 {
		return ""
	}
	return slices.MaxFunc(l, func(a, b string) int {
		if verLess(a, b) {
			return -1
		}
		return 1
	})
}

// noZFS names the next kernel when it could not open any pool.
func noZFS() string {
	k := nextKernel()
	if k == "" {
		return ""
	}
	if _, err := read("modinfo", "-k", k, "-n", "zfs"); err != nil {
		return k
	}
	return ""
}

// restartWhy says what is installed but not running yet.
func restartWhy() string {
	var o []string
	run := readStr("/proc/sys/kernel/osrelease")
	if k := nextKernel(); k != "" && k != run && verLess(run, k) {
		o = append(o, "kernel")
	} else if out, err := read("dpkg-query", "-W", "-f", "${Version}", "linux-image-"+run); err == nil && !strings.Contains(readStr("/proc/version"), " "+string(out)+" ") {
		o = append(o, "kernel")
	}
	if on := readStr("/sys/module/zfs/version"); on != "" {
		if out, err := read("modinfo", "-F", "version", "zfs"); err == nil && strings.TrimSpace(string(out)) != on {
			o = append(o, "ZFS")
		}
	}
	if len(o) == 0 && exists("/run/reboot-required") {
		o = append(o, "system")
	}
	return strings.Join(o, " and ")
}

// updates is `platter updates`, once a day: look for updates and say so when
// there is something new. It installs nothing.
func updates() error {
	unlock, err := lock("updates")
	if err != nil {
		return err
	}
	defer unlock()
	var was UpdateFile
	loadJSON(updatesPath, &was)
	_, off := runCmd(5*time.Minute, "", []string{"apt-get", "update"})
	now, err := lookUpdates()
	if err != nil {
		return err
	}
	if off != nil {
		logLine("updates: %s", oneLine(off.Error())) // offline is no reason to forget the rest
	}
	if err := saveJSON(updatesPath, now, 0600); err != nil {
		return err
	}
	return raise(collect(), updateAlerts(was, *now, autoUpdates()))
}

func lookUpdates() (*UpdateFile, error) {
	l, _, err := waitingUpdates()
	if err != nil {
		return nil, err
	}
	return &UpdateFile{time.Now(), l, restartWhy(), noZFS()}, nil
}

func updateAlerts(was, now UpdateFile, auto bool) (o []*Alert) {
	old := map[string]bool{}
	for _, u := range was.List {
		old[u.Name+u.Now] = true
	}
	var fresh []string
	for _, u := range now.List {
		if u.Security && !old[u.Name+u.Now] {
			fresh = append(fresh, u.Name)
		}
	}
	where := " Open this server in the menu, then updates."
	switch {
	case len(fresh) > 0 && !auto:
		names := strings.Join(fresh[:min(5, len(fresh))], ", ")
		if len(fresh) > 5 {
			names += " and others"
		}
		o = append(o, &Alert{Sev: "warn", Text: count(len(fresh), "new security update", "new security updates"), Detail: names + "." + where})
	case len(now.List) > 0 && len(was.List) == 0:
		o = append(o, &Alert{Sev: "info", Text: count(len(now.List), "update is", "updates are") + " waiting", Detail: strings.TrimSpace(where)})
	}
	if now.NoZFS != "" && was.NoZFS != now.NoZFS {
		o = append(o, &Alert{Sev: "bad", Text: "Do not restart yet: the new kernel has no ZFS", Detail: "ZFS was not built for " + now.NoZFS + ", so no pool would come up." + where + " That tries again."})
	} else if now.Restart != "" && was.Restart == "" {
		o = append(o, &Alert{Sev: "info", Text: "A restart finishes the updates", Detail: "The new " + now.Restart + " is only used after a restart. There is no hurry unless it was a security update."})
	}
	return
}

func autoUpdates() bool {
	if !exists("/usr/bin/unattended-upgrade") {
		return false
	}
	out, _ := read("apt-config", "dump", "--format", "%v%n", "APT::Periodic::Unattended-Upgrade")
	v := strings.TrimSpace(string(out))
	return v != "" && v != "0"
}

func (a *App) updatesText() string {
	var f UpdateFile
	if loadJSON(updatesPath, &f); f.At.IsZero() {
		return "not checked yet"
	}
	s := "none waiting"
	if len(f.List) > 0 {
		s = count(len(f.List), "waiting", "waiting")
		if n := security(f.List); n > 0 {
			s += fmt.Sprintf(", %d for security", n)
		}
	}
	return s + ", checked " + ago(f.At)
}

func (a *App) updatesMenu() {
	auto := autoUpdates()
	state := "off"
	if auto {
		state = "on"
	}
	a.push(&Menu{title: "Updates", items: []item{
		{"Look and install", a.updatesText(), func() {
			a.run([]Step{{argv: []string{"apt-get", "-o", "DPkg::Lock::Timeout=120", "update"}, limit: 5 * time.Minute}}, "", a.offerUpdates)
		}},
		{"Security by itself", state, func() { a.autoUpdate(!auto) }},
	}})
}

func (a *App) autoUpdate(on bool) {
	var plan []Step
	v, title := "0", "Stop installing security updates by itself?"
	text := "Platter still tells you when there are any."
	if on {
		v, title = "1", "Install security updates by itself?"
		text = "Debian installs them early each morning. Samba, NFS or iSCSI restart when they are among them, which can stop a copy that is running. The server itself is never restarted."
		if !exists("/usr/bin/unattended-upgrade") {
			plan = append(plan, cmd("apt-get", "install", "-y", "--no-install-recommends", "-o", "DPkg::Lock::Timeout=300", "unattended-upgrades"))
		}
	}
	plan = append(plan, file(aptAuto, "// Written by Platter.\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \""+v+"\";\n", 0644))
	a.push(&Confirm{title: title, text: []string{text}, cmds: show(plan), yes: func() { a.run(plan, "Saved", nil) }})
}

// kernelStep makes sure the next restart brings the pools back.
func kernelStep() Step {
	return do("check that ZFS is ready for the next restart, and build it if not", func() error {
		k := noZFS()
		if k == "" {
			return nil
		}
		_, err := runCmd(time.Hour, "", []string{"dkms", "autoinstall", "-k", k})
		if noZFS() == "" {
			return nil
		}
		why := "dkms says nothing about why"
		if err != nil {
			why = err.Error()
		}
		return errors.New("ZFS could not be built for the new kernel " + k + ". Everything runs on as it is, but do NOT restart, or no pool comes up. Is linux-headers-" + k + " installed?\n" + why)
	})
}

func updatePlan() []Step {
	return []Step{
		{argv: []string{"dpkg", "--force-confold", "--configure", "-a"}, limit: 3 * time.Hour}, // in case the last one was cut short
		{argv: append([]string{"apt-get"}, upgradeArgs...), limit: 3 * time.Hour},              // building ZFS on a slow machine takes a while
		kernelStep(),
		do("note what is left", func() error {
			f, err := lookUpdates()
			if err != nil {
				return err
			}
			return seen(*f)
		}),
	}
}

// seen remembers what somebody saw in the app, so no alert repeats it. A
// kernel without ZFS is worth repeating.
func seen(f UpdateFile) error {
	var was UpdateFile
	loadJSON(updatesPath, &was)
	f.NoZFS = was.NoZFS
	return saveJSON(updatesPath, f, 0600)
}

func (a *App) offerUpdates() {
	t := a.t
	list, held, err := waitingUpdates()
	if err != nil {
		a.push(&Viewer{title: "Updates", lines: append([]string{"== apt-get does not know"}, wrap(err.Error(), 80)...)})
		return
	}
	bad := noZFS()
	seen(UpdateFile{At: time.Now(), List: list, Restart: restartWhy()})
	if len(list) == 0 && bad == "" {
		s := "Everything is up to date"
		if held > 0 {
			s += ", except " + count(held, "package", "packages") + " Debian holds back"
		}
		if w := restartWhy(); w != "" {
			s += ". A restart puts the new " + w + " to use"
		}
		a.say("%s", s)
		return
	}
	var l [][]seg
	if bad != "" {
		l = append(l, a.para("ZFS is not built for the kernel "+bad+" yet. This tries again. Do not restart before it worked.", t.bad)...)
	}
	touches := func(names ...string) bool {
		return slices.ContainsFunc(list, func(u Update) bool {
			return slices.ContainsFunc(names, func(s string) bool { return strings.HasPrefix(u.Name, s) })
		})
	}
	var used []*Share
	for _, s := range a.n.shares {
		if len(s.clients) > 0 {
			used = append(used, s)
		}
	}
	if touches("samba", "smbd", "nfs-", "targetcli", "python3-rtslib", "libc6") {
		l = append(l, a.para("Sharing restarts along the way. A copy that is running can stop.", t.warn)...)
	}
	if touches("linux-image", "zfs-") {
		l = append(l, a.para("The kernel or ZFS is among them. Building ZFS takes a few minutes, and the new one is used after a restart. You pick when.", t.warn)...)
	}
	if held > 0 {
		l = append(l, a.para(count(held, "package is", "packages are")+" held back by Debian and stay as they are.", t.dim)...)
	}
	if len(l) > 0 {
		l = append(l, nil)
	}
	for _, u := range list {
		c, s := t.dim, ""
		if u.Security {
			c, s = t.warn, "security"
		}
		was := u.Was
		if was == "" {
			was = "new"
		}
		l = append(l, []seg{{pad(u.Name, 34), t.title, true}, {pad(was, 18) + " ", t.dim, false}, {pad(u.Now, 20) + " ", t.fg, false}, {s, c, false}})
	}
	if len(used) > 0 {
		l = append(append(l, nil), a.depends(used)...)
	}
	plan := updatePlan()
	title, button := "Install "+count(len(list), "update", "updates")+"?", "install"
	if len(list) == 0 {
		title, button = "Build ZFS for the new kernel?", "build it"
	}
	a.push(&Impact{title: title, lines: l, cmds: show(plan), button: button, yes: func() {
		a.run(plan, "", func() {
			if w := restartWhy(); w != "" {
				a.say("Up to date. The new %s is used after a restart", w)
				return
			}
			a.say("Up to date")
		})
	}})
}

// ---- Restart and shut down ----

func (a *App) power(off bool) {
	n, t := a.n, a.t
	word, verb, plan := "Restart", "restarting", []Step{cmd("systemctl", "reboot")}
	if off {
		word, verb, plan = "Shut down", "shutting down", []Step{cmd("systemctl", "poweroff")}
	}
	if pending() != nil {
		a.say("Answer the question about the network first")
		return
	}
	var l [][]seg
	if k := noZFS(); k != "" {
		l = append(l, a.para("ZFS is not built for the kernel "+k+" that starts next, so NO POOL WOULD COME UP. Go to updates first.", t.bad)...)
	}
	var used []*Share
	for _, s := range n.shares {
		if len(s.clients) > 0 {
			used = append(used, s)
		}
	}
	if len(used) == 0 {
		l = append(l, a.para("Nobody is connected to a share.", t.ok)...)
	} else {
		l = append(l, a.para("Everything below is cut off.", t.warn)...)
	}
	if hasBlock(used) {
		l = append(l, a.para("An iSCSI disk is a VM's hard drive. Shut those VMs down first, or they will crash.", t.bad)...)
	}
	for _, p := range n.pools {
		if p.job != nil {
			l = append(l, a.para("The "+p.job.kind+" on "+p.name+" goes on afterwards.", t.fg)...)
		}
	}
	if off {
		l = append(l, a.para("Somebody has to switch it on again by hand.", t.fg)...)
	}
	if len(used) > 0 {
		l = append(append(l, nil), a.depends(used)...)
	}
	a.push(&Impact{title: "What will " + verb + " break?", lines: l, cmds: show(plan), button: strings.ToLower(word), yes: func() {
		a.run(plan, a.n.host+" is "+verb, nil)
	}})
}

// ---- SSH ----

const sshConf = "/etc/ssh/sshd_config.d/10-platter.conf"

// Login is an account that can run this server: root, or one that may use sudo.
type Login struct {
	name, home string
	uid, gid   int
	password   bool // has one
	keys       []SSHKey
}

type SSHKey struct {
	line, print, kind, note string
	limited                 bool // only runs one command
	used                    bool // somebody got in with it
}

type SSH struct {
	password bool
	root     string // no, key or yes
	pubkey   bool
	logins   []*Login
}

func (l *Login) file() string { return l.home + "/.ssh/authorized_keys" }

func fingerprint(line string) (print, kind string, err error) {
	out, err := runCmd(5*time.Second, line+"\n", []string{"ssh-keygen", "-lf", "-"})
	if err != nil {
		return "", "", err
	}
	f := strings.Fields(string(out))
	if len(f) < 3 {
		return "", "", errors.New("not a key")
	}
	return f[1], strings.Trim(f[len(f)-1], "()"), nil
}

var keyBody = regexp.MustCompile(`(?:^|\s)((?:ssh-|ecdsa-|sk-)[\w@.-]+ [A-Za-z0-9+/=]+)(?:\s+(.*))?$`)

func parseKeys(data string) (o []SSHKey) {
	for _, s := range strings.Split(data, "\n") {
		s = strings.TrimSpace(s)
		m := keyBody.FindStringSubmatch(s)
		if s == "" || s[0] == '#' || m == nil {
			continue
		}
		k := SSHKey{line: s, note: m[2], limited: strings.Contains(s[:strings.Index(s, m[1])], "command=")}
		var err error
		if k.print, k.kind, err = fingerprint(m[1]); err == nil {
			o = append(o, k)
		}
	}
	return
}

var accepted = regexp.MustCompile(`Accepted publickey for (\S+) from .* (SHA256:\S+)`)

// readSSH looks at what sshd really does, whatever file that comes from.
func readSSH() (*SSH, error) {
	out, err := read("sshd", "-T")
	if err != nil {
		return nil, err
	}
	v := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if k, x, ok := strings.Cut(l, " "); ok && v[k] == "" {
			v[k] = x
		}
	}
	s := &SSH{password: v["passwordauthentication"] == "yes" || v["kbdinteractiveauthentication"] == "yes", pubkey: v["pubkeyauthentication"] != "no"}
	s.root = map[string]string{"yes": "yes", "without-password": "key", "prohibit-password": "key"}[v["permitrootlogin"]]
	if s.root == "" {
		s.root = "no"
	}
	used := map[string]bool{}
	out, _ = read("journalctl", "-t", "sshd", "-t", "sshd-session", "-g", "Accepted publickey", "-o", "cat", "--no-pager", "--since", "-90d")
	for _, m := range accepted.FindAllStringSubmatch(string(out), -1) {
		used[m[1]+" "+m[2]] = true
	}
	h, err := os.Open("/etc/passwd")
	if err != nil {
		return nil, err
	}
	defer h.Close()
	for sc := bufio.NewScanner(h); sc.Scan(); {
		f := strings.Split(sc.Text(), ":")
		if len(f) < 7 || strings.HasSuffix(f[6], "/nologin") || strings.HasSuffix(f[6], "/false") {
			continue
		}
		l := &Login{name: f[0], home: f[5]}
		l.uid, _ = strconv.Atoi(f[2])
		l.gid, _ = strconv.Atoi(f[3])
		if l.uid != 0 {
			if l.uid < 1000 || l.uid >= 60000 {
				continue
			}
			if out, err := read("sudo", "-n", "-l", "-U", l.name); err != nil || !strings.Contains(string(out), "may run the following") {
				continue
			}
		}
		if out, err := read("passwd", "-S", l.name); err == nil {
			w := strings.Fields(string(out))
			l.password = len(w) > 1 && w[1] == "P"
		}
		l.keys = parseKeys(readRaw(l.file()))
		for i := range l.keys {
			l.keys[i].used = used[l.name+" "+l.keys[i].print]
		}
		s.logins = append(s.logins, l)
	}
	return s, nil
}

// waysIn lists who can still get in and run this server. A key only counts
// once somebody got in with it.
func (s *SSH) waysIn() (o []string) {
	for _, l := range s.logins {
		if l.uid == 0 && s.root == "no" {
			continue
		}
		way := s.password && l.password && (l.uid != 0 || s.root == "yes")
		for _, k := range l.keys {
			way = way || s.pubkey && k.used && !k.limited
		}
		if way {
			o = append(o, l.name)
		}
	}
	return
}

func (s *SSH) text() string {
	o := "keys only"
	if s.password {
		o = "keys and passwords"
	}
	return o
}

func (a *App) sshMenu() {
	s, err := readSSH()
	if err != nil {
		a.push(&Viewer{title: "SSH", lines: append([]string{"== sshd does not answer"}, wrap(err.Error(), 80)...)})
		return
	}
	it := []item{{"Who gets in", s.text(), func() { a.push(a.sshForm(s)) }}}
	for _, l := range s.logins {
		if l.uid == 0 && s.root == "no" && len(l.keys) == 0 {
			continue
		}
		it = append(it, item{"Keys of " + l.name, count(len(l.keys), "key", "keys"), func() { a.keysMenu(s, l) }})
	}
	a.push(&Menu{title: "SSH", items: it})
}

const provedHint = "Log in once with a key first, so it is certain that works"

func (a *App) sshForm(s *SSH) *Form {
	opts, sel := []string{"never", "with a key"}, 0
	if s.root == "yes" {
		opts = append(opts, "with a key or password")
	}
	vals := []string{"no", "key", "yes"}
	sel = slices.Index(vals, s.root)
	return &Form{title: "Who gets in over SSH", button: "continue",
		fields: []*Field{{label: "Passwords", kind: kToggle, on: []bool{s.password}}, {label: "Root may log in", kind: kChoice, opts: opts, sel: sel}},
		note: func(f *Form) string {
			if f.get("Passwords").on[0] {
				return "Passwords can be guessed from anywhere that reaches this server. Keys cannot."
			}
			return "Only people with a key get in. This is about SSH only, shares keep their own passwords."
		},
		submit: func(f *Form) string {
			want := *s
			want.password, want.root = f.get("Passwords").on[0], vals[f.get("Root may log in").sel]
			if want.password == s.password && want.root == s.root {
				a.pop()
				a.say("Nothing changed")
				return ""
			}
			if len(want.waysIn()) == 0 {
				return "Then nobody could get in to run this server. " + provedHint
			}
			plan := sshPlan(&want)
			a.pop()
			a.push(&Confirm{title: "Change who gets in over SSH?", text: []string{"Can still get in: " + strings.Join(want.waysIn(), ", ") + ". Connections that are open stay open, so try a second one before you close this."},
				cmds: show(plan), yes: func() { a.run(plan, "Saved. Try a second connection before you close this one", nil) }})
			return ""
		}}
}

func sshPlan(want *SSH) []Step {
	pw := "no"
	if want.password {
		pw = "yes"
	}
	root := map[string]string{"no": "no", "key": "prohibit-password", "yes": "yes"}[want.root]
	body := "# Written by Platter.\nPasswordAuthentication " + pw + "\nKbdInteractiveAuthentication no\nPermitRootLogin " + root + "\n"
	old, had := readRaw(sshConf), exists(sshConf)
	return []Step{
		file(sshConf, body, 0644),
		do("sshd -t, and put the old file back if sshd does not take it", func() error {
			got, err := readSSH() // sshd -T checks everything first
			if err == nil && (got.password != want.password || got.root != want.root) {
				err = errors.New("another file in /etc/ssh says something else and wins")
			}
			if err != nil {
				if had {
					writeFile(sshConf, []byte(old), 0644)
				} else {
					os.Remove(sshConf)
				}
				return errors.New("Nothing changed. " + err.Error())
			}
			return nil
		}),
		cmd("systemctl", "try-reload-or-restart", "ssh.service"),
	}
}

func (a *App) keysMenu(s *SSH, l *Login) {
	var it []item
	for i, k := range l.keys {
		name := k.note
		if name == "" {
			name = "no name"
		}
		desc := k.kind + " " + k.print
		if k.used {
			desc = "used, " + desc
		}
		it = append(it, item{name, desc, func() { a.dropKey(s, l, i) }})
	}
	a.push(&Menu{title: "Keys of " + l.name, items: append(it, item{"Add a key", "paste the public half", func() { a.push(a.keyForm(l)) }})})
}

// ownFile says if the keys file is a plain one that can be replaced.
func (l *Login) ownFile() string {
	for _, p := range []string{l.home, filepath.Dir(l.file()), l.file()} {
		if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return p + " is a link to somewhere else, so Platter leaves it alone"
		}
	}
	if !strings.HasPrefix(l.home, "/") || !exists(l.home) {
		return l.name + " has no home folder"
	}
	return ""
}

func (l *Login) write(now string) []Step {
	was := readRaw(l.file())
	id := strconv.Itoa(l.uid) + ":" + strconv.Itoa(l.gid)
	f := file(l.file(), now, 0600)
	f.was = &was
	return []Step{cmd("install", "-d", "-m", "0700", "-o", strconv.Itoa(l.uid), "-g", strconv.Itoa(l.gid), filepath.Dir(l.file())), f, cmd("chown", id, l.file())}
}

func (a *App) keyForm(l *Login) *Form {
	return &Form{title: "Add a key for " + l.name, button: "add", fields: []*Field{{label: "Public key", kind: kText, hint: "One line, such as the one in ~/.ssh/id_ed25519.pub"}},
		note: func(*Form) string {
			return "Whoever has the private half gets in as " + l.name + ", who runs this server."
		},
		submit: func(f *Form) string {
			s := strings.TrimSpace(f.get("Public key").text)
			if strings.Contains(s, "PRIVATE KEY") {
				f.get("Public key").text = ""
				return "That is the private half, which should never leave your computer. Paste the .pub file"
			}
			m := keyBody.FindStringSubmatch(s)
			if m == nil || !strings.HasPrefix(s, m[1]) {
				return "That is no public key. It starts with something like ssh-ed25519"
			}
			print, kind, err := fingerprint(m[1])
			if err != nil {
				return "That key is not complete"
			}
			for _, k := range l.keys {
				if k.print == print {
					return l.name + " has that key already"
				}
			}
			if e := l.ownFile(); e != "" {
				return e
			}
			now := readRaw(l.file())
			if now != "" && !strings.HasSuffix(now, "\n") {
				now += "\n"
			}
			plan := l.write(now + s + "\n")
			a.pop()
			a.push(&Confirm{title: "Add this key for " + l.name + "?", text: []string{kind + " " + print + " " + m[2]}, cmds: show(plan),
				yes: func() { a.run(plan, "Added. Try it before you rely on it", nil) }})
			return ""
		}}
}

func (a *App) dropKey(s *SSH, l *Login, i int) {
	k := l.keys[i]
	after := *s
	after.logins = nil
	for _, x := range s.logins {
		if x == l {
			c := *l
			c.keys = slices.Delete(slices.Clone(l.keys), i, i+1)
			x = &c
		}
		after.logins = append(after.logins, x)
	}
	if len(after.waysIn()) == 0 {
		a.say("That is the last sure way in. Add another key and log in with it once")
		return
	}
	if e := l.ownFile(); e != "" {
		a.say("%s", e)
		return
	}
	var keep []string
	for _, x := range strings.Split(readRaw(l.file()), "\n") {
		if strings.TrimSpace(x) != k.line {
			keep = append(keep, x)
		}
	}
	plan := l.write(strings.Join(keep, "\n"))
	a.push(&Confirm{title: "Remove this key of " + l.name + "?", text: []string{k.kind + " " + k.print + " " + k.note, "Whoever uses it cannot log in any more. Connections that are open stay open."}, cmds: show(plan),
		yes: func() { a.run(plan, "Removed", nil) }})
}
