# Running freecad-librarian on a server

This is for the person who runs the server. The [README](../README.md) says what it does, what its limits are, and
how to try it out on a workstation first.

It has been run with rootless podman 4.9 on Ubuntu's kernel and systemd. What this document says about rootful podman
and SELinux has not been tried.

## What runs

| Part | What it is |
|---|---|
| The server | One container that stays: web pages, API, sign-in, the scanner, the database. It needs the library, a data folder and the converter's socket. |
| The converter | FreeCAD in a container that lives for one batch of designs. `freecad-convert.socket` listens, and systemd starts `freecad-convert@.service` for each connection. |

FreeCAD designs can run code, so the converter is built to hold a hostile one: no network, no mounts, no
capabilities, a read-only root, and limits on memory, time and processes. Each connection carries the files of one
person only. The server can reach the socket, but has no right to start containers. Don't give it podman's socket.

You need an x86-64 machine with systemd, podman, cgroups v2 and Python 3.9 or newer. The server takes about 300 MB
of memory, up to 1 GB more for a hostile preview, and at most two converters work at a time, each with up to 4 GB and
two CPUs. The converter's image takes 3 GB of disk.

**The library must be on a local file system** such as ext4, XFS or Btrfs. Uploads swap files with `renameat2` and
its exchange flag, which NFS does not have.

## Rootless or rootful

The question is who may use the converter's socket. Its mode is 0660, and the server connects as the user it has
inside its container.

- **Rootless, recommended.** One ordinary user runs both parts under their own systemd. The socket, the database and
  the library are theirs. `--userns=keep-id` gives the server's container the same user ID as outside, so it can use
  all three. The converter's code runs under a subordinate ID that owns nothing on the host.
- **Rootful.** The units go to `/etc/systemd/system`, and the socket is `/run/freecad-convert/convert.sock`, owned by
  root. Make a user and group for the server, set `SocketGroup=` to that group with `systemctl edit
  freecad-convert.socket`, and run the server with `--user` and their numbers, without `keep-id`. Without a user
  namespace the converter runs as the host's `nobody`, so a way out of the container leads to more than in the
  rootless case.

The rest describes the rootless way.

## Install

As root, make the user. It needs subordinate IDs, which `useradd` gives to ordinary users, and its services must run
while nobody is signed in:

    useradd --create-home librarian
    loginctl enable-linger librarian
    install -D -m 0755 deploy/until-hangup /usr/local/lib/freecad-librarian/until-hangup

`/usr/local/lib/freecad-librarian` is where the converter's unit looks for `until-hangup`. It is a small script that
ends the container when the server hangs up, which podman does not do by itself.

The rest is done as that user, in a session of its own (`machinectl shell librarian@`; with `su` there is no user
systemd), in a checkout of this repo.

1. Build both images. They must be from the same commit.

       make image image-converter

   If there are releases, their workflow has published both under one version. Pull them instead, and give them the
   names that the units use:

       podman pull ghcr.io/OWNER/freecad-librarian:VERSION ghcr.io/OWNER/freecad-librarian-converter:VERSION
       podman tag ghcr.io/OWNER/freecad-librarian:VERSION localhost/freecad-librarian
       podman tag ghcr.io/OWNER/freecad-librarian-converter:VERSION localhost/freecad-librarian-converter

   To follow main instead of releases, use `main` as the VERSION: each push publishes both under the name of its
   branch, whether its tests pass or not. `latest` is the last tag, and `stable` the last that is not a candidate.

   See whether the converter works, before the server uses it, on a small folder of designs:

       make
       ./freecad-librarian check-converter --library ~/some/small/folder --exec \
           'podman run --rm -i -a stdin -a stdout --pull=never --log-driver=none --network=none --read-only --tmpfs /tmp localhost/freecad-librarian-converter'

