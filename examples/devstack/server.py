from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from socket import create_connection


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        with create_connection(("db", 6379), timeout=2) as connection:
            connection.sendall(b"*1\r\n$4\r\nPING\r\n")
            reply = connection.makefile("rb").readline()
        if reply != b"+PONG\r\n":
            self.send_error(503)
            return
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"PONG\n")


ThreadingHTTPServer(("0.0.0.0", 8080), Handler).serve_forever()

