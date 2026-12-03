"""Remote publication for the provider's Linux createOnly resources."""
import base64
import contextlib
import ctypes
import errno
import grp
import hashlib
import json
import os
import pwd
import re
import secrets
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import zipfile

DIR = os.O_PATH | os.O_DIRECTORY | os.O_NOFOLLOW
AT_FDCWD = -100
RENAME_NOREPLACE = 1


class Refused(Exception):
    pass


@contextlib.contextmanager
def closing_fd(fd):
    try:
        yield fd
    finally:
        os.close(fd)


def components(path):
    names = path.split("/")[1:]
    if not path.startswith("/") or any(n in ("", ".", "..") for n in names):
        raise Refused("expected an absolute, clean path")
    return names


def kind(info):
    if stat.S_ISREG(info.st_mode):
        return "file"
    if stat.S_ISDIR(info.st_mode):
        return "directory"
    if stat.S_ISLNK(info.st_mode):
        return "symlink"
    return "other"


def describe_file(fd, req, result):
    # Opening the pinned inode via procfs avoids following a name swapped
    # after lstat. O_NOATIME preserves dates even on strictatime mounts.
    try:
        stream = open("/proc/self/fd/" + str(fd), "rb",
                      opener=lambda path, flags: os.open(path, flags | os.O_NOATIME))
    except PermissionError:
        return
    with stream:
        if not req.get("launcher"):
            result["digest"] = hashlib.file_digest(stream, "sha256").hexdigest()
            return
        text = stream.read(16385).decode("utf-8", "replace")
        if not text.startswith("#!") or len(text.encode("utf-16-le")) // 2 > 4096:
            return
        for line in re.split(r"[\r\n\u2028\u2029]", text):
            match = re.match(r"""^\s*exec\s+(?:'([^']+)'|"([^"]+)"|(\S+))""", line)
            if match:
                result["target"] = next(group for group in match.groups() if group is not None)
                return


def describe(fd, parent, req):
    info = os.fstat(fd)
    result = {
        "kind": kind(info), "mode": format(stat.S_IMODE(info.st_mode), "04o"),
        "owner": user_name(info.st_uid), "group": group_name(info.st_gid),
        "executable": bool(info.st_mode & 0o111),
    }
    if result["kind"] == "file" and req.get("digest"):
        describe_file(fd, req, result)
    if result["kind"] == "symlink" and req.get("link_target"):
        # readlink updates atime on Linux. Only ask for a target if the mount
        # suppresses that update. An uninspected link still blocks publication.
        if os.fstatvfs(parent).f_flag & getattr(os, "ST_NOATIME", 1024):
            result["target"] = os.readlink("", dir_fd=fd)
    return result


def user_name(uid):
    try:
        return pwd.getpwuid(uid).pw_name
    except KeyError:
        return str(uid)


def group_name(gid):
    try:
        return grp.getgrgid(gid).gr_name
    except KeyError:
        return str(gid)


def ownership(req):
    def number(value, lookup):
        if not value:
            return -1
        if value.isascii() and value.isdecimal():
            return int(value)
        return lookup(value)[2]

    return number(req.get("owner"), pwd.getpwnam), number(req.get("group"), grp.getgrnam)


def observe(parent, name, req):
    try:
        fd = os.open(name, os.O_PATH | os.O_NOFOLLOW, dir_fd=parent)
    except FileNotFoundError:
        return {"kind": "absent"}
    with closing_fd(fd):
        return describe(fd, parent, req)


def rename_exclusive(source, parent, name):
    rename = ctypes.CDLL(None, use_errno=True).renameat2
    rename.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
    if rename(AT_FDCWD, os.fsencode(source), parent, os.fsencode(name), RENAME_NOREPLACE) == 0:
        return True
    error = ctypes.get_errno()
    if error in (errno.EEXIST, errno.ENOTEMPTY):
        return False
    if error in (errno.EXDEV, errno.ENOSYS, errno.EINVAL, errno.EOPNOTSUPP):
        raise Refused("the filesystem cannot publish from protected staging with renameat2(RENAME_NOREPLACE)")
    raise OSError(error, os.strerror(error))


def safe_staging_dir(fd):
    info = os.fstat(fd)
    return info.st_uid in (0, os.geteuid()) and (
        not (info.st_mode & 0o022) or bool(info.st_mode & stat.S_ISVTX)
    )


