"""Convert designs sent on standard input, one after another, and write the replies to standard output.

internal/convert/wire.go describes the format. Each design gets a FreeCAD process of its own (job.py),
because one that crashes or hangs must cost only its own result.
"""
import ctypes, json, os, posixpath, select, shutil, signal, stat, struct, subprocess, sys, tempfile, time

MAX_HEADER, MAX_BODY, MAX_PREVIEW = 1 << 20, 500 << 20, 100 << 20
# A 3MF of an assembly of 16 parts took 101 seconds on a busy machine.
SECONDS = {'preview': float(os.environ.get('JOB_SECONDS', 120)), '3mf': float(os.environ.get('EXPORT_SECONDS', 300))}
JOB = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'job.py')

# Where a job can leave something, in the container of deploy/ or in one that is less strict.
PLACES = '/tmp', '/dev/shm', '/dev/mqueue', '/var/tmp', '/run/lock'

# A job runs as the same user. This keeps it out of /proc/1, where it could open the requests and replies,
# forge them, and hide that the server hung up. PR_SET_DUMPABLE is 4.
if ctypes.CDLL(None, use_errno=True).prctl(4, 0, 0, 0, 0):
    sys.exit('prctl failed')

requests = os.fdopen(os.dup(0), 'rb', buffering=0)
replies = os.fdopen(os.dup(1), 'wb')
os.dup2(2, 1)
os.dup2(os.open(os.devnull, os.O_RDONLY), 0)


def read(n):
    out = bytearray()
    while len(out) < n:
        b = requests.read(min(n - len(out), 1 << 20))
        if not b:
            sys.exit(0)  # the server hung up
        out += b
    return bytes(out)


def reply(header, data=None, limit=0):
    h = json.dumps(header).encode()
    size = os.fstat(data.fileno()).st_size if data else 0
    if len(h) > MAX_HEADER or size > limit:
        return reply(dict(id=header['id'], reason='failed', detail='the result is too large'))
    replies.write(struct.pack('>I', len(h)) + h + struct.pack('>Q', size))
    if data:
        shutil.copyfileobj(data, replies, 1 << 20)
    replies.flush()


def safe(path):
    """The path inside the job's directory, or an error if it could lead out of it."""
    clean = posixpath.normpath(path)
    if not path or '\0' in path or clean.startswith('/') or clean.split('/')[0] in ('..', '.'):
        raise ValueError(f'{path!r} is not a path inside the library')
    return clean


def receive(req, d):
    """Write the files under d/in. All of the body is read even if a file can't be written."""
    problem = None
    for f in req.get('files', []):
        out = None
        try:
            p = os.path.join(d, 'in', safe(f['path']))
            os.makedirs(os.path.dirname(p), exist_ok=True)
            out = open(p, 'xb')
        except (OSError, ValueError) as ex:
            problem = problem or str(ex)
        left = f['size']
        while left:
            b = read(min(left, 1 << 20))
            left -= len(b)
            try:
                if out:
                    out.write(b)
            except OSError as ex:
                problem, out = problem or str(ex), None
        if out:
            out.close()
    return problem


def stop(job):
    """Kill the job and everything it started, so that nothing meets the next one."""
    try:
        os.killpg(job.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    if os.getpid() == 1:  # in the container: this reaches processes that left the group too
        try:
            os.kill(-1, signal.SIGKILL)
        except ProcessLookupError:
            pass
    job.wait()
    try:
        while True:
            os.wait()
    except ChildProcessError:
        pass


def left():
    """What jobs have left in PLACES, and shared memory of the old kind."""
    out = [os.path.join(p, name) for p in PLACES if os.path.isdir(p) for name in os.listdir(p)]
    for kind in 'shm', 'sem', 'msg':
        with open('/proc/sysvipc/' + kind) as f:
            out += f.readlines()[1:]
    return out


def clean(d):
    """Remove all that a job could write, as the next may be private and the one after it hostile. Its processes
    must be dead. Outside a container there is more in /tmp than ours, and nothing to protect."""
    if os.getpid() != 1:
        return shutil.rmtree(d, ignore_errors=True)
    for path in left():
        try:
            if os.path.isdir(path) and not os.path.islink(path):
                shutil.rmtree(path, ignore_errors=True)
            else:
                os.unlink(path)
        except OSError:
            pass
    if left():
        sys.exit('a job left something that can not be removed')  # which ends the container, and that removes it


def result(path):
    """Open what a job wrote. A pipe or a link in its place would hang or mislead the worker."""
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    if not stat.S_ISREG(os.fstat(fd).st_mode):
        os.close(fd)
        raise OSError(f'{path} is not a file')
    return os.fdopen(fd, 'rb')


def run(d, op):
    """Run job.py for the request in d. Returns (reason, detail) if it failed."""
    job = subprocess.Popen(['freecadcmd', JOB], cwd=d, env={**os.environ, 'JOB': d, 'HOME': d + '/home'},
                           stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
    seconds = SECONDS.get(op, SECONDS['preview'])
    end = time.monotonic() + seconds
    try:
        while job.poll() is None:
            if time.monotonic() > end:
                return 'timeout', f'FreeCAD took more than {seconds:g} seconds'
            # The server sends nothing during a job, so input means that it hung up.
            if select.select([requests], [], [], 0.05)[0]:
                sys.exit(0)
    finally:
        stop(job)
    if job.returncode == -signal.SIGKILL:  # nothing else sends it before the job has ended
        return 'failed', 'FreeCAD needed too much memory'
    if job.returncode < 0:
        return 'failed', f'FreeCAD stopped: {signal.strsignal(-job.returncode)}'
    if job.returncode:
        return 'failed', f'FreeCAD stopped with status {job.returncode}'


def main():
    while True:
        req = json.loads(read(*struct.unpack('>I', read(4))))
        size, = struct.unpack('>Q', read(8))
        if req['op'] == 'end':
            return
        if size > MAX_BODY or size != sum(f['size'] for f in req.get('files', [])):
            sys.exit('the sizes in the request do not add up')
        d = tempfile.mkdtemp(dir='/tmp')  # a name that no earlier job could foresee
        os.mkdir(d + '/home')
        try:
            problem = receive(req, d)
            if problem:
                reply(dict(id=req['id'], reason='failed', detail=problem))
                continue
            with open(d + '/request.json', 'w') as f:
                json.dump(dict(op=req['op'], main=safe(req['main']), bodies=req.get('bodies', [])), f)
            failed = run(d, req['op'])
            if failed:
                reply(dict(id=req['id'], reason=failed[0], detail=failed[1]))
                continue
            try:
                with result(d + '/reply.json') as f:
                    if os.fstat(f.fileno()).st_size > MAX_HEADER:
                        raise ValueError('the header is too large')
                    header = json.load(f)
                with result(d + '/reply.bin') as data:
                    reply({**header, 'id': req['id']}, data, MAX_BODY if req['op'] == '3mf' else MAX_PREVIEW)
            except (OSError, ValueError, TypeError, RecursionError, MemoryError):
                reply(dict(id=req['id'], reason='failed', detail='FreeCAD stopped without a result'))
        finally:
            clean(d)


main()
