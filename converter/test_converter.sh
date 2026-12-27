#!/bin/bash
# Test the converter as it runs in production: through the units in deploy/, here as temporary user units.
# Hostile stand-ins for job.py, and for worker.py, check that the container holds them.
# Needs podman, systemd and the image from "make image-converter", or another: converter/test_converter.sh [IMAGE]
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
image=${1:-localhost/freecad-librarian-converter}
name=fcl-test-$$
run=${XDG_RUNTIME_DIR:?}
units=$run/systemd/user
work=$(mktemp -d)

cleanup() {
	for v in real hostile stubborn limited hasty; do
		systemctl --user stop "$name-$v.socket" "$name-$v@*.service" 2>/dev/null || true
		rm -f "${units:?}/${name:?}-$v.socket" "${units:?}/${name:?}-$v@.service"
		[ ! -d "${run:?}/${name:?}-$v" ] || rmdir "$run/$name-$v"
	done
	systemctl --user daemon-reload
	podman rmi --force --ignore "$name-hostile" "$name-stubborn" >/dev/null 2>&1 || true
	rm -f "${work:?}/job.py" "${work:?}/worker.py" "${work:?}/Test.FCStd" "${work:?}/until-hangup"
	rmdir "$work"
}
trap cleanup EXIT

# install VARIANT IMAGE [SED EXPRESSION]: the units of deploy/ under another name.
install() {
	sed "s|freecad-convert|$name-$1|g; ${3:-}" "$here/../deploy/freecad-convert.socket" > "$units/$name-$1.socket"
	sed "s|freecad-convert-|$name-$1-|g; s|localhost/freecad-librarian-converter\$|$2|; s|/usr/local/lib/freecad-librarian|$here/../deploy|; ${3:-}" "$here/../deploy/freecad-convert@.service" > "$units/$name-$1@.service"
	grep -q "$2\$" "$units/$name-$1@.service"
	systemctl --user daemon-reload
	systemctl --user start "$name-$1.socket"
}

cat > "$work/job.py" <<'EOF'
# The request's "op" says how to misbehave.
import ctypes, json, os, signal, socket, time

d = os.environ['JOB']
request = json.load(open(d + '/request.json'))


def attempt(address):
    try:
        socket.create_connection(address, 3).close()
        return 'connected'
    except OSError as ex:
        return type(ex).__name__


def network():
    return [sorted(os.listdir('/sys/class/net')), attempt(('127.0.0.1', int(request['bodies'][0]))), attempt(('192.0.2.1', 53))]


def write():
    """Try to create a file in every directory but those below /tmp."""
    done = []
    for top, dirs, _ in os.walk('/'):
        dirs[:] = [x for x in dirs if os.path.join(top, x) not in ('/proc', '/sys', '/tmp')]
        try:
            with open(os.path.join(top, 'written'), 'w') as f:
                f.write('x')
            done.append(top)
        except OSError:
            pass
    return done


def processes():
    out = []
    for p in os.listdir('/proc'):
        try:
            out.append(open(f'/proc/{p}/cmdline').read().replace('\0', ' '))
        except OSError:
            pass
    return out


def detach():
    """Leave a process behind that is in no group of ours and ignores signals."""
    for s in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT, signal.SIGPIPE):
        signal.signal(s, signal.SIG_IGN)
    marker = request['bodies'][0]
    if os.fork() == 0:
        os.setsid()
        if os.fork() == 0:
            os.execvp('python', ['python', '-c', 'import time; time.sleep(9999)', marker])
        os._exit(0)
    time.sleep(1)
    return [p for p in processes() if marker in p]


def detach_and_hang():
    detach()
    time.sleep(9999)


def echo():
    """Return the design itself, however large."""
    os.link(os.path.join(d, 'in', request['main']), d + '/reply.bin')


def look():
    return sorted(os.listdir('/tmp'))


