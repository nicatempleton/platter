package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
)

const appName = "Platter"

// version goes up with every check-in, and each one has a git tag. The last
// number is for fixes, the middle one for features.
const version = "0.6.0"

const (
	pPool = iota
	pIO
	pDisks
	pShares
	pSnaps
	pAlerts
)

var panelNames = [6]string{"pools", "throughput", "disks", "shares", "snapshots", "alerts"}

type hint struct{ key, label string }
type hit struct {
	x, y, w, h int
	do         func()
}

type App struct {
	n       *NAS
	live    *Live
	cmds    []tea.Cmd
	busy    string // what is running, so a second change waits its turn
	reading bool
	readAt  time.Time
	netAsk  time.Time // the pending network change already asked about
	t       *Theme
	w, h    int
	shown   [6]bool
	focus   int
	full    bool
	cur     [6]int // selected row per panel
	inner   int    // -1, or the selected snapshot
	hist    int    // which 30 day graph the disk view shows
	over    []Overlay
	hits    []hit
	toast   string
	toastAt time.Time
	quit    bool
	leaving bool // quit as soon as the running change is done
	started time.Time
	quiet   bool // drawing a list whose box does not have the focus
	low     bool // the terminal only has 256 colours
}

func newApp(n *NAS) *App {
	a := &App{n: n, live: &Live{}, t: &themes[0], w: 100, h: 30, inner: -1, started: time.Now()}
	for i := range a.shown {
		a.shown[i] = true
	}
	for i := range themes {
		if themes[i].name == n.cfg.Theme {
			a.t = &themes[i]
		}
	}
	return a
}

// take swaps in a fresh reading and keeps every selection on the same thing,
// even when rows have come or gone.
func (a *App) take(n *NAS) {
	old := a.n
	keep := func(id, size int, was func(i int) string, is func(i int) string, now int) {
		if a.cur[id] >= size {
			return
		}
		k := was(a.cur[id])
		for i := 0; i < now; i++ {
			if is(i) == k {
				a.cur[id] = i
				return
			}
		}
	}
	keep(pPool, len(old.pools), func(i int) string { return old.pools[i].name }, func(i int) string { return n.pools[i].name }, len(n.pools))
	keep(pDisks, len(old.disks), func(i int) string { return old.disks[i].key() }, func(i int) string { return n.disks[i].key() }, len(n.disks))
	keep(pAlerts, len(old.alerts), func(i int) string { return old.alerts[i].key() }, func(i int) string { return n.alerts[i].key() }, len(n.alerts))
	if a.inner >= 0 && a.focus == pSnaps {
		s := old.shares[a.cur[pSnaps]]
		found := false
		if l := old.snaps[s.path]; a.inner < len(l) {
			for i, x := range n.snaps[s.path] {
				if x.name == l[a.inner].name && n.byPath(s.path) != nil {
					a.inner, found = i, true
				}
			}
		}
		if !found {
			a.inner = -1
		}
	}
	for _, id := range []int{pShares, pSnaps} {
		keep(id, len(old.shares), func(i int) string { return old.shares[i].path }, func(i int) string { return n.shares[i].path }, len(n.shares))
	}
	a.n = n
	if p := pending(); p != nil && !p.Until.Equal(a.netAsk) {
		a.netAsk = p.Until
		a.push(&NetCheck{p})
	}
}

type stateMsg struct{ n *NAS }
type liveMsg struct{ l *Live }
type doneMsg struct {
	n     *NAS
	err   error
	ok    string
	after func()
}

// refresh reads the system again in the background.
func (a *App) refresh() {
	if a.reading {
		return
	}
	a.reading = true
	a.cmds = append(a.cmds, func() tea.Msg { return stateMsg{collect()} })
}

// Work lets the program end only once the plan that is being carried out is done, or a
// change could stop half way. After that no new one starts.
type Work struct {
	sync.Mutex
	ended bool
}

var working Work

// do runs f, unless the program is ending.
func (w *Work) do(f func()) {
	w.Lock()
	defer w.Unlock()
	if !w.ended {
		f()
	}
}

