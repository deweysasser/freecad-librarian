# freecad-librarian: design

Status: approved 2026-12-26. Decisions marked **[user]** were made by the
user; everything else is the author's proposal and can be changed.

## Intent

A web library for FreeCAD designs that keeps itself up to date. FreeCAD's saved
previews show whatever was on screen, and a flat folder of `-vN` files is hard
to browse. A static prototype (`prototype/`) solved both on 333 real files: it
groups versions, draws every design from one angle, and turns any version in
3D. This makes it a server that several people can use. **[user]**

## Goals

1. Runs in containers on a server and watches folders, updating the library
   when files change. **[user]**
2. Sign-in through OIDC. **[user]**
3. A directory per user. Users see and change only their own files. **[user]**
4. A design tagged `public` is visible, read-only, to every user. **[user]**
5. Tags on designs, and a tag index on the main page. **[user]**
6. Upload and download through the web page and the API. **[user]**
7. An API with tokens: upload, download, search, add and remove tags. Good
   enough to write a FreeCAD plugin against. **[user]**
8. The prototype's automatic versioning, unchanged. **[user]**
9. A 3MF of all bodies in a file, downloaded or pushed to Bambuddy. **[user]**
10. Files may arrive by Syncthing, git, upload or anything else that writes
    into the folder. **[user]**

## Non-goals for version 1

- The FreeCAD plugin itself. The API is built for it; the plugin comes later.
- Editing designs, check-in/check-out, slicing, talking to printers.
- Running git or Syncthing. Something else fills the folder.
- Deleting or renaming files through the app.
- Git history on a design, which the prototype had. Running git inside folders
  other people control can execute their configuration.
- Cards for STL or 3MF files that match no design.
- Anonymous access, even to `public` designs.

## Anti-goals: failures even if everything else works

- One user reaching another's files, names, tags or previews without `public`.
- Losing or silently overwriting a design.
- The app becoming the only place the files, in their original form, exist.
- One bad file stopping the library, or a hostile one reaching other users'.

## Approaches considered

| | Trade-off |
|---|---|
| **A. Plain folders are the truth (chosen by the user)** | Any tool can fill the folder, and dropping the app loses only tags. Files can change underneath the app. |
| B. A managed store with a database | Cleanest uploads, but every other route needs an importer, and leaving needs an export. |
| C. A git repo per user, written by the server | Free history, but FreeCAD files barely compress between saves, and it fights Syncthing. |

Language: Go **[user]**, started from `deweysasser/golang-program` **[user]**.
FreeCAD does the heavy work, so Rust's speed would not show.

## Shape

```
 browser, plugin, scripts                Syncthing / git / copy
        |  HTTPS (reverse proxy)                  |
   +----v--------------------+          +---------v---------+
   | server (Go)             |<-watch---| /library/<user>/  |
   |  pages, API, OIDC,      |--upload->|  ordinary files   |
   |  scanner, thumbnails    |          +-------------------+
   |  /data: SQLite, cache   |
   +----+--------------------+
        | Unix socket: one connection, one user's files
   +----v--------------------+
   | converter (FreeCAD)     |  a new container per connection, started and
   | converter, converter... |  killed by systemd; no network, no mounts
   +-------------------------+
```

Two images from one repo. The **server** is the static Go binary on distroless,
as the template builds it. The **converter** has FreeCAD and a small Python
worker. They share no directory: jobs and results travel over the socket.

## The library

**Finding files.** Watch each user's directory tree with inotify, and rescan
everything every 10 minutes in case an event is missed. A changed file is read
once its size and time have been still for 5 seconds. Ignored: anything
starting with `.`, `*.FCBak`, Syncthing temporary files, and symlinks, which are
never followed. File identity is its SHA-256.

**Designs and versions.** Exactly the prototype's `split()`: `Salt Jar v5` is
version 5 of `Salt Jar`; `v0_4_1`, `v4b` and `Crate-v4-Assembly` work as they do
there; no suffix sorts first. A design is (user, folder, name without version),
ignoring case. The highest version is the current one. The page keeps the
warning when an older version was saved last.

