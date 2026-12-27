#!/bin/bash
# Start the server's image as docs/deploying.md does, with a read-only root and as users it has never heard of,
# and look whether it works. Needs podman, curl and the image: deploy/test_image.sh [IMAGE]
set -euo pipefail
image=${1:-localhost/freecad-librarian}
name=fcl-image-$$
work=$(mktemp -d)

cleanup() {
	podman rm --force --ignore --time=0 "$name" >/dev/null
	# What the container has written may belong to a user of its own.
	podman unshare rm -rf "${work:?}"
}
trap cleanup EXIT

fail() {
	echo "FAIL $1"
	tail -n 20 "$work/log"
	exit 1
}

# start OPTION...: run the server until the next start. /healthz must give 200, and the folders must be usable.
start() {
	podman rm --force --ignore --time=0 "$name" >/dev/null
	podman run --name "$name" --log-driver=none --pull=never \
		--read-only --read-only-tmpfs=false --cap-drop=ALL --security-opt=no-new-privileges \
		-v "$work/data:/data" -v "$work/library:/library" -v "$work/socket:/run/freecad-convert" -p 127.0.0.1::8080 \
		-e FCL_OIDC_ISSUER=https://id.example.com -e FCL_OIDC_CLIENT_ID=librarian -e OIDC_CLIENT_SECRET=not-a-secret \
		-e FCL_PUBLIC_URL=https://designs.example.com "$@" "$image" >"$work/log" 2>&1 &
	local at='' status=''
	for _ in $(seq 100); do
		at=$(podman port "$name" 8080/tcp 2>/dev/null) &&
			status=$(curl -s -o /dev/null -w '%{http_code}' "http://$at/healthz") && [ "$status" = 200 ] && break
		sleep 0.1
	done
	[ "$status" = 200 ] || fail "/healthz gives ${status:-nothing}"
	[ "$(curl -s -o /dev/null -w '%{http_code}' "http://$at/api/v1/me")" = 401 ] || fail 'it lets everybody in'
	podman exec "$name" /freecad-librarian account list | grep -q FOLDER || fail 'the command for accounts does not work'
}

folders() {
	podman unshare rm -rf "$work/data" "$work/library" "$work/socket"
	mkdir "$work/data" "$work/library" "$work/socket"
}

folders
start --userns=keep-id --user "$(id -u):$(id -g)"
[ "$(stat -c %u "$work/data/librarian.db")" = "$(id -u)" ] || fail 'the database belongs to somebody else'
echo 'ok   as the user who runs podman'
start --userns=keep-id --user "$(id -u):$(id -g)"
echo 'ok   again, with the data that is there'

folders
podman unshare chown 12345:23456 "$work/data" "$work/library"
start --user 12345:23456
echo 'ok   as any other user'

podman stop --time 10 "$name" >/dev/null
wait $! || fail 'it does not stop by itself'
echo 'ok   and it stops when asked'
echo PASS
