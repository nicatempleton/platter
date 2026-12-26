package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
)

const cfgPath = etcDir + "/platter.json"

// Config holds only what ZFS cannot tell us: who may use what, how many
// snapshots to keep and where alerts go. Pools, folders, sizes and snapshots
// are always read from ZFS.
type Config struct {
	Theme   string               `json:"theme,omitempty"`
	People  []Person             `json:"people"`
	Shares  map[string]*ShareCfg `json:"shares"`                 // by dataset, such as tank/media
	Pools   []string             `json:"pools"`                  // pools this server is expected to have
	Homes   string               `json:"home_folders,omitempty"` // the folder they are all in, such as tank/homes
	Deliver Delivery             `json:"alerts"`
	API     API                  `json:"status_for_dashboards,omitzero"`

	mounts map[string]string // where ZFS has mounted things, not saved
	disk   string            // the file as it was read, so nobody saves over a newer one
}

type Person struct {
	Name string `json:"name"`
	Made bool   `json:"made"` // Platter created the system account
}

type ShareCfg struct {
	Name      string         `json:"name"`
	SMB       bool           `json:"smb,omitempty"`
	NFS       bool           `json:"nfs,omitempty"`
	Access    map[string]int `json:"access,omitempty"`  // 1 read, 2 read/write
	Private   bool           `json:"private,omitempty"` // others do not even see that it is there
	NFSNet    string         `json:"nfs_devices,omitempty"`
	NFSWrite  bool           `json:"nfs_write,omitempty"`
	KeepPerms bool           `json:"keep_linux_permissions,omitempty"`
	Target    string         `json:"iscsi_target,omitempty"`
	Initiator string         `json:"iscsi_allowed,omitempty"`
	Hourly    int            `json:"hourly,omitempty"`
	Daily     int            `json:"daily,omitempty"`
	Weekly    int            `json:"weekly,omitempty"`
	Monthly   int            `json:"monthly,omitempty"`
}

type Delivery struct {
	Discord    bool   `json:"discord"`
	Webhook    string `json:"discord_webhook,omitempty"`
	DiscordAll bool   `json:"discord_everything,omitempty"`
	Ntfy       bool   `json:"ntfy"`
	URL        string `json:"ntfy_server,omitempty"`
	Topic      string `json:"ntfy_topic,omitempty"`
	NtfyAll    bool   `json:"ntfy_everything,omitempty"`
}

func loadConfig() (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	} else if err == nil {
		c.disk = string(b)
		err = json.Unmarshal(b, c)
	}
	if c.Shares == nil {
		c.Shares = map[string]*ShareCfg{}
	}
	for ds, s := range c.Shares {
		if s == nil {
			delete(c.Shares, ds)
			err = errors.Join(err, errors.New("nothing is written down for "+ds))
			continue
		}
		for who, v := range s.Access {
			if v < 0 || v > accWrite {
				s.Access[who] = 0 // Samba gets no access for it either
			}
		}
	}
	if err != nil {
		return c, fmt.Errorf("%s: %w", cfgPath, err)
	}
	return c, nil
}

// iscsiOn says if a pool holds iSCSI disks.
func (c *Config) iscsiOn(pool string) bool {
	for ds, s := range c.Shares {
		if s.Target != "" && strings.HasPrefix(ds, pool+"/") {
			return true
		}
	}
	return false
}

func (c *Config) dropPool(name string) {
	var keep []string
	for _, x := range c.Pools {
		if x != name {
			keep = append(keep, x)
		}
	}
	c.Pools = keep
	if strings.HasPrefix(c.Homes, name+"/") {
		c.Homes = ""
	}
}

func (c *Config) clone() *Config {
	b, _ := json.Marshal(c)
	o := &Config{}
	json.Unmarshal(b, o)
	if o.Shares == nil {
		o.Shares = map[string]*ShareCfg{}
	}
	o.mounts, o.disk = c.mounts, c.disk
	return o
}

func (c *Config) save() Step {
	b, _ := json.MarshalIndent(c, "", "  ")
	s := file(cfgPath, string(b)+"\n", 0600)
	s.was = &c.disk
	return s
}

func (c *Config) paths() []string {
	var o []string
	for p := range c.Shares {
		o = append(o, p)
	}
	sort.Strings(o)
	return o
}

func (c *Config) person(name string) bool {
	for _, p := range c.People {
		if p.Name == name {
			return true
		}
	}
	return false
}

func (c *Config) any(f func(*ShareCfg) bool) bool {
	for _, s := range c.Shares {
		if f(s) {
			return true
		}
	}
	return false
}

func hasSMB(s *ShareCfg) bool   { return s.SMB }
func hasNFS(s *ShareCfg) bool   { return s.NFS }
func hasISCSI(s *ShareCfg) bool { return s.Target != "" }
