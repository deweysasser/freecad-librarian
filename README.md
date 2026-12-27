# freecad-librarian

A web library for FreeCAD designs. It watches a folder for each person, groups files like `Salt Jar v1.FCStd` and
`Salt Jar v2.FCStd` into one design with versions, and shows every version in 3D in the browser.

- The files stay ordinary files. Syncthing, git, a copy or an upload may bring them, and without this program nothing
  is lost but the tags.
- Tags, and a search over names, notes and tags.
- Upload and download, on the page or through an [API](docs/api.md) with tokens. An upload never overwrites silently,
  and what it replaces is kept for 30 days.
- 3MF files of the bodies in a design, to download or to send to Bambuddy. Older versions that you sent
  there can be moved to its trash with it.
- Sign-in through OpenID Connect. People see their own designs, and those that others have tagged `public`.
- FreeCAD runs in containers of its own that are thrown away, as a design can run code.

It runs on Linux. The converter is for x86-64 only.

## Try it out

This needs Go, podman with cgroups v2, and a systemd session of your own. It runs on your machine for you alone,
without a sign-in. The converter's image takes some minutes to build, and 3 GB.

```sh
make
make image-converter
deploy/trial start      # the converter's socket, as units of your user
mkdir -p ~/librarian-trial/data ~/librarian-trial/library/ann
cp -r ~/some/designs ~/librarian-trial/library/ann/
./freecad-librarian serve --local-user ann \
    --data ~/librarian-trial/data --library ~/librarian-trial/library \
    --converter "$XDG_RUNTIME_DIR/freecad-convert/convert.sock"
```

Then open <http://127.0.0.1:8080>. The first previews appear after some seconds, and each design takes a few more.

With `--local-user`, everyone who can connect is that person. **Never put a proxy in front of it.**

To remove it all, stop the server with Ctrl-C and run

```sh
deploy/trial stop       # removes the units and the socket
podman rmi freecad-librarian-converter
rm -r ~/librarian-trial
```

The units are in `$XDG_RUNTIME_DIR`, so they are gone after a restart anyway.

## Run it for others

[docs/deploying.md](docs/deploying.md): containers and units, sign-in, file ownership, backup, metrics, and what to do
if previews don't appear.

## What to know before you share

**`public` shares a design with everybody who can sign in**: all versions, mostly later ones too, and the exports and notes in
the same folder. The page lists what others will see before it adds the tag.

- **Which exports and notes belong to a design is decided by their names, and names can mislead.** An export whose name
  could belong to two designs is shown to its owner only. The other way round, `Jar-Lid.stl` beside a public design
  `Jar-Lid` is shared with it, even if you meant the lid of a private `Jar`. The same can happen to a new export with
  the name of a private design that you have deleted, and to one whose FreeCAD files are all gone and whose name begins
  like that of a public design.
- **A file that was elsewhere in your library before does not share itself** when it is moved or copied to a public
  design. This also hides some files that you would have shared: after a renaming, or if two designs have the same
  note. The page marks each file that others see, and says why another is hidden. To release those, remove `public` and
  add it again. If the name is the reason, rename the file. Where over 2,000 names begin with the same word, exports
  with that word stay hidden.
- **`public` goes away** when all versions of a design are replaced at once or disappear, also with a folder that is
  only missing for a while, such as a disk that is not mounted. Other tags come back with the files within 90 days;
  `public` must be added again.
- **A public assembly shows its linked parts**, in 3D and in 3MF files, even if they are private, and later changes to
  those parts show too. The parts' own files can't be downloaded. But the assembly's file can, and FreeCAD writes the
  paths of its linked parts into it.
- **A design that somebody else made could give away the files it links to.** It can have code in it, which runs when
  the server makes the preview, and that code can write what it reads into the picture or the 3MF that others get. The list
  you see before sharing has all those files, also the missing ones. Share the design only if everybody may have them.
- **A version that links to something you have not agreed to stays hidden from others**, also if it does so through a
  part that you did agree to. The page says which file it is. Remove `public` and add it again to see the new list and share it.
- **While others don't see one of the versions, whatever the reason, they see only those exports and notes that were in
  the list when you added `public`.** The rest stays hidden, also when that version changes or goes, until you remove `public`
  and add it again. A conflicting copy that Syncthing made of a version counts as such a version.
- **Names of linked parts are left out of what others see, but not those of parts that an add-on such as A2plus has
  imported.** They look like any other solid.
- **Taking somebody out of the sign-in group ends their access only with their session (up to 7 days) and their tokens
  (up to 90).** The operator's `account disable` works at once.
- **Designs of other people can have code in them**, which your FreeCAD may run when you open one.

## Other limits

- A file can have 200 MB, a design with everything it links to 500 MB, and a person 20,000 files. A preview ends after
  2 minutes, a 3MF after 5, and both at 4 GB of memory.
- Links are followed within one person's folder only.
- Replaced files are kept for 30 days without a limit on their size.
- A new address of the identity provider means new accounts for everybody.
- If two people want the same folder name, the second becomes `ann-2`.
- Uploads need a local file system. NFS does not have the exchange of two files that they use.
- Bambu Studio puts each object of a 3MF on the plate by itself, so there the heights between bodies are lost. The file
  has them right.
- Nothing can be deleted or renamed on the page. Do that in the folder.

## Development

`make test` runs the tests, `make test-converter` checks that the converter's container holds hostile designs, and
`make test-image` starts the server's image as it runs in earnest. `make test-page` needs Chrome; `page.spec.js` says
what else. The [design](docs/superpowers/specs/2026-12-26-freecad-librarian-design.md) explains the decisions.

Started from [golang-program](https://github.com/deweysasser/golang-program), kept as the `template` remote.

`make hooks` installs a pre-push hook that refuses a push carrying something private: a host name, an e-mail
address or the name of one of your own designs. It works only in a clone where it is installed, and what it looks
for is set outside the repository: see `utils/check-private.sh`. Run `git config check-private.public template`
so that the template's commits, which are public already, aren't checked.
