"""Serve an empty node list over mTLS on loopback.

Run node_control.py CERT_DIR PORT with a new certificate directory. Before
starting the test gateway, run seed_dashboard.py TEST_DB --node-control-port PORT.
Point NODE_POOL_CA_CERT, NODE_POOL_CLIENT_CERT and NODE_POOL_CLIENT_KEY at
ca.pem, client.pem and client.key in CERT_DIR. Certificates expire in one day.
"""
import argparse
import ssl
import subprocess
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


class NodesHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/api/v1/nodes":
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b'{"nodes":[]}')


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("port", type=int)
    parser.add_argument("--openssl", default="openssl")
    args = parser.parse_args()
    args.directory.mkdir(mode=0o700)

    def openssl(*cmd):
        subprocess.run([args.openssl, *cmd], cwd=args.directory, check=True)

    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-subj", "/CN=e2e-ca", "-keyout", "ca.key", "-out", "ca.pem",
            "-addext", "basicConstraints=critical,CA:TRUE",
            "-addext", "keyUsage=critical,keyCertSign,cRLSign")
    for role, usage in [("server", "serverAuth"), ("client", "clientAuth")]:
        openssl("req", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=e2e-" + role,
                "-keyout", role + ".key", "-out", role + ".csr")
        extensions = args.directory / (role + ".ext")
        extensions.write_text("extendedKeyUsage=" + usage + "\nsubjectAltName=IP:127.0.0.1\n")
        openssl("x509", "-req", "-in", role + ".csr", "-CA", "ca.pem", "-CAkey", "ca.key",
                "-CAcreateserial", "-days", "1", "-extfile", extensions.name, "-out", role + ".pem")

    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(args.directory / "server.pem", args.directory / "server.key")
    tls.load_verify_locations(args.directory / "ca.pem")
    tls.verify_mode = ssl.CERT_REQUIRED
    with ThreadingHTTPServer(("127.0.0.1", args.port), NodesHandler) as server:
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        server.serve_forever()