2. Install the units:

       mkdir -p ~/.config/systemd/user ~/.config/containers/systemd ~/.config/freecad-librarian
       cp deploy/freecad-convert.socket deploy/freecad-convert@.service ~/.config/systemd/user/
       cp deploy/freecad-librarian.container ~/.config/containers/systemd/

3. Make the folders, and an empty list of accounts:

       mkdir -p ~/freecad-librarian/data ~/freecad-librarian/library
       touch ~/.config/freecad-librarian/accounts.yaml

   If the library is elsewhere, change its `Volume=` in `freecad-librarian.container`.

4. Write `~/.config/freecad-librarian/server.env`, readable by this user only (`chmod 600`):

       FCL_PUBLIC_URL=https://designs.example.com
       FCL_OIDC_ISSUER=https://id.example.com
       FCL_OIDC_CLIENT_ID=freecad-librarian
       FCL_OIDC_GROUP=designers
       FCL_ACCOUNTS=/accounts.yaml
       FCL_METRICS_LISTEN=0.0.0.0:9090
       OIDC_CLIENT_SECRET=...

   At the identity provider, allow `https://designs.example.com/oidc/callback`.

5. Start it, and see whether both parts work:

       systemctl --user daemon-reload
       systemctl --user enable --now freecad-convert.socket
       systemctl --user start freecad-librarian
       curl http://127.0.0.1:8080/healthz

   Check that the user's systemd may limit memory, CPUs and processes. Otherwise podman refuses to start converters:

       cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers

   This must show `cpu`, `memory` and `pids`.

With SELinux, the volumes need `:Z`, or `:z` if something else uses them too, and the policy may keep the server from
the socket; `SecurityLabelDisable=true` in the quadlet turns it off for this container.

To remove everything: stop and disable the units, delete the files of step 2, run `systemctl --user daemon-reload`,
and delete the data folder and the images. The library stays as it is.

## The reverse proxy

The server speaks plain HTTP on 127.0.0.1:8080. Put a proxy with HTTPS in front, on the address in `FCL_PUBLIC_URL`.
The proxy must

- pass the `Host` header on unchanged, as requests from other sites are recognised by it;
- let through bodies of 200 MB, and not cut off slow ones;
- not buffer `/api/v1/events`, and leave it open: it is a stream without an end.

**Never put a proxy in front of a server with `--local-user`.** That option signs in everyone who can connect. The
server refuses requests that look as if a proxy had passed them on, but it can't recognise every proxy.

Don't publish the metrics address: it asks nobody to sign in.

## Settings

Each is a variable in the environment. `freecad-librarian serve --help` shows the flags of the same names; a flag wins.
The two secrets come from the environment only, so that no list of processes has them.

| Variable | |
|---|---|
| `FCL_LIBRARY` | Folder with everyone's folders. The image has `/library`. |
| `FCL_DATA` | Folder for the database, replaced files and the cache. The image has `/data`. One server at a time can use it. |
| `FCL_LISTEN` | Address to serve on, 127.0.0.1:8080 by default. The image has 0.0.0.0:8080, inside its own network. |
| `FCL_CONVERTER` | The converter's socket, `/run/freecad-convert/convert.sock` by default. Or `exec:` and a command, for development. |
| `FCL_METRICS_LISTEN` | Address for `/metrics`. Without it there are none. |
| `FCL_PUBLIC_URL` | The address that browsers use, with https and without a path. |
| `FCL_OIDC_ISSUER` | The identity provider's address. |
| `FCL_OIDC_CLIENT_ID` | This server's ID there. |
| `OIDC_CLIENT_SECRET` | Its secret. |
| `FCL_OIDC_GROUP` | Only people in this group may sign in. Without it, everyone the provider knows. |
| `FCL_OIDC_GROUPS_CLAIM` | The claim that lists a person's groups, `groups` by default. |
| `FCL_ACCOUNTS` | The file that links people to folders, below. It is read at the start. |
| `FCL_BAMBUDDY_URL` | The one Bambuddy that people can send 3MF files to. |
| `LIBRARIAN_KEY` | 32 random bytes in base64 (`openssl rand -base64 32`). It protects people's Bambuddy keys in the database, and is needed for Bambuddy only. |
| `FCL_LOCAL_USER` | For trying it out: everyone is this user. It works only on a loopback address, so not in a container with a network of its own. |
| `FCL_DEBUG` | More in the log, such as every request. |
| `FCL_QUIET` | Warnings and errors only. |
| `FCL_OUTPUT_FORMAT` | `jsonl`, `terminal` or `auto`. |