def stage_on(parent, candidates):
    device = os.fstat(parent).st_dev
    for fd in reversed(candidates):
        if os.fstat(fd).st_dev == device:
            directory = f"/proc/{os.getpid()}/fd/{fd}"
            try:
                return tempfile.TemporaryDirectory(prefix=".pulumi-seed-", dir=directory)
            except OSError as exc:
                if exc.errno not in (errno.EACCES, errno.EROFS):
                    raise
    raise Refused("no protected staging directory on the destination filesystem")


def set_metadata(source, req):
    uid, gid = ownership(req)
    if uid != -1 or gid != -1:
        os.chown(source, uid, gid, follow_symlinks=False)
    if req.get("mode"):
        os.chmod(source, int(req["mode"], 8))


def make_entry(source, req):
    if req["kind"] == "file":
        with open(source, "xb") as stream:
            stream.write(base64.b64decode(req["body"]))
    elif req["kind"] == "directory":
        os.mkdir(source)
    elif req["kind"] == "symlink":
        os.symlink(req["target"], source)
    elif req["kind"] == "archive":
        unpack(source, req)
        return
    elif req["kind"] == "copy":
        shutil.copyfile(req["source"], source, follow_symlinks=False)
    else:
        raise Refused("unknown entry type")
    set_metadata(source, req)


def run_private(argv, **kwargs):
    subprocess.run(argv, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, **kwargs)


def archive_name(name, strip):
    if name.startswith("/") or ".." in name.split("/"):
        raise Refused("archive contains an unsafe path")
    return "/".join([part for part in name.split("/") if part not in ("", ".")][strip:])


def extract_tar(payload, source, strip):
    if not hasattr(tarfile, "data_filter"):
        raise Refused("archive extraction requires Python's tar data filter")

    def filter_entry(member, directory):
        member.name = archive_name(member.name, strip)
        if not member.name:
            return None
        if member.islnk():
            member.linkname = archive_name(member.linkname, strip)
        return tarfile.data_filter(member, directory)

    with tarfile.open(payload, "r:*") as archive:
        archive.extractall(source, filter=filter_entry)


def extract_zip(payload, source):
    with zipfile.ZipFile(payload) as archive:
        for member in archive.infolist():
            name = archive_name(member.filename, 0)
            if not name:
                continue
            destination = os.path.join(source, name)
            permissions = member.external_attr >> 16
            if member.is_dir():
                os.makedirs(destination, exist_ok=True)
            elif stat.S_IFMT(permissions) in (0, stat.S_IFREG):
                os.makedirs(os.path.dirname(destination), exist_ok=True)
                with archive.open(member) as stream, open(destination, "xb") as out:
                    shutil.copyfileobj(stream, out)
                os.chmod(destination, permissions & 0o777 or 0o644)
            else:
                raise Refused("zip archive contains a link or special file")


def unpack(source, req):
    if req["format"] not in ("tar.gz", "tar.xz", "tar.bz2", "zip"):
        raise Refused("unsupported archive format")
    if req["strip"] < 0 or (req["format"] == "zip" and req["strip"] != 0):
        raise Refused("strip must be nonnegative and zero for zip archives")
    os.mkdir(source, 0o755)
    payload = os.path.join(os.path.dirname(source), "download")
    run_private(["curl", "-q", "-fsSL", "--retry", "3", "--proto", "=http,https", "--proto-redir", "=http,https",
                 "-o", payload, "--", req["url"]])
    with open(payload, "rb") as stream:
        if hashlib.file_digest(stream, "sha256").hexdigest() != req["sha256"].lower():
            raise Refused("archive SHA-256 verification failed")
    if req["format"] == "zip":
        extract_zip(payload, source)
    else:
        extract_tar(payload, source, req["strip"])
    if req.get("binary"):
        root = os.path.realpath(source)
        binary = os.path.realpath(os.path.join(root, req["binary"]))
        if not binary.startswith(root + "/") or not os.path.isfile(binary) or not os.access(binary, os.X_OK):
            raise Refused("staged archive is missing the declared executable")
    uid, gid = ownership(req)
    for folder, dirs, files in os.walk(source, followlinks=False):
        for entry in dirs + files:
            child = os.path.join(folder, entry)
            info = os.lstat(child)
            if kind(info) == "other":
                raise Refused("archive contains a special file")
            os.chown(child, uid, gid, follow_symlinks=False)
    set_metadata(source, req)


def alternate_present(req):
    return any(ensure(path, {})["kind"] not in ("absent", "blocked")
               for path in req.get("alternates", ()))