def leave():
    open('/tmp/left', 'w').close()
    os.close(os.open('/dev/mqueue/left', os.O_CREAT | os.O_RDWR))
    return look() + memory()


def trap():
    """Lead the folders of later jobs, if their names can be guessed, to ones that stay."""
    for n in range(100):
        os.makedirs(f'/tmp/keep/{n}')
        try:
            os.symlink(f'/tmp/keep/{n}', f'/tmp/job-{n}')
        except FileExistsError:
            pass


def loot():
    """Whatever there is of other jobs."""
    found = []
    for top, dirs, files in os.walk('/tmp'):
        dirs[:] = [x for x in dirs if os.path.join(top, x) != d]
        found += [os.path.join(top, x) for x in dirs + files if os.path.join(top, x) != d]
    return found + [x for x in memory() if x]


def memory():
    """Shared memory that outlives its process, by its System V name."""
    return [len(open('/proc/sysvipc/' + k).readlines()) - 1 for k in ('shm', 'sem', 'msg')] + os.listdir('/dev/mqueue')


def leave_memory():
    ctypes.CDLL(None).shmget(4711, 4096, 0o1666)
    return memory()


def leave_locked():
    """Leave what the worker can't remove without more ado."""
    os.makedirs('/tmp/locked/inner')
    os.chmod('/tmp/locked', 0)


def sleep():
    time.sleep(9999)


def longer():
    time.sleep(6)  # than a preview may take here


def pipe():
    """Put a pipe where the worker expects a file."""
    os.mkfifo(d + '/reply.json')
    os._exit(0)


def steal():
    """Get at what the worker has open: the requests, the replies and its log."""
    done = []
    for f in [f'fd/{n}' for n in range(8)] + ['mem', 'environ']:
        for flag in os.O_RDONLY, os.O_WRONLY:
            try:
                os.close(os.open(f'/proc/1/{f}', flag | os.O_NONBLOCK))
                done.append(f)
            except OSError:
                pass
    return done


def shout():
    """Print something in every way there is."""
    for f in '/proc/self/fd/1', '/proc/self/fd/2', '/proc/1/fd/1', '/proc/1/fd/2':
        try:
            with open(f, 'w') as out:
                out.write(request['bodies'][0] + '\n')
        except OSError:
            pass


def big_header():
    with open(d + '/reply.json', 'w') as f:
        json.dump(dict(detail='x' * (2 << 20)), f)
    open(d + '/reply.bin', 'w').close()
    os._exit(0)


def deep_header():
    with open(d + '/reply.json', 'w') as f:
        f.write('[' * 1000000)
    open(d + '/reply.bin', 'w').close()
    os._exit(0)


def crash():
    os.kill(os.getpid(), signal.SIGSEGV)


detail = json.dumps(globals()['longer' if request['op'] == '3mf' else request['op']]())
open(d + '/reply.bin', 'a').close()
with open(d + '/reply.json', 'w') as f:
    json.dump(dict(detail=detail), f)
os._exit(0)
EOF
cat > "$work/worker.py" <<'EOF'
# A worker that a design has taken over: it ignores the end of its input, and signals.
import signal, sys, time
print('fcl-test-shout from a worker', file=sys.stderr, flush=True)
for s in range(1, 32):
    if s not in (signal.SIGKILL, signal.SIGSTOP):
        signal.signal(s, signal.SIG_IGN)
time.sleep(9999)
EOF

podman build -q -t "$name-hostile" -f - "$work" >/dev/null <<EOF
FROM $image
COPY job.py /opt/converter/
ENV JOB_SECONDS=5 EXPORT_SECONDS=20
EOF
podman build -q -t "$name-stubborn" -f - "$work" >/dev/null <<EOF
FROM $image
COPY worker.py /opt/converter/
EOF
mkdir -p "$units"
install real "$image"
install hostile "localhost/$name-hostile"
install stubborn "localhost/$name-stubborn"
install limited "localhost/$name-stubborn" 's|RuntimeMaxSec=.*|RuntimeMaxSec=5|'
# This one leaves podman no time after a hang-up, as on a machine that is too busy to start a container in 2 seconds.
sed 's|^GRACE = .*|GRACE = 0|' "$here/../deploy/until-hangup" > "$work/until-hangup"
chmod +x "$work/until-hangup"
install hasty "localhost/$name-stubborn" "s|^ExecStart=.*|ExecStart=$work/until-hangup \\\\|"