func (w *Work) end() {
	w.Lock()
	w.ended = true
	w.Unlock()
}

// leave quits, or waits with that until the running change is done.
func (a *App) leave() {
	if a.busy == "" {
		a.quit = true
		return
	}
	a.leaving = true
	a.say("Leaving as soon as this change is done")
}

// run carries out a plan in the background and then shows how it went.
func (a *App) run(plan []Step, ok string, after func()) {
	if a.busy != "" {
		a.say("Still working on the last change")
		return
	}
	if a.n.cfgErr != "" {
		a.push(&Viewer{title: "Not while the settings file is damaged", lines: append(wrap("Saving now would replace it and lose every share, person and schedule in it. Repair or restore it first:", 80), "", a.n.cfgErr)})
		return
	}
	a.busy = "Working"
	a.cmds = append(a.cmds, func() (m tea.Msg) {
		working.do(func() {
			err := runPlan(plan)
			m = doneMsg{collect(), err, ok, after}
		})
		return
	})
}

func (a *App) finish(m doneMsg) {
	a.busy = ""
	a.take(m.n)
	if a.leaving && m.err == nil {
		a.quit = true
	}
	a.leaving = false
	if m.err == nil {
		if m.after != nil {
			m.after()
		}
		if m.ok != "" {
			a.say("%s", m.ok)
		}
		return
	}
	l := []string{"== What went wrong"}
	var se *stepError
	if errors.As(m.err, &se) {
		l = append(l, se.step.String())
		for _, x := range strings.Split(se.err.Error(), "\n") {
			l = append(l, wrap(x, 80)...)
		}
		l = append(l, "", "== Already done")
		if len(se.done) == 0 {
			l = append(l, "nothing")
		}
		l = append(l, show(se.done)...)
		if len(se.left) > 0 {
			l = append(append(l, "", "== Not done"), show(se.left)...)
		}
	} else {
		l = append(l, wrap(m.err.Error(), 80)...)
	}
	a.push(&Viewer{title: "That did not work", lines: append(l, "", "The full log is in "+logPath)})
}

func (a *App) push(o Overlay) { a.over = append(a.over, o) }
func (a *App) pop() {
	if len(a.over) > 0 {
		a.over = a.over[:len(a.over)-1]
	}
}
func (a *App) say(s string, v ...any) { a.toast, a.toastAt = fmt.Sprintf(s, v...), time.Now() }

func (a *App) hitIn(r Area, x, y, w int, do func()) {
	s := r.sub(x, y, w, 1)
	if s.w > 0 && s.h > 0 && y >= 0 {
		a.hits = append(a.hits, hit{s.x, s.y, s.w, s.h, do})
	}
}

// keys draws clickable key hints into the bottom border of a box.
func (a *App) keys(b Area, hs []hint) {
	x := 2
	for _, h := range hs {
		s := h.key + " " + h.label
		if x+width(s)+3 > b.w {
			break
		}
		y := b.h - 1
		b.put(x, y, ' ', a.t.fg, false)
		e := b.textB(x+1, y, h.key, a.t.key)
		e = b.text(e, y, " "+h.label+" ", a.t.fg)
		k := h.key
		if k != "↑↓" {
			a.hitIn(b, x, y, e-x, func() { a.press(k, "") })
		}
		x = e + 1
	}
}

type tickMsg time.Time

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (a *App) Init() tea.Cmd {
	// The timer may not have run for a while, so start with a fresh look.
	if time.Since(a.n.checks) > 11*time.Minute {
		a.cmds = append(a.cmds, func() tea.Msg {
			check()
			return stateMsg{collect()}
		})
	}
	return tea.Batch(append(a.cmds, tick())...)
}

func (a *App) Update(m tea.Msg) (tea.Model, tea.Cmd) {
	cmd := a.update(m)
	if a.quit {
		return a, tea.Quit
	}
	cmds := append(a.cmds, cmd)
	a.cmds = nil
	return a, tea.Batch(cmds...)
}