def ensure(path, req):
    names = components(path)
    with contextlib.ExitStack() as stack:
        parent = stack.enter_context(closing_fd(os.open("/", DIR)))
        candidates = [parent] if safe_staging_dir(parent) else []
        # /tmp is useful for targets under a non-writable or read-only root.
        try:
            scratch = stack.enter_context(closing_fd(os.open("tmp", DIR, dir_fd=parent)))
            if candidates and safe_staging_dir(scratch):
                candidates.append(scratch)
        except (FileNotFoundError, NotADirectoryError):
            pass
        trusted = bool(candidates)
        for index, name in enumerate(names[:-1]):
            try:
                child = os.open(name, DIR, dir_fd=parent)
            except FileNotFoundError:
                if not req.get("publish"):
                    return {"kind": "absent"}
                if not req.get("parents"):
                    raise Refused("parent directory is missing")
                # Publish a new parent with its final attributes. A competing
                # creator may win, in which case we only open that directory.
                with stage_on(parent, candidates) as staging:
                    source = os.path.join(staging, "entry")
                    make_entry(source, {"kind": "directory", "mode": "0755",
                                        "owner": req.get("owner"), "group": req.get("group")})
                    rename_exclusive(source, parent, name)
                try:
                    child = os.open(name, DIR, dir_fd=parent)
                except (FileNotFoundError, NotADirectoryError):
                    return {"kind": "blocked", "blocked": "/" + "/".join(names[:index + 1])}
            except NotADirectoryError:
                return {"kind": "blocked", "blocked": "/" + "/".join(names[:index + 1])}
            previous = os.fstat(parent)
            parent = stack.enter_context(closing_fd(child))
            # In a sticky directory only its owner or the entry's owner can
            # replace an entry. A user-controlled ancestor ends this chain.
            trusted = trusted and (not (previous.st_mode & 0o022) or
                                   os.fstat(parent).st_uid in (0, os.geteuid()))
            if trusted and safe_staging_dir(parent):
                candidates.append(parent)
            elif not safe_staging_dir(parent):
                trusted = False

        name = names[-1]
        found = observe(parent, name, req)
        if found["kind"] == "absent" and alternate_present(req):
            return {"kind": "alternate"}
        if found["kind"] != "absent" or not req.get("publish"):
            return found
        with stage_on(parent, candidates) as staging:
            source = os.path.join(staging, "entry")
            make_entry(source, req)
            # The source is reachable through our pinned, protected staging fd.
            created = rename_exclusive(source, parent, name)
        found = observe(parent, name, req)
        found["created"] = created
        return found


def confined_link(source, staging, isolated_home):
    target = os.readlink(source)
    if os.path.isabs(target):
        target = os.path.normpath(target)
        for directory in (staging, isolated_home):
            if target.startswith(directory + "/"):
                return os.path.relpath(target[len(directory) + 1:],
                                        os.path.relpath(os.path.dirname(source), staging))
        raise Refused("an installer link points outside its staged home")
    resolved = os.path.normpath(os.path.join(os.path.dirname(source), target))
    if not resolved.startswith(staging + "/"):
        raise Refused("an installer link points outside its staged home")
    return target


def relocate_install_links(staging, isolated_home):
    # Normalize nested absolute links before checking the executable. A
    # version selector can itself be a symlink, as with Codex's current link.
    for folder, dirs, files in os.walk(staging, followlinks=False):
        for name in dirs + files:
            source = os.path.join(folder, name)
            if not os.path.islink(source):
                continue
            target = os.readlink(source)
            if target.startswith((staging + "/", isolated_home + "/")):
                target = confined_link(source, staging, isolated_home)
                os.unlink(source)
                os.symlink(target, source)


def publish_install_tree(staging, isolated_home, home, relative, identity, binary):
    source = os.path.join(staging, relative)
    info = os.lstat(source)
    entry_type = kind(info)
    req = dict(identity, publish=True, kind=entry_type, mode=format(info.st_mode & 0o777, "04o"))
    if entry_type == "symlink":
        req["target"] = confined_link(source, staging, isolated_home)
        req.pop("mode")
    elif entry_type == "file":
        req.update(kind="copy", source=source)
    elif entry_type != "directory":
        raise Refused("the installer produced a special file")
    found = ensure(os.path.join(home, relative), req)
    if found["kind"] == "blocked":
        raise Refused("an installer destination parent is not a real directory")
    if entry_type == "directory" and found["kind"] == "directory":
        for name in sorted(os.listdir(source)):
            child = os.path.join(relative, name)
            if child != binary:
                publish_install_tree(staging, isolated_home, home, child, identity, binary)