For Bambuddy, each person makes an API key there and saves it on this server's page. Files then arrive as theirs. In
our test with Bambuddy 1.4.1 only an administrator could make such a key, so you may have to do that for people.
The key needs “Manage Library” and “Read Status”. Its owner needs the rights to upload files, and to see and delete
their own; Bambuddy's group Operators has them.

People can remove files that they sent before when they send a new one. This server only moves those to Bambuddy's
trash, one by one, and only if their content is what was sent. It never empties the trash; Bambuddy does, by default after
30 days. Files are remembered for the address in `FCL_BAMBUDDY_URL`, so with another address the list starts empty.

## People and folders

Who signs in for the first time gets a new folder in the library, named after their user name at the provider. If
that name belongs to another account, the new one is `ann-2`. If there is a folder of that name that belongs to
nobody, they are refused: otherwise anyone could get at files by choosing a name. The page then shows the issuer and
subject to put in the accounts file:

    - issuer: https://id.example.com
      subject: 0f8fad5b-d9cb-469f-a165-70867728950e
      dir: ann
    - issuer: https://id.example.com
      subject: 7c9e6679-7425-40de-944b-e07fc1f90ae7
      dir: bob
      readonly: true

`readonly` keeps the server from writing there, which is right for a git checkout. Restart the server after a change.

**An account is the issuer and the subject.** If the provider's address changes, everybody gets a new account, and the
tags, tokens and Bambuddy keys stay with the old ones. To give a folder to the new account, first link the old one to
another folder that exists. Disable old accounts that nobody uses any more with `account disable`.

The commands for accounts work while the server runs, and name an account by its folder:

    podman exec freecad-librarian /freecad-librarian account list
    podman exec freecad-librarian /freecad-librarian account disable ann

**Taking somebody out of the group does not end their access at once.** A session lasts up to 7 days, and tokens work
until 90 days after the last sign-in. `account disable` ends both immediately. It also hides the designs that the
person shares. `account enable` lets them sign in again, but they need new tokens.

**If the library's disk is mounted after the server has started**, the container still has the empty folder below it.
Restart the server then.

If a folder is suddenly empty, the server keeps its list, as a disk may only be missing. If the files are gone on
purpose, `account accept-empty ann` accepts that.

## File ownership, and Syncthing

The server needs to read everything in the library, and to write to every folder in it, as an upload is a new file
that takes its place in one step. A file that an upload has written belongs to the server's user.

**Give each person their folder before Syncthing gets it.** Either link the folder in `accounts.yaml`, or let them sign in
once and see in `account list` which folder is theirs. Otherwise the designs can end up in a folder that belongs to nobody,
or to somebody else with the same name.

- **Simplest: Syncthing runs as the same user as the server.** Then there is nothing to do.
- **Otherwise share a group.** Put both users in it, give the library to it with `chgrp -R`, and set
  `chmod -R g+rwX` and `g+s` on all folders. Both programs need `UMask=0002` in their units (for the server,
  `PodmanArgs=--umask=0002`). For the server's container, add `GroupAdd=keep-groups`, or `PodmanArgs=--group-add=keep-groups` where
  quadlet is too old for that, so that it keeps the group. Turn on "Ignore Permissions" for the folder in Syncthing,
  as it can't change the mode of files that belong to the server.

Copies that Syncthing makes of a file changed in two places (`.sync-conflict-`) are shown on the design as a warning,
to its owner only.