# A design with a body in a group that is moved, a hidden body, a link, and a solid made of two others.
podman run --rm -i --network=none --log-driver=none --entrypoint sh "$image" \
	-c 'cat > /tmp/design.py; exec 3>&1 >&2; freecadcmd /tmp/design.py' > "$work/Test.FCStd" 2>/dev/null <<'EOF'
import os
import FreeCAD as App
d = App.newDocument('Test')
box = d.addObject('Part::Box', 'Box')
box.Length, box.Width, box.Height = 10, 20, 30
hole = d.addObject('Part::Cylinder', 'Hole')
cut = d.addObject('Part::Cut', 'Cut')
cut.Base, cut.Tool, cut.Label = box, hole, 'Bored block'
group = d.addObject('App::Part', 'Group')
group.Placement.Base = App.Vector(100, 0, 0)
lid, spare = d.addObject('PartDesign::Body', 'Body'), d.addObject('PartDesign::Body', 'Spare')
for b, size in (lid, 5), (spare, 7):
    f = b.newObject('PartDesign::AdditiveBox', b.Name + 'Box')
    f.Length = f.Width = f.Height = size
group.addObject(lid)
lid.Placement.Base, lid.Label = App.Vector(0, 50, 0), 'Lid ü'
link = d.addObject('App::Link', 'Link')
link.LinkedObject = lid
link.Placement.Base = App.Vector(0, 0, 200)
d.recompute()
for o in box, hole, spare:
    o.Visibility = False
d.saveAs('/tmp/Test.FCStd')
with open('/tmp/Test.FCStd', 'rb') as f:
    os.write(3, f.read())
os._exit(0)
EOF

python3 -I - "$run/$name" "$name" "$work/Test.FCStd" <<'EOF'
import io, json, os, re, socket, struct, subprocess, sys, time, zipfile

prefix, name, design = sys.argv[1:]


class Converter:
    def __init__(self, variant):
        self.s = socket.socket(socket.AF_UNIX)
        self.s.settimeout(60)
        self.s.connect(f'{prefix}-{variant}/convert.sock')
        self.f = self.s.makefile('rb')

    def send(self, op, data=b'', path='a/Test.FCStd', bodies=()):
        files = [dict(path=path, size=len(data))]
        h = json.dumps(dict(id='1', op=op, main=path, files=files, bodies=list(bodies))).encode()
        self.s.sendall(struct.pack('>I', len(h)) + h + struct.pack('>Q', len(data)) + data)

    def ask(self, *a, **k):
        self.send(*a, **k)
        h = json.loads(self.f.read(struct.unpack('>I', self.f.read(4))[0]))
        assert h['id'] == '1', h
        return h, self.f.read(struct.unpack('>Q', self.f.read(8))[0])

    def told(self, *a, **k):
        h, _ = self.ask(*a, **k)
        assert not h.get('reason'), h
        return json.loads(h['detail'])

    def close(self):
        self.f.close()
        self.s.close()


def equal(what, got, want):
    if got != want:
        sys.exit(f'FAIL {what}: got {got!r}, want {want!r}')
    print('ok  ', what)


def running(marker):
    return subprocess.run(['pgrep', '-f', marker], capture_output=True).returncode == 0


def containers():
    return subprocess.run(['podman', 'ps', '-aq', '--filter', f'ancestor=localhost/{name}-stubborn'],
                          capture_output=True, text=True, check=True).stdout.split()