def install(req):
    path, home = req["path"], req["home"]
    prefix = home + "/"
    if not path.startswith(prefix):
        raise Refused("the installer executable must be beneath the declared home")
    account = pwd.getpwnam(req["account"])
    if account.pw_dir != home:
        raise Refused("the account home does not match the declaration")
    probe = dict(req, publish=False)
    found = ensure(path, probe)
    if found["kind"] != "absent" or not req.get("publish"):
        return found

    identity = {"owner": str(account.pw_uid), "group": str(account.pw_gid)}
    name = "pulumi-install-" + secrets.token_hex(16)
    # StateDirectory gives a transient, unprivileged user a private writable
    # HOME. It is the only persistent writable path in the service namespace.
    # The account never runs the vendor program and the real home is masked.
    staging = "/var/lib/private/" + name
    isolated_home = "/var/lib/" + name
    try:
        run_private(
            ["systemd-run", "--quiet", "--wait", "--pipe", "--collect", "--unit=" + name,
             "--service-type=exec", "--setenv=HOME=" + isolated_home,
             "--setenv=PATH=" + isolated_home + "/.local/bin:/usr/local/bin:/usr/bin:/bin",
             "-p", "DynamicUser=yes", "-p", "StateDirectory=" + name,
             "-p", "StateDirectoryMode=0700", "-p", "ProtectSystem=strict", "-p", "ProtectHome=tmpfs",
             "-p", "PrivateTmp=yes", "-p", "PrivateDevices=yes", "-p", "NoNewPrivileges=yes",
             "-p", "RestrictNamespaces=yes", "-p", "ProtectKernelTunables=yes",
             "-p", "ProtectKernelModules=yes", "-p", "ProtectControlGroups=yes", "-p", "RuntimeMaxSec=15min",
             "--", "/bin/bash", "-c", 'cd -- "$HOME" && exec /bin/bash -s'],
            input=req["installer"].encode(),
        )
        current = pwd.getpwnam(req["account"])
        if (current.pw_uid, current.pw_gid, current.pw_dir) != (account.pw_uid, account.pw_gid, home):
            raise Refused("the account identity changed while staging the installer")
        binary = path[len(prefix):]
        source = os.path.join(staging, binary)
        relocate_install_links(staging, isolated_home)
        real = os.path.realpath(source)
        if not real.startswith(staging + "/") or not os.path.isfile(real) or not os.access(real, os.X_OK):
            raise Refused("the staged installer did not produce the declared executable")
        if ensure(path, probe)["kind"] == "absent":
            # Publish the executable last. The install's top-level directories
            # carry its companion files, and exclude shell files in HOME.
            roots = {binary.split("/")[0], os.path.relpath(real, staging).split("/")[0]} - {binary}
            for root in sorted(roots):
                publish_install_tree(staging, isolated_home, home, root, identity, binary)
            publish_install_tree(staging, isolated_home, home, binary, identity, binary)
        installed = ensure(path, probe)
        if installed["kind"] == "absent":
            raise Refused("the installer executable is absent after publication")
        return installed
    except subprocess.CalledProcessError:
        raise Refused("isolated installer failed in " + name + ".service; check the systemd journal") from None
    finally:
        if os.path.islink(isolated_home) and os.path.realpath(isolated_home) == staging:
            os.unlink(isolated_home)
        if os.path.isdir(staging):
            shutil.rmtree(staging)


def main(req):
    if req.get("kind") == "installer":
        return install(req)
    if req.get("alternates"):
        # Check before ensure walks or creates the destination's parents.
        found = ensure(req["path"], {})
        if found["kind"] == "absent" and alternate_present(req):
            return {"kind": "alternate"}
    return ensure(req["path"], req)


try:
    response = main(json.load(sys.stdin))
except Refused as exc:
    response = {"error": str(exc)}
except subprocess.CalledProcessError:
    response = {"error": "a staging command failed; check the target host's tools and service logs"}
except (OSError, KeyError, ValueError, AttributeError, tarfile.TarError, zipfile.BadZipFile) as exc:
    # Exception strings can contain arguments, paths from a third-party
    # archive, or content. Only a fixed message and an errno leave staging.
    response = {"error": "filesystem or account operation failed (" +
                         str(getattr(exc, "errno", None) or type(exc).__name__) + ")"}
print(json.dumps(response))