**Exports and notes.** `.3mf`, `.stl`, `.step` and `.stp` files, and `.md` notes,
attach to a design by name with the prototype's rules, but only within one
user's directory. An export whose FreeCAD version is gone is listed on the
design. The rules move to Go with the prototype's behaviour as test cases.
Names alone cannot always tell whose an export is, so where it is listed is a best
guess, and who may see it is decided separately and cautiously: if the export's
name also begins with the words of another design, at least as many words as the
chosen design has, only the owner sees it, even if the chosen design is `public`.
Case, accents, separators and version numbers are ignored in that comparison,
and whatever could be read either way counts both ways. An export whose name
begins with the name of a longer public design is shown there, even if it was
made from a design with a shorter name, such as a part called `Lid` of `Jar`
beside a design `Jar Lid`.

**Disappearing files.** A version that vanishes leaves the page. If all of a
design's files vanish, its tags are kept, hidden, for 90 days, and return if the
design does, **except `public`**, which its owner must add again. Otherwise an
unrelated file reusing an old name would be shared. The same goes when new files
replace all of a design's versions at once. If a new
design contains a file with the same SHA-256 as a vanished one, the owner is offered the old tags. They are not moved automatically.

**Sharing is by content.** Adding `public` shares what the design has at that moment.
While it is public, content that appears on it and was never seen anywhere else in the
user's library is shared too. Content that is or was elsewhere, up to 90 days after it was
last seen, is not: a file moved or copied there from elsewhere never shares itself.
The owner sees which files others see, and shares the rest by removing `public` and
adding it again.

**Conflicts.** `.sync-conflict-` copies are not versions. They are shown on the
design as a warning, with a download link.

## Conversion

The converter opens a design in headless FreeCAD and never saves it. It returns
a mesh of what was visible when the file was saved, with the prototype's rules
and compressed format, and the list of bodies. The server validates the mesh
strictly, draws the thumbnail itself with a small software renderer (same
camera, light and edge lines as the viewer), and caches both.

**Links.** 36 of the 333 real files link to others, one of them outside
`3D-Design`. The server reads the links from the file, and gives the converter
those files too, following links only inside the same user's directory. When a
linked file changes, everything that depends on it is converted again.

**Isolation.** FreeCAD files are treated as able to run code, so nothing inside
the converter is trusted to contain it. The server connects to a Unix socket;
systemd accepts it and starts a **new container for that connection**
(`Accept=yes`, as `notmuchui` does for its archives), with the connection as its
input and output. On one connection the server sends one user's files only.
- systemd enforces the time limit and removes the container afterwards. Hostile
  code can't outlive it, or meet another user's files.
- The server needs no right to start containers.
- Each container has no network, no mounts, a read-only root with a small
  temporary directory, no capabilities, and CPU, memory and process limits.
- A batch is up to 20 files, each in its own process with 120 seconds.
A hostile file can still spoil other results in its own batch: its owner's.
For development and tests, the server can run a command instead of the socket.

A result is cached under its owner and the hashes of the file **and every file it
links to**. One user is never served another's result, and a missing link that
turns up causes a retry. A failure is recorded the same way, shown on the design
with its reason, and otherwise retried only when the owner asks.

**FreeCAD version.** 26.3, pinned, from conda-forge, which has Linux builds of it.
22 of the real files were saved by 26.3; the rest by 1.0 and 1.1.
**Nobody has run this in a container yet, so it is the first thing to build.**

## Users and permissions

OIDC authorization code flow with PKCE. An optional setting limits sign-in to
a group. An account is the issuer and subject, never the name or email.

At first sign-in the account gets a directory named after its
`preferred_username`, made safe. If that directory exists and belongs to no
account, sign-in is refused until the operator links it in the configuration, so
nobody inherits files by choosing a name. The configuration can also map an
account to an existing directory, and mark a directory read-only to the app
(for a git checkout).

