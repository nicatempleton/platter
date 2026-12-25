package main

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	smbPath     = "/etc/samba/smb.conf"
	exportsPath = "/etc/exports.d/platter.exports"
	smbOverride = etcDir + "/override/smb.conf"
	halfWay     = varDir + "/half-way"
	owner       = "platter" // owns every file in shares that don't keep Linux permissions
)

// mountOf says where a folder is mounted. New ones are not in the list yet
// and use the ZFS default.
func mountOf(c *Config, path string) string {
	if m := c.mounts[path]; m != "" {
		return m
	}
	return "/" + path
}

func smbConf(c *Config) string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("# Written by Platter. Changes made here are replaced.")
	p("# Your own settings go in %s, which Platter never touches.", smbOverride)
	p("[global]\n   server role = standalone server\n   server min protocol = SMB2_10\n   map to guest = Bad User\n   disable netbios = yes\n   load printers = no\n   printcap name = /dev/null\n   logging = systemd\n   include = %s", smbOverride)
	for _, path := range c.paths() {
		s := c.Shares[path]
		if !s.SMB {
			continue
		}
		var rd, wr, no []string
		for _, x := range c.People {
			switch s.Access[x.Name] {
			case accRead:
				rd = append(rd, x.Name)
			case accWrite:
				wr = append(wr, x.Name)
			default:
				no = append(no, x.Name)
			}
		}
		p("\n[%s]\n   path = %s", s.Name, mountOf(c, path))
		g := s.Access["guests"]
		if g > 0 {
			p("   guest ok = yes")
			if len(no) > 0 {
				p("   invalid users = %s", strings.Join(no, " "))
			}
		} else if len(rd)+len(wr) > 0 {
			p("   valid users = %s", strings.Join(append(append([]string{}, wr...), rd...), " "))
		} else {
			p("   available = no")
		}
		if g == accWrite {
			p("   read only = no")
			if len(rd) > 0 {
				p("   read list = %s", strings.Join(rd, " "))
			}
		} else {
			p("   read only = yes")
			if len(wr) > 0 {
				p("   write list = %s", strings.Join(wr, " "))
			}
		}
		if s.Private {
			p("   access based share enum = yes")
		}
		if !s.KeepPerms {
			p("   force user = %s\n   force group = %s\n   create mask = 0664\n   directory mask = 0775", owner, owner)
		}
		p("   vfs objects = shadow_copy2\n   shadow:snapdir = .zfs/snapshot\n   shadow:sort = desc\n   shadow:localtime = yes")
		p("   shadow:snapprefix = ^\\(hourly\\|daily\\|weekly\\|monthly\\|manual\\)$\n   shadow:delimiter = -20\n   shadow:format = -%%Y%%m%%d-%%H%%M")
	}
	return b.String()
}

func exportsFile(c *Config) string {
	var b strings.Builder
	b.WriteString("# Written by Platter. Changes made here are replaced.\n# Your own exports go in /etc/exports, which Platter never touches.\n")
	uid, gid := ownerIDs()
	for _, path := range c.paths() {
		s := c.Shares[path]
		if !s.NFS {
			continue
		}
		m, sq := "ro", fmt.Sprintf("all_squash,anonuid=%d,anongid=%d", uid, gid)
		if s.NFSWrite {
			m = "rw"
		}
		if s.KeepPerms {
			sq = "root_squash"
		}
		var to []string
		for _, w := range splitList(s.NFSNet) {
			to = append(to, fmt.Sprintf("%s(%s,sync,no_subtree_check,mountpoint,%s)", w, m, sq))
		}
		fmt.Fprintf(&b, "%s %s\n", mountOf(c, path), strings.Join(to, " "))
	}
	return b.String()
}

func ownerIDs() (int, int) {
	u, err := user.Lookup(owner)
	if err != nil {
		return 65534, 65534
	}
	a, _ := strconv.Atoi(u.Uid)
	g, _ := strconv.Atoi(u.Gid)
	return a, g
}