**Don't let Syncthing carry what runs on the machine that receives it.** Anyone who can write to one of the folders
could then run programs on the others. The server itself runs nothing that it finds there, but shells, editors, git
and coding agents do. Put this in `.stignore` **on every machine**, as Syncthing does not sync that file:

    .git
    .claude
    CLAUDE.md
    CLAUDE.local.md
    AGENTS.md
    .mcp.json
    .envrc
    .vscode
    .idea
    .obsidian
    Makefile
    *.py
    *.sh
    *.FCMacro

FreeCAD designs can have code in them too. That is the risk of opening somebody else's design in FreeCAD, however it
arrives.

Large libraries may need more inotify watches. The log says so once ("Can't watch every folder"); then raise
`fs.inotify.max_user_watches`. Until then the scan every 10 minutes finds the changes.

## All previews stay "waiting"

Files, tags and search work without the converter, so this is easy to miss. Ask in this order. If `journalctl --user`
shows nothing, root sees the same with `journalctl --user-unit=...` in place of `--user -u ...`.

**1. Does the server reach a converter?** Its log, and the check that uses the same way as the server:

    journalctl --user -u freecad-librarian | grep converter
    podman exec freecad-librarian /freecad-librarian check-converter \
        --library /library/ann/kitchen --socket /run/freecad-convert/convert.sock

The check converts every design in that folder, so name a small one. It ends with "the converter works", or gives a
reason for each design, on your terminal only.

| In the server's log or from the check | Reason |
|---|---|
| `connect: no such file or directory` | `freecad-convert.socket` is not running, or its folder is not mounted at `/run/freecad-convert` |
| `connect: permission denied` | The server's user in the container is not the socket's owner, nor in its group |
| `connection reset by peer`, or `EOF` | The converter ended without an answer. Go on with step 2 |
| `Can't write to the cache` | The data folder is full or not writable. `librarian_conversion_stopped` is 1 then |

**2. Why does the converter end?**

    systemctl --user status freecad-convert.socket
    journalctl --user -u 'freecad-convert*' | grep -v ' container \| image '

What designs or FreeCAD print is never in the journal, only messages from podman and the reason why a unit ended:

| In the journal | Reason |
|---|---|
| `status=203/EXEC` | `until-hangup` is not in `/usr/local/lib/freecad-librarian`, not executable, or there is no `/usr/bin/python3` |
| `status=125` | Podman could not start the container. The line before says why, such as `image not known` |
| `status=1`, without a line before | The converter's own program failed. Go on with step 3 |
| `stopped: the peer closed the connection` | The server hung up. That is normal when it is restarted, or gives up: after 3 minutes, or 6 for a 3MF |
| `result 'timeout'` | It ran for 105 minutes, longer than 20 conversions can take |
| `Too many incoming connections` | More than 4 converters. Something else uses the socket, or containers hang: `podman ps` |

**3. What does the converter say?** Run it by hand, where its messages go to your terminal:

    podman run --rm -i -a stdin -a stdout -a stderr --log-driver=none --pull=never --network=none \
        --read-only --tmpfs /tmp localhost/freecad-librarian-converter < /dev/null

A good one says nothing and ends with status 0. Then see whether FreeCAD starts:

    podman run --rm --log-driver=none --pull=never --network=none \
        --entrypoint freecadcmd localhost/freecad-librarian-converter --version

**Never leave out `--log-driver=none`.** Podman's usual driver copies all output to the journal, and that is every
design and every preview.

The server tries again by itself, at the latest after 10 minutes. A single design that has "failed" is no sign of a
broken converter: its owner sees the reason on the page and can try again there.

**A broken converter can also say of every design that it "failed".** The server saves that, and does not try again
after the converter is repaired. This makes it try all failures and timeouts once more. The server must be stopped:

    systemctl --user stop freecad-librarian
    podman run --rm --userns=keep-id --user $(id -u):$(id -g) --network=none --log-driver=none \
        -v ~/freecad-librarian/data:/data localhost/freecad-librarian retry-failed
    systemctl --user start freecad-librarian