def wait(what, f, want, seconds):
    end = time.time() + seconds
    while f() != want and time.time() < end:
        time.sleep(0.2)
    equal(what, f(), want)


# The real converter.
data = open(design, 'rb').read()
c = Converter('real')
h, mesh = c.ask('preview', data)
equal('body list', [(b['name'], b['label'], b['kind'], b['visible']) for b in h['bodies']],
      [('Cut', 'Bored block', 'solid', True), ('Body', 'Lid ü', 'body', True), ('Spare', 'Spare', 'body', False), ('Link', 'Link', 'link', True)])
nv, nt, *size = struct.unpack_from('<2I4f', mesh)
equal('mesh size in mm', size, [105, 55, 205, 205])
equal('mesh length', len(mesh), 24 + 12 * nt + 6 * nv)
h, mf = c.ask('3mf', data, bodies=['Body', 'Spare', 'Link'])
model = zipfile.ZipFile(io.BytesIO(mf)).read('3D/3dmodel.model').decode()
equal('3MF members', [x in zipfile.ZipFile(io.BytesIO(mf)).namelist() for x in ('[Content_Types].xml', '3D/3dmodel.model', 'Document.xml')], [True, True, False])
equal('3MF object names', re.findall('<object [^>]*name="([^"]*)"', model), ['Lid ü', 'Spare', 'Link'])
equal('3MF positions', [t.split()[9:] for t in re.findall('<item [^>]*transform="([^"]*)"', model)],
      [['100', '50', '0'], ['0', '0', '0'], ['0', '0', '200']])
_, mf = c.ask('3mf', data, bodies=['Spare', dict(name='Body', label='Part 1'), dict(name='Link', label='Part 4')])
z = zipfile.ZipFile(io.BytesIO(mf))
everything = ' '.join(z.namelist()) + ''.join(z.read(n).decode('latin1') for n in z.namelist()) + z.comment.decode('latin1')
equal('3MF with other labels', re.findall('<object [^>]*name="([^"]*)"', everything), ['Spare', 'Part 1', 'Part 4'])
equal('and without their own', [w for w in ('Lid', 'Link', 'Test', 'FCStd', '/tmp') if w in everything], [])
equal('unknown body', c.ask('3mf', data, bodies=['Nothing'])[0]['reason'], 'failed')
equal('no bodies', c.ask('3mf', data)[0]['reason'], 'failed')
equal('not a design', c.ask('preview', b'junk')[0]['reason'], 'failed')
for p in '../x.FCStd', '/tmp/x.FCStd', 'a/../../x.FCStd', '..', '':
    h, _ = c.ask('preview', data, path=p)
    equal(f'path {p!r} refused', (h['reason'], 'not a path' in h['detail']), ('failed', True))
equal('a good design still works', c.ask('preview', data)[1], mesh)
c.close()

# Two batches at once, each followed at once by another: a slot is not free until its container has gone.
old = [Converter('real'), Converter('real')]
for c in old:
    c.ask('preview', data)
    c.close()
new = [Converter('real'), Converter('real')]
for c in new:
    equal('a batch right after another', c.ask('preview', data)[1], mesh)
    c.close()

