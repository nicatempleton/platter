# Platter

A NAS you run from the terminal. It takes over a clean Debian 13 server and looks
after ZFS pools, SMB, NFS and iSCSI shares, snapshots, disk health and alerts.

    sudo ./platter install     # packages, services and timers. No pool, share or login is created
    platter                    # the app. It asks for sudo itself

Every change shows the exact commands first. Destructive ones need a name typed.

## Where things are

| What | Where |
|---|---|
| Settings (who may use what, snapshot counts, alerts) | `/etc/platter/platter.json` |
| Your own Samba settings, never touched | `/etc/platter/override/smb.conf` |
| Every change Platter made | `/var/log/platter.log` |
| Disk history and alerts | `/var/lib/platter/` |
| Generated | `/etc/samba/smb.conf`, `/etc/exports.d/platter.exports`, targetcli's saved config |

ZFS is the only record of pools, folders, sizes and snapshots. Without Platter the
shares keep working, since they are ordinary Samba, NFS and LIO. What stops is
snapshots, disk checks and alerts, which are `platter` run from systemd timers.

## Timers and services

- `platter-check.timer`: disks and pools every ten minutes, also on any ZFS state change
- `platter-snapshots.timer`: hourly
- `platter-boot.service`: imports pools on late disks (iSCSI, slow USB) before sharing, and exports iSCSI ones at shutdown
- `zfs-scrub-monthly@POOL.timer`: Debian's own, switched on per pool

Samba and NFS only run while a share uses them.

## Building and testing

Needs Go 1.27: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o platter .` and `go test .`

`rig_test.go` (tag `rig`) drives the app against real ZFS, Samba, NFS and iSCSI. It
erases disks and only runs on a VM with six spare disks whose serials start with RIG.

## Not there yet

UPS shutdown, updates, SSH settings, growing a pool that has several groups of disks,
log, cache and spare disks, and servers that do not use netplan.