func (a *App) update(m tea.Msg) tea.Cmd {
	switch m := m.(type) {
	case stateMsg:
		a.reading, a.readAt = false, time.Now()
		a.take(m.n)
	case liveMsg:
		a.live = m.l
	case doneMsg:
		a.readAt = time.Now()
		a.finish(m)
	case tea.WindowSizeMsg:
		a.w, a.h = m.Width, m.Height
	case tea.ColorProfileMsg:
		a.low = m.Profile < colorprofile.TrueColor
	case tickMsg:
		a.expire()
		if time.Since(a.readAt) > 4*time.Second && a.busy == "" {
			a.refresh()
		}
		l, pools := *a.live, a.n.pools
		return tea.Batch(tick(), func() tea.Msg {
			l.sample(pools)
			return liveMsg{&l}
		})
	case tea.KeyPressMsg:
		a.press(m.String(), m.Key().Text)
	case tea.PasteMsg:
		if len(a.over) > 0 {
			a.over[len(a.over)-1].key(a, "paste", m.Content)
		}
	case tea.MouseClickMsg:
		if m.Button == tea.MouseLeft {
			a.click(m.X, m.Y)
		}
	case tea.MouseWheelMsg:
		if m.Button == tea.MouseWheelUp {
			a.press("up", "")
		} else if m.Button == tea.MouseWheelDown {
			a.press("down", "")
		}
	}
	return nil
}

func (a *App) click(x, y int) {
	for i := len(a.hits) - 1; i >= 0; i-- {
		h := a.hits[i]
		if x >= h.x && x < h.x+h.w && y >= h.y && y < h.y+h.h {
			h.do()
			return
		}
	}
}

func (a *App) View() tea.View {
	c := a.render()
	if a.low {
		for i := range c.cells {
			c.cells[i].fg, c.cells[i].bg = to256(c.cells[i].fg), to256(c.cells[i].bg)
		}
	}
	v := tea.NewView(c.String())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = appName + " on " + a.n.host
	return v
}

func (a *App) press(k, text string) {
	if k == "ctrl+c" {
		a.leave()
		return
	}
	if len(a.over) > 0 {
		a.over[len(a.over)-1].key(a, k, text)
		return
	}
	a.toast = ""
	if len(k) == 1 && k[0] >= '1' && k[0] <= '6' {
		i := int(k[0] - '1')
		if a.full {
			a.focus, a.inner = i, -1
			a.shown[i] = true
		} else {
			a.toggle(i)
		}
		return
	}
	switch k {
	case "?":
		a.push(a.help())
		return
	case "q":
		a.leave()
		return
	case "w":
		a.push(a.showWork())
		return
	}
	if a.full {
		a.fullKey(k)
		return
	}
	switch k {
	case "esc":
		a.push(a.menu())
	case "enter":
		a.full, a.inner = true, -1
	case "tab":
		a.step(1)
	case "shift+tab":
		a.step(-1)
	case "left", "right", "h", "l":
		if o := a.focus ^ 1; a.shown[o] {
			a.focus = o
		}
	case "down", "j":
		a.vert(2)
	case "up", "k":
		a.vert(-2)
	}
}

func (a *App) toggle(i int) {
	n := 0
	for _, s := range a.shown {
		if s {
			n++
		}
	}
	if a.shown[i] && n == 1 {
		return
	}
	a.shown[i] = !a.shown[i]
	if !a.shown[a.focus] {
		a.step(1)
	}
}
func (a *App) step(d int) {
	for i := 0; i < 6; i++ {
		a.focus = (a.focus + d + 6) % 6
		if a.shown[a.focus] {
			return
		}
	}
}
func (a *App) vert(d int) {
	for i := a.focus + d; i >= 0 && i < 6; i += d {
		if a.shown[i] {
			a.focus = i
			return
		}
		if a.shown[i^1] {
			a.focus = i ^ 1
			return
		}
	}
}

