<h1 align="center">Platter</h1>

<p align="center">
  <b>A home NAS you run from the terminal.</b><br>
  Pools, shares, snapshots and disk health on plain Debian, one full-screen app, no web UI.
</p>

<p align="center">
  <img alt="Status: early" src="https://img.shields.io/badge/status-early-e3b341">
  <img alt="Debian 13" src="https://img.shields.io/badge/Debian-13-a80030?logo=debian&logoColor=white">
  <img alt="OpenZFS" src="https://img.shields.io/badge/storage-OpenZFS-2a667f">
  <img alt="Go" src="https://img.shields.io/badge/Go-1.27-00add8?logo=go&logoColor=white">
</p>

<p align="center">
  <img src="docs/tour.gif" width="100%" alt="Platter's dashboard with live graphs, then its shares, snapshots, disk and pool screens, and the warning shown before a pool is destroyed">
</p>

<p align="center"><sub>Real screens, invented server. Every name and number in these pictures is made up.</sub></p>

> [!WARNING]
> **Platter is new.** It works, and it is tested against real ZFS, Samba, NFS and iSCSI, but only in
> virtual machines so far. Don't give it the only copy of anything you care about. See
> [what is tested and what is missing](#where-it-stands).

## Why

A home NAS needs a few things done well: keep the disks healthy, share some folders, and get yesterday's
file back. Platter does that over SSH, in one app, and stays out of the way.

- **It asks "what will this break?" first.** Before a risky step you see which shares, snapshots and
  connected machines it would hit.
- **It shows its work.** Every change lists the exact commands before they run and logs them afterwards.
  Press `w` on any screen for the real config behind it.
- **No lock-in.** Underneath are ordinary ZFS, Samba, NFS and LIO. Remove Platter and your shares keep
  working.
- **It can't lock you out.** Network changes undo themselves unless you confirm them from the new address,
  and SSH passwords can only go off once a key has worked.

## What it does

| | |
|---|---|
| **Pools** | Create, import, grow by a disk or by a whole mirrored pair or raidz group, scrub, replace a dead disk, destroy. Spare, cache and log disks. Takes in pools from TrueNAS and other ZFS systems. Mirror, raidz1, raidz2, raidz3 or single |
| **Shares** | SMB, NFS and iSCSI. Each person gets none, read, or read/write. No ACL maze |
| **Home folders** | A checkbox on the account: a private SMB folder only that person can see and open, with its own size limit and snapshots |
| **Snapshots** | Hourly, daily, weekly and monthly. Open an old version beside the live one, or roll back. Offered to Windows as "Previous Versions" |
| **Disk health** | SMART, scheduled self tests, and 30 days of temperature, latency and bad sectors |
| **Alerts** | Discord and ntfy, with retries when they can't be reached |
| **Dashboards** | A read-only status page with its own keys, off until you make one. Homepage shows load, uptime, alerts and a bar for each pool |
| **Network** | Address or DHCP for every connection, and teams of ports for failover or LACP. Works with netplan and with `/etc/network/interfaces` |
| **The server itself** | System updates with a check that ZFS is ready for the new kernel, SSH keys and passwords, restart and shut down |
| **Live view** | Throughput, network and how busy each disk is, once a second |

### Think before you destroy

<img src="docs/impact.png" width="100%" alt="A window titled What will destroying tank break, listing the shares, snapshots and machines that depend on the pool">

### Spot a dying disk early

<img src="docs/disk.png" width="100%" alt="Disk screen showing a warning, SMART readings and a graph of reallocated sectors rising this week">

### Get yesterday's file back

<img src="docs/snapshots.png" width="100%" alt="Snapshot list for one share with hourly and daily snapshots and the space each one holds">

### Pick your colours

<img src="docs/themes.png" width="100%" alt="The dashboard in four themes: Midnight, Gruvbox, Nord and Paper">

## Try it

You need a **clean Debian 13 server** and at least one spare disk. A virtual machine is the best place to
start.

There are no downloads yet, so build it with [Go](https://go.dev/dl/) 1.27 or newer:

```bash
git clone https://github.com/nicatempleton/platter.git
cd platter
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o platter .
sudo ./platter install
platter
```

`install` adds ZFS, Samba, NFS, iSCSI and disk tools, then sets up Platter's timers. Building the ZFS module
takes a few minutes. It creates no pools, shares or logins, and it stops if the server already has Samba or
NFS shares.

Then press `enter` and `n` to make your first pool. Nothing touches a disk until you type the pool's name.

| Key | |
|---|---|
| `1` to `6` | Jump to a panel, or show and hide it on the dashboard |
| `enter` / `esc` | Open / go back |
| `n` | New pool, share or snapshot |
| `w` | Show the work: real files and commands |
| `?` | Help |

The mouse works too.

## On your dashboard

Platter can tell [Homepage](https://gethomepage.dev) and other dashboards how it is doing. Press `esc`, open
**Dashboards** and make a key. Platter answers the way TrueNAS does, so Homepage's TrueNAS widget draws the card:

```yaml
- Platter:
    icon: mdi-nas
    siteMonitor: https://YOUR-NAS:7528
    widget:
      type: truenas
      version: 1
      url: https://YOUR-NAS:7528
      key: platter_...
      enablePools: true
```

For anything else, `GET /api/status` with the header `Authorization: Bearer platter_...` returns everything at once
as JSON.

A key can only look: load, uptime, the number of open alerts, and the state and size of each pool. You see it once, Platter
keeps only a fingerprint, and removing it works at once.

It only answers over HTTPS, with a certificate Platter makes itself. Homepage takes that as it is. It does not check who
it talks to though, so this keeps the key from being read along the way and does not prove that the other end is Platter. For
clients that do check, use `/etc/platter/api.crt`, or put your own certificate and key there as `api.crt` and `api.key`.

## Where it stands

**Tested end to end** in virtual machines with virtual disks: creating, importing, growing and destroying
pools, adding a mirrored pair while files are written, pulling a disk (or one from each pair) and replacing
it, sharing to real SMB, NFS and iSCSI clients, snapshots and restores, network undo, alerts to Discord and
ntfy, and coming back after a reboot. Also the plug pulled while files, shares and disks were being changed, an
SSH connection that dropped half way through a change, two people using it at once, and random keys on real pools.

**Tried on a server in use**, a VM with a mirror and real files on it: a restart, two power
cuts during writes, a disk that vanished during a copy and came back, a network change nobody confirmed,
a pool filled to the last byte, and a Proxmox VM running from an iSCSI disk. Every file was checked against its original afterwards.

**Tested on two connected servers**: teams of ports with a cable pulled, LACP, fixed addresses and DHCP, and power
cuts in the middle of a network change. A spare that takes over by itself, home folders nobody else gets into, and
turning SSH passwords off without locking anyone out.

**Not proven yet**
- LACP with a real switch, only with a virtual one (Open vSwitch) and between two servers
- Running on real hardware. SMART reports from four physical disks were read correctly, but nobody has seen
  the bay light work
- A whole TrueNAS pool. A stand-in with the same ZFS features, and a real TrueNAS folder with Windows style
  permissions, came across and could be shared
- "Previous Versions" on a real Windows machine, only with a Linux client
- Long-term use

**Roadmap: not built yet**
- UPS shutdown, for a UPS on this server or on another machine (NUT)

Versions stay below 1.0 until it has proven itself on real hardware. The middle number goes up for features and the
last one for fixes. `platter --version` shows yours, and each version has a git tag.

## Under the hood

<details>
<summary><b>Where things live</b></summary>

| What | Where |
|---|---|
| Settings: who may use what, snapshot counts, alerts | `/etc/platter/platter.json` |
| Your own Samba settings, never touched | `/etc/platter/override/smb.conf` |
| Every change Platter made | `/var/log/platter.log` |
| Disk history and alerts | `/var/lib/platter/` |
| Generated | `/etc/samba/smb.conf`, `/etc/exports.d/platter.exports`, targetcli's saved config |

ZFS is the only record of pools, folders, sizes and snapshots.
</details>

<details>
<summary><b>Timers and services</b></summary>

- `platter-check.timer`: disks and pools every ten minutes, and on any ZFS state change
- `platter-space.timer`: how full the pools are, every minute
- `platter-snapshots.timer`: hourly
- `platter-updates.timer`: looks for system updates once a day, and installs nothing
- `platter-boot.service`: imports pools on late disks (iSCSI, slow USB) before sharing them, and exports
  iSCSI ones at shutdown
- `platter-api.service`: the status page for dashboards. It only runs while there is a key, can't write anywhere, and has
  none of root's powers
- `zfs-scrub-monthly@POOL.timer`: Debian's own, switched on for each pool

Samba and NFS only run while a share uses them. Without Platter the shares carry on, but snapshots, disk
checks and alerts stop.
</details>

<details>
<summary><b>Working on Platter</b></summary>

It is one Go program built on [Bubble Tea](https://github.com/charmbracelet/bubbletea).

- `go test .` checks the logic and hammers the interface with random keys and clicks. Nothing is changed on
  your machine.
- `rig_test.go` (tag `rig`) drives the app against real ZFS, Samba, NFS and iSCSI. **It erases disks**, and
  only runs on a VM with six spare disks whose serials start with `RIG`.
- `shots_test.go` (tag `shots`) draws the screens on this page from an invented server.
</details>

## License

[GPL-3.0](LICENSE). Use it, change it and share it. If you share a changed version, share its source too.
