#!/usr/bin/env python3
# Local S3 mock for Pulumi state measurements (w382).
# Path-style, one bucket, ListObjects v1/v2, CopyObject, multipart.
# Delay (seconds, from w382-delay) is applied once per object write: PutObject and
# CompleteMultipartUpload. CopyObject (the .bak backup copy) and parts are not delayed.
import http.server, socketserver, time, os, urllib.parse, threading, sys, uuid
from xml.sax.saxutils import escape

STORE = {}
PARTS = {}   # uploadId -> {partNumber: bytes}
LOCK = threading.Lock()
DELAY_FILE = '/home/chris/tmp/opencode/w382-delay'
LOG = '/home/chris/tmp/opencode/w382-s3.log'
PORT = int(sys.argv[1]) if len(sys.argv) > 1 else 39998

def delay():
    try:
        return float(open(DELAY_FILE).read().strip() or 0)
    except Exception:
        return 0.0

class H(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'
    def log_message(self, *a): pass
    def rec(self, body_len=0, extra=''):
        with open(LOG, 'a') as f:
            f.write(f"{time.strftime('%H:%M:%S')}.{int(time.time()*1000)%1000:03d} {self.command} {self.path} delay={delay()} len={body_len}{extra}\n")
    def sendx(self, code, body=b'', ctype='application/xml', extra_headers=None):
        self.send_response(code)
        self.send_header('Content-Type', ctype)
        self.send_header('Content-Length', str(len(body)))
        self.send_header('ETag', '"x"')
        if extra_headers:
            for k, v in extra_headers.items(): self.send_header(k, v)
        self.end_headers()
        if self.command != 'HEAD':
            self.wfile.write(body)
    def objkey(self):
        u = urllib.parse.urlparse(self.path)
        p = urllib.parse.unquote(u.path)
        parts = p.lstrip('/').split('/', 1)
        if len(parts) < 2: return None, parts[0] if parts else ''
        return parts[1], parts[0]
    def do_PUT(self):
        n = int(self.headers.get('Content-Length', '0')); body = self.rfile.read(n)
        u = urllib.parse.urlparse(self.path); q = urllib.parse.parse_qs(u.query)
        k, b = self.objkey()
        src = self.headers.get('x-amz-copy-source')
        if src:
            self.rec(n, ' copy')
            sp = urllib.parse.unquote(urllib.parse.urlparse(src).path).lstrip('/')
            sb, sk = sp.split('/', 1)
            with LOCK: data = STORE.get((sb, sk), b'')
            if k is not None and b:
                with LOCK: STORE[(b, k)] = data
            xml = b'<?xml version="1.0"?><CopyObjectResult><ETag>"x"</ETag><LastModified>2026-01-01T00:00:00.000Z</LastModified></CopyObjectResult>'
            self.sendx(200, xml); return
        if 'uploadId' in q and 'partNumber' in q:
            self.rec(n, ' part')
            uid = q['uploadId'][0]; pn = int(q['partNumber'][0])
            with LOCK:
                PARTS.setdefault(uid, {})[pn] = body
            self.sendx(200, extra_headers={'ETag': f'"{pn}"'}); return
        self.rec(n)
        d = delay()
        if d: time.sleep(d)
        if k is None: self.sendx(200); return
        with LOCK: STORE[(b, k)] = body
        self.sendx(200)
    def _list(self, u, q, b):
        prefix = q.get('prefix', [''])[0]
        delim = q.get('delimiter', [''])[0]
        with LOCK:
            keys = sorted(kk for (bb, kk) in STORE if bb == b and kk.startswith(prefix))
            sizes = {kk: len(STORE[(b, kk)]) for kk in keys}
        items = []; common = set()
        for kk in keys:
            rest = kk[len(prefix):]
            if delim and delim in rest:
                common.add(prefix + rest.split(delim, 1)[0] + delim)
            else:
                items.append(kk)
        contents = ''.join(
            f'<Contents><Key>{escape(kk)}</Key><LastModified>2026-01-01T00:00:00.000Z</LastModified>'
            f'<ETag>"x"</ETag><Size>{sizes[kk]}</Size><StorageClass>STANDARD</StorageClass></Contents>'
            for kk in items)
        cps = ''.join(f'<CommonPrefixes><Prefix>{escape(p)}</Prefix></CommonPrefixes>' for p in sorted(common))
        v2 = q.get('list-type', [''])[0] == '2'
        xml = ('<?xml version="1.0" encoding="UTF-8"?>'
               '<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">'
               f'<Name>{escape(b)}</Name><Prefix>{escape(prefix)}</Prefix>'
               + (f'<Delimiter>{escape(delim)}</Delimiter>' if delim else '')
               + (f'<KeyCount>{len(items)}</KeyCount>' if v2 else '')
               + '<MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>'
               + contents + cps + '</ListBucketResult>').encode()
        self.sendx(200, xml)
    def do_GET(self):
        self.rec()
        u = urllib.parse.urlparse(self.path); q = urllib.parse.parse_qs(u.query)
        k, b = self.objkey()
        if 'location' in q:
            self.sendx(200, b'<?xml version="1.0"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">garage</LocationConstraint>'); return
        if k is None and ('list-type' in q or 'prefix' in q or 'delimiter' in q):
            self._list(u, q, b); return
        if k is None and not STORE:
            self._list(u, q, b); return
        if k is None:
            self._list(u, q, b); return
        with LOCK: obj = STORE.get((b, k))
        if obj is None:
            self.sendx(404, b'<?xml version="1.0"?><Error><Code>NoSuchKey</Code><Message>no</Message></Error>'); return
        self.sendx(200, obj, 'application/octet-stream')
    def do_HEAD(self):
        self.rec()
        k, b = self.objkey()
        if k is None:
            self.send_response(200); self.send_header('Content-Length', '0'); self.end_headers(); return
        with LOCK: obj = STORE.get((b, k))
        if obj is None:
            self.send_response(404); self.send_header('Content-Length', '0'); self.end_headers(); return
        self.send_response(200); self.send_header('Content-Length', str(len(obj))); self.send_header('ETag', '"x"'); self.end_headers()
    def do_DELETE(self):
        self.rec()
        u = urllib.parse.urlparse(self.path); q = urllib.parse.parse_qs(u.query)
        k, b = self.objkey()
        if 'uploadId' in q:
            with LOCK: PARTS.pop(q['uploadId'][0], None)
            self.sendx(204); return
        d = delay()
        if d: time.sleep(d)
        if k:
            with LOCK: STORE.pop((b, k), None)
        self.sendx(204)
    def do_POST(self):
        n = int(self.headers.get('Content-Length', '0')); body = self.rfile.read(n)
        u = urllib.parse.urlparse(self.path); q = urllib.parse.parse_qs(u.query)
        k, b = self.objkey()
        if 'uploads' in q:
            self.rec(n, ' initiate')
            uid = uuid.uuid4().hex
            with LOCK: PARTS[uid] = {}
            xml = ('<?xml version="1.0"?><InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">'
                   f'<Bucket>{escape(b)}</Bucket><Key>{escape(k or "")}</Key><UploadId>{uid}</UploadId>'
                   '</InitiateMultipartUploadResult>').encode()
            self.sendx(200, xml); return
        if 'uploadId' in q:
            uid = q['uploadId'][0]
            self.rec(n, ' complete')
            d = delay()
            if d: time.sleep(d)
            with LOCK:
                parts = PARTS.pop(uid, {})
                data = b''.join(parts[pn] for pn in sorted(parts))
                if k is not None and b:
                    STORE[(b, k)] = data
            xml = ('<?xml version="1.0"?><CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">'
                   f'<Location>http://127.0.0.1:{PORT}/{escape(b)}/{escape(k or "")}</Location>'
                   f'<Bucket>{escape(b)}</Bucket><Key>{escape(k or "")}</Key><ETag>"x"</ETag>'
                   '</CompleteMultipartUploadResult>').encode()
            self.sendx(200, xml); return
        self.rec(n)
        d = delay()
        if d: time.sleep(d)
        self.sendx(200, b'<?xml version="1.0"?><InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>1</UploadId></InitiateMultipartUploadResult>')

class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True

S(('127.0.0.1', PORT), H).serve_forever()