// publish writes the settings and brings Samba and NFS in line with them.
// Each service only runs while something uses it.
func publish(c *Config) []Step {
	// The mark is there while the files may not match the settings. After a power
	// cut in between, `platter boot` puts them right.
	plan := []Step{file(halfWay, "", 0600), c.save()}
	tmp := etcDir + "/smb.conf.new"
	plan = append(plan, file(tmp, smbConf(c), 0644), cmd("testparm", "-s", tmp), cmd("mv", tmp, smbPath))
	if c.any(hasSMB) {
		plan = append(plan, cmd("systemctl", "enable", "--now", "smbd"), cmd("smbcontrol", "smbd", "reload-config"))
	} else {
		plan = append(plan, cmd("systemctl", "disable", "--now", "smbd"))
	}
	plan = append(plan, file(exportsPath, exportsFile(c), 0644))
	if c.any(hasNFS) {
		plan = append(plan, cmd("systemctl", "enable", "--now", "nfs-server"), cmd("exportfs", "-ra"))
	} else {
		plan = append(plan, cmd("systemctl", "disable", "--now", "nfs-server"),
			try("systemctl", "stop", "nfs-mountd", "rpc-statd", "rpcbind.socket", "rpcbind.service"))
	}
	return append(plan, cmd("rm", "-f", halfWay))
}

// finish is publish for while the server starts. systemd holds the services back
// until that is done, so this may not wait for them.
func finish(c *Config) []Step {
	plan := []Step{file(smbPath, smbConf(c), 0644), file(exportsPath, exportsFile(c), 0644)}
	for _, x := range []struct {
		unit string
		on   bool
	}{{"smbd", c.any(hasSMB)}, {"nfs-server", c.any(hasNFS)}} {
		able, do := "disable", "stop"
		if x.on {
			able, do = "enable", "start"
		}
		plan = append(plan, cmd("systemctl", able, x.unit), cmd("systemctl", "--no-block", do, x.unit))
	}
	return append(plan, cmd("rm", "-f", halfWay))
}

// drift lists generated files that somebody has edited by hand.
func drift(c *Config) (o []string) {
	if c.any(hasSMB) && strings.TrimSpace(readRaw(smbPath)) != strings.TrimSpace(smbConf(c)) {
		o = append(o, smbPath)
	}
	if c.any(hasNFS) && strings.TrimSpace(readRaw(exportsPath)) != strings.TrimSpace(exportsFile(c)) {
		o = append(o, exportsPath)
	}
	return
}

func readRaw(p string) string { b, _ := os.ReadFile(p); return string(b) }

// ---- iSCSI ----

func iqn(host, share string) string { return "iqn.2026-12.lan." + host + ":" + share }

func targetUp(path string, s *ShareCfg) []Step {
	t := "/iscsi/" + s.Target + "/tpg1"
	plan := []Step{
		do("wait for /dev/zvol/"+path, func() error {
			for i := 0; i < 100; i++ {
				if exists("/dev/zvol/" + path) {
					return nil
				}
				time.Sleep(100 * time.Millisecond)
			}
			return fmt.Errorf("the disk did not appear")
		}),
		cmd("targetcli", "/backstores/block", "create", "name="+s.Name, "dev=/dev/zvol/"+path),
		cmd("targetcli", "/backstores/block/"+s.Name, "set", "attribute", "emulate_tpu=1"),
		cmd("targetcli", "/iscsi", "create", s.Target),
		cmd("targetcli", t, "set", "attribute", "authentication=0", "generate_node_acls=0"),
		cmd("targetcli", t+"/luns", "create", "/backstores/block/"+s.Name),
	}
	for _, i := range splitList(s.Initiator) {
		plan = append(plan, cmd("targetcli", t+"/acls", "create", i))
	}
	return append(plan, cmd("targetcli", "saveconfig"), cmd("systemctl", "enable", "rtslib-fb-targetctl"))
}

func targetDown(s *ShareCfg) []Step {
	return []Step{
		cmd("targetcli", "/iscsi", "delete", s.Target),
		cmd("targetcli", "/backstores/block", "delete", s.Name),
		cmd("targetcli", "saveconfig"),
	}
}

