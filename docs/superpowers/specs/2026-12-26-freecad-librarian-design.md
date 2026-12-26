# freecad-librarian: design

Status: draft, awaiting approval. Decisions marked **[user]** were made by the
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
        | /work: one job at a time, by files
   +----v--------------------+
   | converter (FreeCAD)     |  no network, no library, no /data
   +-------------------------+
```

Two images from one repo. The **server** is the static Go binary on distroless,
as the template builds it. The **converter** has FreeCAD and a small Python
worker. They share only the `/work` directory.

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

**Disappearing files.** A version that vanishes leaves the page. If all of a
design's files vanish, its tags are kept, hidden, for 90 days, and return if the
design does. If a new design contains a file with the same SHA-256 as a vanished
one, the owner is offered the old tags. They are not moved automatically.

**Conflicts.** `.sync-conflict-` copies are not versions. They are shown on the
design as a warning, with a download link.

## Conversion

The converter opens a design in headless FreeCAD and never saves it. It returns
a mesh of what was visible when the file was saved, with the prototype's rules
and compressed format, and the list of bodies. The server validates the mesh
strictly, draws the thumbnail itself with a small software renderer (same
camera, light and edge lines as the viewer), and caches both by content.

**Links.** 36 of the 333 real files link to others, one of them outside
`3D-Design`. The server reads the links from the file, and gives the converter
those files too, following links only inside the same user's directory. When a
linked file changes, everything that depends on it is converted again.

**Isolation.** FreeCAD files are treated as able to run code. The converter:
- has no network, a read-only root, no capabilities, and CPU and memory limits;
- sees only the files of the job it is running;
- gets jobs for one user per container lifetime. It exits when the next job is
  another user's, and the service manager restarts it, so nothing survives from
  one user to the next;
- runs each job in its own process, killed after 120 seconds.

A failure is recorded against the content hash, shown on the design with its
reason, and retried only when the file changes or the owner asks.

**FreeCAD version.** 26.3, from conda-forge, pinned. Some real files need it.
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

`public` covers every version, export and note of a design, including later
ones; the page says so when the tag is added. A link target that is not itself
`public` still appears inside a public assembly's mesh, but is not downloadable.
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
the design. Tested by hand on two real files. "All bodies" includes hidden ones
and test pieces **[user]**, hence the tick boxes. A file with no PartDesign body
offers its top-level solids instead. Name: `<file name>.3mf`.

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
temporary file and renamed into place. Accepted: `.FCStd`, `.3mf`, `.stl`,
`.step`, `.stp`, `.md`; 200 MB; never through a symlink or outside the directory.

**Tokens** are made on the web page only, shown once, stored hashed, and named,
with optional expiry and last use. Each is **read** or **read and write**. A
token never exceeds its owner, and cannot make tokens or read the Bambuddy key.
Changing the `public` tag needs a read-and-write token.

## Data and operation

- `/data`: SQLite (accounts, tags, token hashes, Bambuddy keys encrypted with a
  key from the environment), and the cache. **Only the database needs a backup**;
  the cache is rebuilt from the files.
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

1. FreeCAD 26.3 in the locked-down converter, over the real files, compared with
   the prototype's 326 meshes. Stop and reconsider if this fails.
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
- Converter: a file that hangs, one that crashes, one that tries the network.
- Files changing mid-scan; Syncthing conflicts; a renamed design.
- Before release, the real 333 files on a copy.

## Left to the builder

Package layout, SQL schema, the renderer, job file format, and exact limits.
