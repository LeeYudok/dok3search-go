#!/usr/bin/env python3
"""A minimal HTTP server around the tantivy Python package, for scripts/go/scorecard only.

    tantivy_server.py PORT DATA_DIR

Needs `tantivy` (0.27.0 was measured) on PYTHONPATH.
"""
import json, os, sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import tantivy

port, data = int(sys.argv[1]), sys.argv[2]
os.makedirs(data, exist_ok=True)
schema = tantivy.SchemaBuilder().add_text_field("path", stored=True, tokenizer_name="raw").add_text_field("title", stored=True, tokenizer_name="raw").add_text_field("body", stored=True).build()
index = tantivy.Index(schema, path=data)
writer = index.writer(heap_size=1_000_000_000, num_threads=4)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def reply(self, value):
        raw = json.dumps(value).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        self.reply({"ok": True})

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])) or b"{}")
        if self.path == "/search":
            query, _ = index.parse_query_lenient(req["q"], ["body"])
            s = index.searcher()
            r = s.search(query, limit=10)
            self.reply({"total": r.count, "paths": [s.doc(a)["path"][0] for _, a in r.hits]})
            return
        for d in req["docs"]:
            if req.get("replace"):
                writer.delete_documents_by_term("path", d["path"])
            writer.add_document(tantivy.Document(path=d["path"], title=d["title"], body=d["body"]))
        if req["commit"]:
            writer.commit()
            index.reload()
        self.reply({"ok": True})


class Server(ThreadingHTTPServer):
    def handle_error(self, request, client_address):
        raise


Server(("127.0.0.1", port), Handler).serve_forever()