func targetAllow(s *ShareCfg, now string) (plan []Step) {
	was, is := map[string]bool{}, map[string]bool{}
	acls := "/iscsi/" + s.Target + "/tpg1/acls"
	for _, i := range splitList(s.Initiator) {
		was[i] = true
	}
	for _, i := range splitList(now) {
		if is[i] = true; !was[i] {
			plan = append(plan, cmd("targetcli", acls, "create", i))
		}
	}
	for _, i := range splitList(s.Initiator) {
		if !is[i] {
			plan = append(plan, cmd("targetcli", acls, "delete", i))
		}
	}
	if plan != nil {
		plan = append(plan, cmd("targetcli", "saveconfig"))
	}
	return
}

// ---- People ----

func addPerson(c *Config, name, pass string) []Step {
	plan := []Step{}
	made := false
	if _, err := user.Lookup(name); err != nil {
		made = true
		plan = append(plan, cmd("useradd", "--no-create-home", "--shell", "/usr/sbin/nologin", "--comment", "Platter share user", name))
	}
	c.People = append(c.People, Person{name, made})
	return append(plan, setPassword(name, pass), c.save())
}

func setPassword(name, pass string) Step {
	return Step{argv: []string{"smbpasswd", "-s", "-a", name}, stdin: pass + "\n" + pass + "\n"}
}

func dropPerson(c *Config, name string) []Step {
	var keep []Person
	plan := []Step{}
	for _, p := range c.People {
		if p.Name != name {
			keep = append(keep, p)
		} else if p.Made {
			plan = append(plan, cmd("userdel", name))
		}
	}
	c.People = keep
	for path, s := range c.Shares {
		delete(s.Access, name)
		if c.Homes != "" && path == c.Homes+"/"+name {
			s.SMB = false // the files stay
		}
	}
	plan = append([]Step{try("smbpasswd", "-x", name)}, plan...)
	return append(plan, publish(c)...)
}

// ---- Disks ----

// blank refuses a disk that holds anything. It looks again at the moment of
// use, because the list on screen can be a few seconds old.
func blank(d *Disk) Step {
	return do("check "+d.dev+" ("+d.serial+") is still blank", func() error {
		real, err := filepath.EvalSymlinks(d.id)
		if err != nil {
			return fmt.Errorf("%s is gone", d.id)
		}
		b, err := lsblk(real)
		if err != nil || len(b) != 1 {
			return fmt.Errorf("could not look at %s", real)
		}
		if d.serial != "" && strings.TrimSpace(b[0].Serial) != d.serial {
			return fmt.Errorf("%s is not the disk with serial %s any more", real, d.serial)
		}
		if h, _ := b[0].holds(); h != "" {
			return fmt.Errorf("it holds %s", h)
		}
		out, err := read("wipefs", "--noheadings", "-O", "TYPE", real)
		if err != nil {
			return err
		}
		if t := oneLine(string(out)); t != "" {
			return fmt.Errorf("it still has traces of %s", t)
		}
		return nil
	})
}

// wipe clears the marks that say what is on a disk, partitions first.
func wipe(d *Disk) Step {
	return do("wipefs -a on "+d.dev+" and its partitions", func() error {
		real, err := filepath.EvalSymlinks(d.id)
		if err != nil {
			return err
		}
		b, err := lsblk(real)
		if err != nil || len(b) != 1 {
			return fmt.Errorf("could not look at %s", real)
		}
		if d.serial != "" && strings.TrimSpace(b[0].Serial) != d.serial {
			return fmt.Errorf("%s is not the disk with serial %s any more", real, d.serial)
		}
		if _, sys := b[0].holds(); sys {
			return fmt.Errorf("something on it is in use")
		}
		for _, k := range b[0].Kids {
			if _, err := runCmd(time.Minute, "", []string{"wipefs", "-a", k.Path}); err != nil {
				return err
			}
		}
		_, err = runCmd(time.Minute, "", []string{"wipefs", "-a", real})
		runCmd(time.Minute, "", []string{"udevadm", "settle"})
		return err
	})
}
