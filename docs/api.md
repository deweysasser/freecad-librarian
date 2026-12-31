# Writing a program against the API

This is for someone who writes a FreeCAD add-on or a script. It shows the calls that such a program needs, in the
order in which it needs them. Every field, limit and error code is in the server's own description, at
`/api/v1/openapi.yaml`. The server also gives out this guide, at `/api/v1/guide.md`, and `/llms.txt` for language models.

The examples are for bash, with curl 7.87 or newer and jq. A test runs them against a real server, so they work as
they are. They expect two variables:

- `LIBRARIAN`: the server's address, such as `https://designs.example.com`
- `TOKEN`: a token, made on the web page under your name. It begins with `fcl_` and is shown once.

A token either only reads, or reads and writes. Uploads, tags and 3MF files need one that writes. It stops working
when it expires or is deleted, when the account is disabled, and when its owner has not signed in for 90 days.
Tokens can't make tokens, or touch the owner's key and settings for Bambuddy.

```sh
# With the token in a file descriptor, other users of this machine don't see it in the list of processes.
api() {
	curl -sS --fail-with-body -H @<(printf 'Authorization: Bearer %s\n' "$TOKEN") "$@"
}

api "$LIBRARIAN/api/v1/me" | jq
```

`me` says whose token it is, whether it may `write`, whether the folder is `read_only`, and the largest upload. If
`problem` is not empty, the list of designs is not up to date, and it says why.

## List all designs

Lists come in pages. Go on with the `next` of each page as the `cursor`, until it is empty. The first page alone is
not the list.

```sh
# designs [CURL OPTION...]: every design that fits, as one line of JSON each
designs() {
	local cursor='' page
	while true; do
		page=$(api "$LIBRARIAN/api/v1/designs" --url-query limit=500 --url-query "cursor=$cursor" "$@") || return
		jq -c '.designs[]' <<< "$page"
		cursor=$(jq -r .next <<< "$page")
		[ -n "$cursor" ] || return 0
	done
}

designs | jq -r '[.id, .owner, .folder, .name, .current.path] | @tsv'
```

`current` is the highest version; its `id` is a file's. `GET /designs/{id}` has all versions, exports and notes.
`/tags`, `/folders` and `/replaced` have pages of the same kind.

A design is all files with one name, in whatever folders. `folder` is its own one, and `folders` lists every folder
with a version of it. `folder=` in a search takes the folders inside it along.

## Search

```sh
# Own designs with both words in a name, a note or a tag
designs --url-query scope=mine --url-query 'q=jar kitchen' | jq -r .name

# Designs that have both tags, from everybody who shares them
designs --url-query tag=kitchen --url-query tag=printed | jq -r .name
```

## Upload

The path is in the owner's folder. Folders are made as needed.

```sh
api -T 'Salt Jar v1.FCStd' "$LIBRARIAN/api/v1/files" --url-query 'path=kitchen/Salt Jar v1.FCStd' | jq
```

If there is a file at that path already, nothing is overwritten: the answer is 409 `exists`, and `there` says what is
there. The new file is saved at once, but it takes 5 seconds or more until it is in the lists, because the server
waits until files are still. `GET /events` tells a program that stays open when to look again. A script can ask:

```sh
sha=$(sha256sum < 'Salt Jar v1.FCStd' | cut -d ' ' -f 1)
design=
until [ -n "$design" ]; do
	sleep 1
	design=$(designs --url-query scope=mine --url-query 'q=salt jar' |
		jq -r --arg sha "$sha" 'select(.current.sha256 == $sha) | .id')
done
file=$(api "$LIBRARIAN/api/v1/designs/$design" | jq -r .current.id)
```

## Tags

They belong to the design, not to a version. Write `/` in a tag as `%2F`, and `.` as `%2E`.

```sh
api -X PUT "$LIBRARIAN/api/v1/designs/$design/tags/kitchen" | jq -c .tags
api -X PUT "$LIBRARIAN/api/v1/designs/$design/tags/size%2Fsmall" | jq -c .tags
api -X DELETE "$LIBRARIAN/api/v1/designs/$design/tags/kitchen" | jq -c .tags
```

The tag `public` shares the design with everybody who can sign in. Show the owner first what that is, and send the
`ETag` of what they saw. If anything has changed since then, the answer is 412 `changed` and nothing is shared. The list also has all that the
versions link to. A later version that links to anything else is not shared, nor are exports and notes that were not in the list, until its owner removes `public` and adds it
again: `hidden` in the design says so.

```sh
seen=$(api -o sharing.json -w '%header{etag}' "$LIBRARIAN/api/v1/designs/$design/sharing")
jq -r '.files[] | .path, (.linked // [] | .[] | "  shows " + .)' sharing.json
api -X PUT -H "If-Match: $seen" "$LIBRARIAN/api/v1/designs/$design/tags/public" | jq -c .tags
```

## Download

```sh
etag=$(api -o jar.FCStd -w '%header{etag}' "$LIBRARIAN/api/v1/files/$file")
```

The `ETag` is the file's SHA-256 in quotes. Keep it with the file: it is what a later replacement names. If a
download breaks off, the file is shorter than its `Content-Length`, and curl reports that.

## Save a new version

This is the right way for most add-ons, as every state stays. The server finds the next free number, in the style of
the design's names, and says which path it took.