## Metrics and logs

`/metrics` has numbers only, no names of people or designs. `account` is an ID that `account list` shows too.

| Metric | |
|---|---|
| `librarian_designs` | Designs of all accounts that are not disabled |
| `librarian_versions{conversion}` | Their versions by state: `waiting`, `running`, `ready`, `empty`, `failed` |
| `librarian_queue_length` | Versions that wait or are being converted |
| `librarian_conversion_failures_total{cause}` | Since the start. `design`: FreeCAD could not convert one. `converter`: a connection failed or broke off |
| `librarian_conversion_stopped` | 1 while results can't be saved |
| `librarian_last_scan_timestamp_seconds{account}` | The last complete scan of a folder, or 0 for none since the start |
| `librarian_library_problem{account,reason}` | 1 while a list is out of date or lacks files. The reason is `missing`, `empty`, `many`, `index`, `unread` or, if it is only that files are over 200 MB, `large`. Accounts that are disabled have neither this nor the one above |

Worth an alert:

    # The converter is broken, or nothing gets done
    increase(librarian_conversion_failures_total{cause="converter"}[30m]) > 5
    min_over_time(librarian_queue_length[3h]) > 0
    librarian_conversion_stopped == 1
    # FreeCAD fails for one design after the other. After an update that is the converter, and not the designs
    increase(librarian_conversion_failures_total{cause="design"}[1h]) > 10
    # A folder is missing, unreadable or suddenly empty, for 15 minutes
    librarian_library_problem{reason!="large"} == 1
    # No scan for an hour, for 30 minutes, as the first scan of a large library takes a while
    time() - librarian_last_scan_timestamp_seconds > 3600

A first run over a large library keeps the queue busy for longer than 3 hours, at a few seconds for each design.

`/healthz` gives 200, or 503 if the database does not answer. It stays 200 when only the converter is broken.

The log has one JSON object per line, with IDs and no names, paths, search words or tokens.

## Backup

| | |
|---|---|
| The library | The designs themselves. Back it up as you would without this server. |
| `librarian.db` | Accounts, tags, what is shared, tokens (as hashes) Bambuddy keys (encrypted) and default folders. Nothing can make it again. |
| `replaced/` | Files that uploads have replaced, for 30 days. It has no size limit, so watch the disk. |
| `accounts.yaml`, `server.env` | The settings. Keep `LIBRARIAN_KEY` apart from the database, as together they give the Bambuddy keys away. |
| `cache/`, `exports/`, `lock` | Leave out. The cache is made again, at the cost of converting everything. Exports live for an hour. |

Copy the database with SQLite's own command. A plain copy of the file while the server runs lacks what is still in
`librarian.db-wal`, or is broken:

    (umask 077 && sqlite3 ~/freecad-librarian/data/librarian.db ".backup '/srv/backup/librarian.db'")

To restore, stop the server, delete `librarian.db-wal` and `librarian.db-shm`, put `librarian.db` and `replaced/`
back, and start it. **An old database brings back old rights:** designs that have since been made private are shared
again, and accounts that have been disabled and tokens that have been deleted work again. Do that part once more
before you let people in.

**If `LIBRARIAN_KEY` is lost**, or another one is set, the saved Bambuddy keys can't be read and count as not saved.
People enter them again. Nothing else depends on it.

## Update

Update the server and the converter together, from the same commit. An older converter makes other people's exports
fail when a design has linked parts.

First back up the database, as above: an older server refuses a database that a newer one has changed. Then

    git pull
    make image image-converter

Check the new converter with a small folder, as in step 1 above, and only then

    systemctl --user restart freecad-librarian

Also compare the three units and `until-hangup` with the ones you installed. Converters need no restart: the next
connection uses the new image. `podman image prune` removes the images that nothing uses any more; the converter's has 3 GB.