func (a *App) render() *Canvas {
	c := newCanvas(max(1, a.w), max(1, a.h), a.t.fg, a.t.bg)
	a.hits = a.hits[:0]
	scr := Area{c, 0, 0, c.w, c.h}
	if a.w < 60 || a.h < 18 {
		scr.text(0, 0, pad(fmt.Sprintf("Needs 60x18, this is %dx%d", a.w, a.h), a.w), a.t.warn)
		return c
	}
	a.header(scr.sub(0, 0, scr.w, 1))
	body := scr.sub(0, 1, scr.w, scr.h-2)
	if a.full {
		a.drawFull(body)
	} else {
		a.dashboard(body)
	}
	a.footer(scr.sub(0, scr.h-1, scr.w, 1))
	for _, o := range a.over {
		c.dim(a.t.bg, .55)
		a.hits = a.hits[:0]
		o.draw(a, scr)
	}
	if a.busy != "" {
		s := " " + a.busy + strings.Repeat(".", 1+int(time.Now().Unix()%3)) + "   "
		b := scr.sub((a.w-width(s))/2, scr.h-1, width(s), 1)
		b.clear(a.t.bg, a.t.warn)
		b.textB(0, 0, s, a.t.bg)
	} else if a.toast != "" && time.Since(a.toastAt) < 4*time.Second {
		s := " " + pad(a.toast, min(width(a.toast), a.w-4)) + " "
		b := scr.sub((a.w-width(s))/2, scr.h-1, width(s), 1)
		b.clear(a.t.bg, a.t.ok)
		b.textB(0, 0, s, a.t.bg)
	}
	return c
}

func (a *App) header(r Area) {
	t, n := a.t, a.n
	r.fill(mix(t.bg, t.off, .55))
	x := r.textB(1, 0, appName, t.title)
	x = r.text(x+1, 0, "on "+n.host, t.dim)
	x += 3
	for _, s := range []struct{ id, name string }{{"smb", "SMB"}, {"nfs", "NFS"}, {"iscsi", "iSCSI"}} {
		c, want := t.dim, n.cfg.any(map[string]func(*ShareCfg) bool{"smb": hasSMB, "nfs": hasNFS, "iscsi": hasISCSI}[s.id])
		g := "○"
		if n.on[s.id] {
			c, g = t.ok, "●"
		} else if want {
			c, g = t.bad, "●"
		}
		x = r.text(x, 0, g, c)
		x = r.text(x+1, 0, s.name, t.fg) + 2
	}
	rt := fmt.Sprintf("cpu %2.0f%%   mem %2.0f%%   ", a.live.cpu, a.live.mem)
	if r.w >= 110 {
		rt += uptime(n.up) + "   "
	}
	warn := ""
	switch {
	case n.cfgErr != "":
		warn = "settings file is damaged"
	case n.err != "":
		warn = n.err
	case len(n.lost) > 0:
		warn = "missing pool: " + strings.Join(n.lost, ", ")
	case len(n.drift) > 0:
		warn = n.drift[0] + " was edited by hand"
	}
	rt += time.Now().Format("15:04:05") + " "
	r.right(0, rt, t.fg)
	if room := r.w - width(rt) - x - 2; warn != "" && room > 8 {
		r.text(x, 0, pad(warn, min(room, width(warn))), t.bad)
	}
}

func (a *App) footer(r Area) {
	t := a.t
	r.fill(mix(t.bg, t.off, .55))
	hs := []hint{{"enter", "open"}, {"tab", "next"}, {"1-6", "show/hide"}, {"w", "show the work"}, {"esc", "menu"}, {"?", "help"}, {"q", "quit"}}
	if a.full {
		hs = []hint{{"esc", "back"}, {"1-6", "switch"}, {"↑↓", "select"}, {"w", "show the work"}, {"?", "help"}, {"q", "quit"}}
	}
	x := 1
	for _, h := range hs {
		if x+width(h.key+h.label)+1 > r.w {
			break
		}
		x0 := x
		x = r.textB(x, 0, h.key, t.key)
		x = r.text(x+1, 0, h.label, t.fg)
		if len(h.key) == 1 || h.key == "enter" || h.key == "tab" || h.key == "esc" {
			a.hitIn(r, x0, 0, x-x0, func() { a.press(h.key, "") })
		}
		x += 3
	}
}