```sh
echo 'another state' >> jar.FCStd
api -T jar.FCStd "$LIBRARIAN/api/v1/files" --url-query as=next-version \
	--url-query 'path=kitchen/Salt Jar v1.FCStd' | jq -r .path
```

## Replace a file

Send the `ETag` that you have for the content you mean to replace.

```sh
api -T jar.FCStd -H "If-Match: $etag" "$LIBRARIAN/api/v1/files" \
	--url-query 'path=kitchen/Salt Jar v1.FCStd' | jq
```

If something else has saved the file since, the answer is 412 `changed` and the file stays as it is. Then ask the
person, or save a next version. Don't fetch the new `ETag` and try again by yourself: that overwrites the other
change. Here the same request comes a second time:

```sh
status=$(api -o problem.json -w '%{http_code}' -T jar.FCStd -H "If-Match: $etag" \
	"$LIBRARIAN/api/v1/files" --url-query 'path=kitchen/Salt Jar v1.FCStd') || true
echo "$status $(jq -r .error problem.json)" # 412 changed
```

The file that was replaced can be downloaded for 30 days:

```sh
old=$(api "$LIBRARIAN/api/v1/replaced" | jq -r '.files[0].id')
api -o before.FCStd "$LIBRARIAN/api/v1/replaced/$old"
```

## Make a 3MF

First get the list of bodies. If you choose among them, send the `bodies_id` of that list along: a choice from an old
list is refused with 409 `changed`. The ID ends when the server restarts; then get the list again.
Without `bodies` you get those that are `ticked`, and need no `bodies_id`.

```sh
file=$(api "$LIBRARIAN/api/v1/designs/$design" | jq -r .current.id)
until api -o bodies.json "$LIBRARIAN/api/v1/files/$file/3mf"; do sleep 1; done # 409 not_ready while it is converted
jq -r '.bodies[] | [.name, .label, .kind, .ticked] | @tsv' bodies.json

job=$(jq '{bodies_id, bodies: [.bodies[] | select(.kind == "body") | .name]}' bodies.json |
	api -X POST -H 'Content-Type: application/json' -d @- "$LIBRARIAN/api/v1/files/$file/3mf" | jq -r .id)

state=
until [ "$state" = done ]; do
	sleep 1
	api -o job.json "$LIBRARIAN/api/v1/jobs/$job"
	state=$(jq -r .state job.json)
	[ "$state" != failed ] || { jq -r .message job.json; break; }
done
api -o "$(jq -r .name job.json)" "$LIBRARIAN$(jq -r .result job.json)"
```

A program should give up after a while: a 3MF may take 5 minutes, and may have to wait for others. The result
is there for an hour at most. With `"to": "bambuddy"` the server sends the file to Bambuddy, with the key that the
person has saved on the web page, and there is no `result`. `GET /files/{id}/sent` lists what the person has sent of
that design and Bambuddy still has. `"remove": [{"id": …, "seen": …}]`, with values from that list, moves these files to
Bambuddy's trash once the new one is found there. The job's `removals` says what became of each. Show people what you
are going to remove.

The 3MF has every body in its place in the design. Bambu Studio puts each object on the plate by itself, so there the
heights between bodies are lost.

## Delete and move

```sh
api -X DELETE "$LIBRARIAN/api/v1/designs/$design"
designs --url-query scope=mine --url-query deleted=1 | jq -r 'select(.deleted) | .name'
api -X POST "$LIBRARIAN/api/v1/designs/$design/restore"

api --json '{"folder":"kitchen/jars"}' "$LIBRARIAN/api/v1/designs/$design/move" | jq -c '.done, .left'
```

Deleting marks files: they stay in the folder for 30 days, nobody else sees them, and the owner sees them with
`deleted=1` on any list. `restore` takes it back. The same exist for one file, under `/files/{id}`.

A move takes the files that the lists have, so one that was uploaded seconds ago stays where it is. It never replaces
a file, and says in `left` which files stayed and why. The lists follow some seconds later, and
moved files have new IDs then. A public design whose versions all leave its folder has to get `public` again.

## Errors

Every error is JSON: `error` is a code for programs, `message` a sentence that can be shown to a person. Decide by the
code, as one status has several. These are worth handling:

| Status and code | What to do |
|---|---|
| 401 `signed_out` | The token is wrong, expired or deleted, or its owner must sign in on the web page again. Ask for another. |
| 403 `read_only_token` | Ask for a token that can write. |
| 403 `read_only` | Nothing can be uploaded to this person's folder. Trying again doesn't help. |
| 404 `not_found` | It is gone, or not shared any more. The two look the same on purpose. Search again: a file's ID may change when it is renamed. |
| 409 `exists` | Save it as the next version, or ask whether to replace what `there` names. |
| 409 `changed`, 412 `changed` | Somebody was faster. Get the thing again and let the person decide. |
| 409 `not_ready` | There is no preview yet. The design's `conversion` says whether there will be one: `waiting` and `running` pass, `empty` and `failed` stay. |
| 413 `too_large` | A file can have 200 MB. |
| 429 `too_many` | Wait as long as `Retry-After` says. At once a person can have 3 uploads, 5 downloads and 2 exports. |
| 503, 507 `disk_full`, 500 | The server has a problem that its operator must solve. Keep the file and try later. |