| | Owner | Another user, design `public` | Another user, otherwise |
|---|---|---|---|
| See, view in 3D, download, export 3MF | yes | yes | no: 404, as if absent |
| Push to Bambuddy | yes, own key | yes, own key | no |
| Tag, upload, replace | yes | no | no |

`public` covers every version of a design, including later ones that link to
nothing new, and the exports
and notes **in the design's own folder**. Exports matched from other folders stay
visible to the owner only: matching is by name, so sharing them could publish a
file from a private folder. Others can make a 3MF of the design instead.

A public assembly shows the parts it links to, in 3D and in its 3MF, even if
those designs are not `public`. Their FreeCAD files are not downloadable. Adding
`public` lists these parts and explains all of this first, and that is the owner's
agreement to share them. A version that links to anything else, directly or
through a part, or whose links can't be read, is hidden from everybody else until
the owner removes `public` and adds it again: code in a design made by somebody
else could otherwise fetch a private file into a picture that others see.
While a public design has a version that others don't see, or a conflicting copy
of one, they see only those exports and notes that were in the list when `public`
was added. The rest stays hidden until the owner removes `public` and adds it again.

**Losing access.** Sessions last 7 days, and signing in checks the group again.
Tokens stop working when their owner has not signed in for 90 days. An operator
command disables an account at once, with its sessions and tokens.

There is no administrator who can see everything; the operator has the disk.

## Tags

Lower case, up to 50 characters, letters, digits, `-`, `_`, `.`, `:` and `/`.
They belong to the design, so a new version keeps them. They live in SQLite.
`public` is the only one with a meaning. `GET /api/v1/tags/export` returns all of
a user's tags as JSON, so they can leave too.

## The pages

The prototype's look, with a tag index above the grid: each tag with its count.
Clicking tags narrows the grid (all must match) together with the search, the
folder and "mine / shared with me". Search covers names, files, notes and tags.

```
 FreeCAD designs  [search________]  [Recently saved v] [All folders v]  Upload  dewey
 Mine | Shared with me
 rack 14   gridfinity 11   kitchen 9   phone 7   public 5   untagged 160
 +--------+ +--------+ +--------+
 |  3D    | |  3D    | |  3D    |
 | Hook   | | Crate  | | Basket |
 | v4     | | v4     | |        |
 | #home  | | #rack  | | #grid  |
 +--------+ +--------+ +--------+
```

The design view keeps the viewer and version list, and adds: tag editing,
Download, and **3MF**, which lists the file's bodies, all ticked, then downloads
or sends to Bambuddy. A page refreshes itself when the library changes. "Copy
open command" goes away: the files are no longer on the reader's machine.

## 3MF and Bambuddy

The converter meshes the ticked bodies more finely than the preview (0.05 mm)
and writes one 3MF with a named object per body, in the position they have in
the design. Tested by hand on two real files. The list holds:
- every PartDesign body, ticked, including hidden ones and test pieces **[user]**;
- linked parts, and solids from other workbenches that nothing else is built
  from, ticked if they were visible when the file was saved.
Name: `<file name>.3mf`.

Each user saves their own Bambuddy API key, so files arrive as theirs, and may
choose a Bambuddy folder. The operator configures the one Bambuddy address, so
users cannot aim the server at other hosts. The push is
`POST /api/v1/library/files` with `X-API-Key`. It adds a file and never starts a
print. Bambuddy keeps earlier copies; the page says so when pushing again.

## API

Under `/api/v1`, JSON, documented by an OpenAPI file the server also serves.
Authenticate with `Authorization: Bearer fcl_...`, or the browser's session.

