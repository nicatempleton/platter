package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
)

const usage = `Platter runs your NAS from the terminal.

  platter              open the app
  platter install      set this Debian server up for it (creates no pools or shares)
  platter --version    show the version

  --theme NAME         Midnight, Gruvbox, Nord or Paper
  --truecolor          force 24-bit colour, handy over ssh

Used by timers and services: check, space, snapshots, boot, shutdown, net-undo, updates, api
`

func main() {
	theme := flag.String("theme", "", "")
	full := flag.Bool("truecolor", false, "")
	ver := flag.Bool("version", false, "")
	flag.Usage = func() { fmt.Print(usage) }
	flag.Parse()
	if *ver {
		fmt.Println(appName, version)
		return
	}
	if os.Geteuid() != 0 {
		me, err := os.Executable()
		sudo, err2 := exec.LookPath("sudo")
		if err != nil || err2 != nil {
			fmt.Fprintln(os.Stderr, "Platter needs root")
			os.Exit(1)
		}
		argv := []string{"sudo", me}
		if ct := os.Getenv("COLORTERM"); (ct == "truecolor" || ct == "24bit") && !*full {
			argv = append(argv, "--truecolor") // sudo drops the variable
		}
		err = syscall.Exec(sudo, append(argv, os.Args[1:]...), os.Environ())
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	jobs := map[string]func() error{"install": install, "check": check, "space": space, "snapshots": takeSnapshots, "boot": boot, "shutdown": shutdown, "net-undo": netUndo, "updates": updates, "api": serveAPI}
	if c := flag.Arg(0); c != "" {
		f := jobs[c]
		if f == nil || flag.NArg() > 1 {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		if err := f(); err != nil {
			fmt.Fprintln(os.Stderr, "platter "+c+":", err)
			os.Exit(1)
		}
		return
	}
	if !exists("/etc/systemd/system/platter-boot.service") {
		fmt.Fprintln(os.Stderr, "Platter is not set up on this server yet. Run: platter install")
		os.Exit(1)
	}
	a := newApp(collect())
	for i := range themes {
		if themes[i].name == *theme {
			a.t = &themes[i]
		}
	}
	a.take(a.n) // asks about a network change that is still waiting
	var opts []tea.ProgramOption
	if *full {
		opts = append(opts, tea.WithColorProfile(colorprofile.TrueColor))
	}
	// When the connection drops the screen goes, but a change that is running is finished first.
	p := tea.NewProgram(a, opts...)
	gone := make(chan os.Signal, 1)
	signal.Notify(gone, syscall.SIGHUP)
	go func() { <-gone; p.Kill() }()
	_, err := p.Run()
	working.end()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
