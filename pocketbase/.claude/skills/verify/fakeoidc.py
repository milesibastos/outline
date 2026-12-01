import json, sys, urllib.parse, os
from http.server import BaseHTTPRequestHandler, HTTPServer
WHO = sys.argv[2]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): sys.stderr.write("[oidc] %s %s\n" % (self.command, self.path))
    def send(self, code, body=b"", headers=None):
        self.send_response(code)
        for k, v in (headers or {}).items(): self.send_header(k, v)
        self.end_headers(); self.wfile.write(body)
    def do_GET(self):
        u = urllib.parse.urlparse(self.path); q = urllib.parse.parse_qs(u.query)
        if u.path == "/authorize":
            loc = q["redirect_uri"][0] + "?" + urllib.parse.urlencode({"code": "c-" + os.urandom(4).hex(), "state": q["state"][0]})
            return self.send(302, headers={"Location": loc})
        if u.path == "/userinfo":
            return self.send(200, open(WHO, "rb").read(), {"Content-Type": "application/json"})
        self.send(404)
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0)); self.rfile.read(n)
        if self.path == "/token":
            return self.send(200, json.dumps({"access_token": "at-" + os.urandom(4).hex(), "token_type": "Bearer", "expires_in": 3600}).encode(), {"Content-Type": "application/json"})
        self.send(404)
HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