| | |
|---|---|
| `GET /designs?q=&tag=&folder=&scope=mine,shared` | search, in pages with a cursor |
| `GET /designs/{id}` | versions, exports, tags, bodies, conversion state |
| `PUT`, `DELETE /designs/{id}/tags/{tag}` | add, remove |
| `GET /tags` | tags with counts |
| `GET /files/{id}` | download, with `ETag` = content hash |
| `PUT /files?path=folder/Name v3.FCStd` | upload |
| `GET /files/{id}/mesh`, `/thumbnail` | what the page uses |
| `POST /files/{id}/3mf` `{bodies, to: download or bambuddy}` | returns a job |
| `GET /jobs/{id}` | state, then the result's address |

**Uploads never overwrite silently.** A new path succeeds. An existing one is
refused with 409, unless `If-Match` names the content being replaced; if that is
no longer the content on disk, 412. `?as=next-version` saves under the next free
`-vN` in that design's own style and returns the name. Uploads are written to a
temporary file and swapped into place in one step. **A replaced file is kept in
`/data/replaced` for 30 days**, and its owner can download it. If the file
swapped out is not the one named, because something else wrote it in that
instant, the swap is undone and the upload refused. Accepted: `.FCStd`, `.3mf`, `.stl`,
`.step`, `.stp`, `.md`; 200 MB; never through a symlink or outside the directory.

**Tokens** are made on the web page only, shown once, stored hashed, and named,
with optional expiry and last use. Each is **read** or **read and write**. A
token never exceeds its owner, and cannot make tokens or read the Bambuddy key.
Changing the `public` tag needs a read-and-write token.

## Data and operation

- `/data`: SQLite (accounts, tags, token hashes, Bambuddy keys encrypted with a
  key from the environment), replaced files, and the cache. **The database and the
  replaced files need a backup**; the cache is rebuilt from the library.
- Health endpoint, structured logs, and Prometheus metrics: designs, queue
  length, conversion failures, last completed scan.
- Settings by flags and environment, as in the template; mappings in a file.
- Sessions in `HttpOnly`, `Secure`, `SameSite=Lax` cookies; changes from a
  browser also check the origin. Downloads are sent as attachments. Notes are
  shown as plain text.

## Deploying on the server (in `system-administration`, separately)

Pocket ID client, a Tailscale Service, two quadlets, database backup, alert and
Homepage tile. Two things to settle then:

- **Files.** The Syncthing hub on the server would hold `Printing`, ignoring `.git`,
  `.claude`, `CLAUDE.md` and `backup`. It must include `3rdParty`, because a
  design links into it. The app needs write access to files the `syncthing`
  account owns.
- **Bambuddy** is also on the server, and a host cannot reach a Tailscale Service it
  serves itself, so the push needs an agreed route.

Manyfold is removed afterwards, as its own change.

## Order of work

1. FreeCAD 26.3 in the locked-down converter, over the real files. It passes if at
   least 320 of the prototype's 326 successes convert, and their outer dimensions
   match to 0.1 mm or 0.1 %, whichever is larger. The prototype's meshes are on
   a workstation, in `~/snap/freecad/common/gallery-test/mesh`. Record their dimensions,
   without file names, as test data first. If it fails, stop and reconsider.
2. Scanner, versions, thumbnails and pages for one user.
3. Sign-in, directories per user, tags, `public`.
4. API, tokens, uploads.
5. 3MF, then Bambuddy.
6. Deployment.

## Testing

- Version grouping and export matching: tables of real names, from the prototype.
- Permissions: every route, as owner, other user with and without `public`, and
  signed out. A route missing from the table fails the test.
- Uploads: simultaneous writes, stale `If-Match`, path tricks, a full disk.
- Converter: a file that hangs, one that crashes, one that tries the network, one
  that leaves a process behind, and a worker that lies about its results.
- `public` with same-named designs and exports in other folders.
- Files changing mid-scan; Syncthing conflicts; a renamed design.
- Before release, the real 333 files on a copy.

## Left to the builder

Package layout, SQL schema, the renderer, job file format, and exact limits.