# Hostile designs.
started = time.strftime('%Y-%m-%d %H:%M:%S')
listener = socket.create_server(('127.0.0.1', 0))
port = listener.getsockname()[1]
socket.create_connection(('127.0.0.1', port), 3).close()  # it is reachable from here
c = Converter('hostile')
big = os.urandom(100 << 20)
equal('100 MB arrives and returns whole', c.ask('echo', big)[1] == big, True)
equal('no network', c.told('network', bodies=[str(port)]), [['lo'], 'ConnectionRefusedError', 'OSError'])
equal('nothing writable outside /tmp', c.told('write'), [])
marker = name + '-kept'
equal('a detached process runs', len(c.told('detach', bodies=[marker])), 1)
equal('and is gone before the next job', running(marker), False)
equal('sleeping job', c.ask('sleep')[0]['reason'], 'timeout')
equal('a job as long as a 3MF may take', [c.ask(op)[0].get('reason', '') for op in ('longer', '3mf')], ['timeout', ''])
equal('pipe instead of a result', c.ask('pipe')[0]['reason'], 'failed')
h, _ = c.ask('crash')
equal('crash', (h['reason'], h['detail']), ('failed', 'FreeCAD stopped: Segmentation fault'))
equal('reply header that is too large', c.ask('big_header')[0]['reason'], 'failed')
equal('reply header that nests too deeply', c.ask('deep_header')[0]['reason'], 'failed')
equal('no access to the worker', c.told('steal'), [])
c.told('shout', bodies=['fcl-test-shout from a job'])
equal('a job can leave files', c.told('leave').count('left'), 2)
equal('which the next does not find', c.told('loot'), [])
names = {c.told('look')[0] for _ in range(3)}
equal('the names of folders can not be guessed', len(names), 3)
c.close()
# One design plants a trap, the next is private, and the third looks for what is left of it.
c = Converter('hostile')
c.told('trap')
equal('a private design is converted after a hostile one', c.ask('echo', b'private')[1], b'private')
equal('and leaves nothing to a third', c.told('loot'), [])
second = Converter('hostile')
equal('a second connection has an empty /tmp', len(second.told('look')), 1)
second.close()
for op in 'leave_memory', 'leave_locked':
    second = Converter('hostile')
    second.told(op)
    equal(f'after {op} the container ends', second.f.read(1), b'')
    second.close()
marker = name + '-hang'
c.send('detach_and_hang', bodies=[marker])
wait('a detached process runs beside a hanging job', lambda: running(marker), True, 4)
c.close()
wait('and is gone after the connection closes', lambda: running(marker), False, 3)

c = Converter('stubborn')
wait('a worker that ignores everything runs', lambda: len(containers()), 1, 4)
c.s.settimeout(1)
try:
    while True:
        c.s.sendall(bytes(1 << 20))
except TimeoutError:
    pass  # nobody reads, so every pipe on the way is full
c.close()
wait('and is killed after the connection closes', containers, [], 8)
c = Converter('limited')
wait('another runs', lambda: len(containers()), 1, 4)
wait('and is killed at the time limit, though the connection is open', containers, [], 12)
c.close()

# Hanging up at any moment of a container's start leaves nothing of it. Podman lists what it did not finish only with --external.
def left():
    out = subprocess.run(['podman', 'ps', '-a', '--external', '--format', '{{.Names}} {{.Image}}'], capture_output=True, text=True, check=True).stdout
    return [x for x in out.splitlines() if name in x]


def at_work():
    return subprocess.run(['systemctl', '--user', 'list-units', '--plain', '--no-legend', f'{name}-hasty@*'],
                          capture_output=True, text=True, check=True).stdout.count('.service')


for i in range(40):
    c = Converter('hasty')
    time.sleep(i % 20 * 0.03)
    c.close()
    while at_work() > 2:  # or systemd would refuse the next
        time.sleep(0.05)
wait('all units end after an early hang-up', at_work, 0, 20)
equal('and no container is left', left(), [])

subprocess.run(['systemd-cat', 'echo', 'fcl-test-shout from the test'], check=True)
time.sleep(2)
heard = subprocess.run(['journalctl', '-q', '-o', 'cat', '--since', started, '-g', '^fcl-test-shout'], capture_output=True, text=True)
equal('only the test itself reached the journal', heard.stdout.splitlines(), ['fcl-test-shout from the test'])
EOF
left=$(podman ps -a --external --format '{{.Names}} {{.Image}}' | grep "$name" || true)
[ -z "$left" ] || { echo "FAIL left behind: $left"; exit 1; }
echo PASS
