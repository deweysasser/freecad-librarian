# Decisions made while building version 1

Made without asking, on 2026-12-26 and 27, where the design left something open. Each says what it costs if it is wrong.

## Sharing

- **New links stay private.** A later version of a public design that links to parts the owner didn't agree to is hidden from others until
  `public` is removed and added again. Renaming a linked part counts as a new link. Cost: adding `public` again.
- **While any version is hidden, new exports and notes are hidden too.** Others see only those in the list when `public` was last added.
  Nothing is guessed from file names, as that leaked three times. Cost: harmless exports stay hidden until `public` is added again.
- **A version that can't be indexed counts as hidden:** over 200 MB, unreadable, or not still yet. What is made from it stays its
  owner's, without a version. A version the index had stays as it was last read, so its design keeps it and stays public.
  While any version is not still, all new exports and notes wait. A folder where nothing can be read keeps its index. Cost:
  when it can be read, those exports still need `public` added again.
- **Others see a file only by a grant** for that design and content. A file moved in from another design needs publishing again.
- **A public assembly shows its linked parts** in the 3D view, and its FreeCAD file contains their paths. The linked files stay private.
  Parts copied in by an add-on, or as a "simple copy", can carry their names to others.
- **A subfolder that disappears counts as deleted**, if the design has no version elsewhere. Tags come back within 90 days; `public` has to be added again.
- **A design is its name, in any folder.** Versions in several folders are one design, so that an old version in a backup folder is found. Designs that had one name in several folders were merged, and stayed `public` only if every one was.
- **A design has one folder of its own, and only what is there can be shared.** It is the folder of the current version. For a public design it stays what it was when `public` was added: a file with that name that turns up elsewhere, also as the highest version, is its owner's alone, and so are exports made from it. While there is such a version, new exports and notes are not shared by themselves, as for any version that others don't see. When no shared version is left in that folder the design is not public any more. Cost: after moving a public design, `public` has to be added again.
- **Delete is a mark on content, and the file goes 30 days later.** Nobody else sees it meanwhile, and its owner only on asking. The mark is by content: a deleted file that is moved stays deleted, one that is saved again comes back, and a copy with the same content is deleted with it. **Deleting a file that others see ends `public` for its design**, and for every public design with a file that links to it: exports, previews and 3MF files can all show the deleted content, and taking `public` off is the one step that ends all of that for good. Rules that hid only what was made from the deleted file were tried and left gaps twice. Cost: after deleting an old version of a public design, or restoring one, `public` has to be added again. After 30 days the file is removed if it still has that content and is still deleted; the mark goes once the index has the content nowhere.
- **Deleting a design** takes its versions, their exports and notes, and conflict copies. Of exports that only the name puts with it, those beside a version: the others may be of something else.
- **Moving** renames files inside the person's folder and never replaces one. The index follows by the ordinary scan, so IDs of moved files change.
- **Folders are groups that can't be edited:** a design is in every folder that has a version of it, and in the folders those are in.
- **A preview made while a design was private is used again** when it is published.
- **A disabled account's public designs are hidden.**

## Bambuddy and 3MF

- **Ticked at first:** every PartDesign body, hidden ones too; links and solids only if visible. Cost: a click.
- **Older versions are found by the ID Bambuddy gave**, never by name, so files sent before this feature are not listed.
- **Nothing is removed unless the new file is found in Bambuddy** with the right size, SHA-256 and owner. Sends to an external folder, or with
  a key without "Read Status", therefore never remove anything.
- **A version without a number is never ticked for removal**, as it may be the current one.
- **A token with write access can remove older versions from Bambuddy**, as it can add `public`: a token acts as its person. The API
  guide tells an agent to ask the person before either. Cost: an agent that doesn't ask can move files to Bambuddy's trash.

## Server

- **Converter outages:** a design that was dropped in two outages can be marked failed, and with several short outages that can be many designs.
  `retry-failed` repairs it. A design that really breaks the converter may stay "waiting".
- **Uploads:** missing folders are created, `If-Match: *` is refused, and replaced files are kept for 30 days without a size limit.
- **Accounts belong to the OIDC issuer.** Another issuer means new accounts.
- **Settings:** `--local-user`; `LIBRARIAN_KEY` is read outside the option parser so that no message can show it.
- **Limits:** up to 4 converter containers at once, and 6,000,000 triangles for one design.

## Later

- `GET /files?path=` for a FreeCAD add-on; tags export without vanished designs.
- A size metric or limit for `replaced/`; a limit on links per account, as a member could slow the server.
- The converter's version in its reply, and codes instead of texts between Go and Python; the Go client against the real worker in CI.
- An export as one object: Bambu Studio puts each body on the plate, so heights are lost.
- Whether exports in a separate folder, such as `3MF-Models`, should be shared with their design. They aren't now.
