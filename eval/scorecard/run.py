#!/usr/bin/env python3
"""Measure one search engine for the scorecard (see README.md).

    run.py ENGINE --src DOCS --work DIR --bin PATH [--java-home DIR] --out FILE

ENGINE is dok3, elasticsearch, solr, meilisearch or tantivy (--bin is then a
Python that can import tantivy). DIR is a new directory for engine data; only the measured engine runs. Standard library only.
"""
import argparse, http.client, json, os, re, shutil, signal, subprocess, sys, threading, time, urllib.parse

PORT = 31850
CORES, MAX_RSS = 4, 8e9
HERE = os.path.dirname(os.path.abspath(__file__))
QUERIES = [l.rstrip("\n").split("\t") for l in open(os.path.join(HERE, "questions.tsv"), encoding="utf-8") if not l.startswith("#")]


def documents(src):
    for root, dirs, files in os.walk(src):
        dirs.sort()
        for name in sorted(files):
            if name.endswith(".md"):
                path = os.path.join(root, name)
                yield os.path.relpath(path, src).replace(os.sep, "/"), open(path, encoding="utf-8", errors="replace").read()


def fields(i, path, text):
    heads = re.findall(r"^#{1,6} +(.+?)\s*#*$", text, re.M)
    return {"id": str(i), "path": path, "title": heads[0] if heads else path, "headings": "\n".join(heads[1:]), "body": text}


def batches(src, limit=8 << 20):
    out, size = [], 0
    for i, (path, text) in enumerate(documents(src)):
        out.append(fields(i, path, text))
        size += len(text.encode())
        if size > limit:
            yield out
            out, size = [], 0
    if out:
        yield out


class Engine:
    def __init__(self, a):
        self.a, self.proc, self.peak, self.error = a, None, 0, None

    def request(self, method, path, body=None, kind="application/json", conn=None):
        c = conn or http.client.HTTPConnection("127.0.0.1", PORT, timeout=600)
        data = body if isinstance(body, (bytes, type(None))) else json.dumps(body).encode()
        c.request(method, path, data, {"Content-Type": kind, "Origin": f"http://127.0.0.1:{PORT}"})
        r = c.getresponse()
        raw = r.read()
        if r.status >= 300:
            raise RuntimeError(f"{method} {path[:80]}: HTTP {r.status} {raw[:400]!r}")
        return json.loads(raw) if raw[:1] in (b"{", b"[") else raw

    def start(self, cmd, env, ready, limit=1800):
        log = open(os.path.join(self.a.work, "engine.log"), "a")
        self.proc = subprocess.Popen(["nice", "-n", "10", *cmd], env={**os.environ, **env}, stdout=log, stderr=log, cwd=self.a.work, start_new_session=True)
        threading.Thread(target=self.watch, daemon=True).start()
        t = time.time()
        while time.time() - t < limit:
            if self.proc.poll() is not None:
                raise RuntimeError("engine exited: " + (self.error or open(log.name, errors="replace").read()[-1500:]))
            try:
                self.request("GET", ready)
                return time.time() - t
            except (OSError, RuntimeError, http.client.HTTPException):
                time.sleep(0.2)
        raise RuntimeError("engine did not start")

    def rss(self):
        rows = subprocess.run(["ps", "-axo", "pgid=,rss="], capture_output=True, text=True).stdout.split("\n")
        return sum(int(r.split()[1]) * 1024 for r in rows if r and r.split()[0] == str(self.proc.pid))

    def watch(self):
        while self.proc.poll() is None:
            self.peak = max(self.peak, self.rss())
            if self.peak > MAX_RSS:
                self.error = "stopped at the memory limit"
                os.killpg(self.proc.pid, signal.SIGKILL)
            time.sleep(0.3)

    def stop(self):
        if self.proc and self.proc.poll() is None:
            os.killpg(self.proc.pid, signal.SIGTERM)
            try:
                self.proc.wait(60)
            except subprocess.TimeoutExpired:
                os.killpg(self.proc.pid, signal.SIGKILL)


class Dok3(Engine):
    def index(self):
        self.src = self.a.src
        self.start([self.a.bin], {"DOK3_BIND": "127.0.0.1", "DOK3_PORT": str(PORT), "DOK3_SOURCE_DIR": self.src, "DOK3_DATA_DIR": os.path.join(self.a.work, "data"), "DOK3_ENABLE_ADMIN": "true", "GOMAXPROCS": str(CORES)}, "/health")

    def search(self, q, conn=None):
        r = self.request("POST", "/api/v1/search", {"query": q, "limit": 10}, conn=conn)
        return r["total_hits"], [h["sample_path"] for h in r["hits"]]

    def update(self, path, text):
        full = os.path.join(self.src, path)
        with open(full, "w", encoding="utf-8") as f:
            f.write(text)
        self.request("POST", "/api/v1/index/jobs", {"mode": "incremental"})

    def data(self):
        return os.path.join(self.a.work, "data")


class Elasticsearch(Engine):
    def index(self):
        d = self.a.work
        self.start([self.a.bin, f"-Ehttp.port={PORT}", "-Ehttp.host=127.0.0.1", "-Etransport.host=127.0.0.1", "-Ediscovery.type=single-node", "-Expack.security.enabled=false", "-Expack.ml.enabled=false", "-Eingest.geoip.downloader.enabled=false", f"-Enode.processors={CORES}", f"-Epath.data={d}/data", f"-Epath.logs={d}/logs", "-Ecluster.routing.allocation.disk.threshold_enabled=false"],
                   {"ES_JAVA_OPTS": f"-Xms2g -Xmx2g -XX:ActiveProcessorCount={CORES}"}, "/_cluster/health?wait_for_status=yellow")
        self.ready()
        self.request("PUT", "/docs", {"settings": {"number_of_shards": 1, "number_of_replicas": 0}, "mappings": {"properties": {
            "path": {"type": "keyword"}, "title": {"type": "text", "index": False}, "headings": {"type": "text", "index": False},
            "body": {"type": "text", "analyzer": "standard", "fields": {"ko": {"type": "text", "analyzer": "nori"}}}}}})
        for b in batches(self.a.src):
            lines = b"".join(json.dumps({"index": {"_id": d["id"]}}).encode() + b"\n" + json.dumps({k: d[k] for k in d if k != "id"}).encode() + b"\n" for d in b)
            if self.request("POST", "/docs/_bulk", lines, "application/x-ndjson")["errors"]:
                raise RuntimeError("bulk errors")
        self.request("POST", "/docs/_refresh")

    def search(self, q, conn=None):
        kind = "phrase" if q.startswith('"') else "best_fields"
        r = self.request("POST", "/docs/_search", {"size": 10, "track_total_hits": True, "_source": ["path"], "query": {"multi_match": {"query": q.strip('"'), "type": kind, "fields": ["body", "body.ko"]}}}, conn=conn)
        return r["hits"]["total"]["value"], [h["_source"]["path"] for h in r["hits"]["hits"]]

    def update(self, path, text):
        d = fields("probe", path, text)
        self.request("PUT", "/docs/_doc/probe?refresh=true", {k: d[k] for k in d if k != "id"})

    def data(self):
        self.request("POST", "/docs/_flush")
        return os.path.join(self.a.work, "data")


class Solr(Engine):
    def index(self):
        home = os.path.join(self.a.work, "data")
        root = os.path.dirname(os.path.dirname(self.a.bin))
        shutil.copytree(os.path.join(root, "server", "solr"), home)
        self.start([self.a.bin, "start", "-f", "--user-managed", "-p", str(PORT), "--solr-home", home, "-m", "2g"],
                   {"JAVA_HOME": self.a.java_home, "SOLR_JAVA_HOME": self.a.java_home, "SOLR_OPTS": f"-XX:ActiveProcessorCount={CORES}", "SOLR_LOGS_DIR": os.path.join(self.a.work, "logs"), "SOLR_PID_DIR": self.a.work}, "/solr/admin/info/system")
        self.ready()
        conf = os.path.join(home, "docs", "conf")
        shutil.copytree(os.path.join(root, "server", "solr", "configsets", "_default", "conf"), conf)
        conf_file = os.path.join(conf, "solrconfig.xml")  # no answers from a cache: the questions repeat
        xml = open(conf_file, encoding="utf-8").read()
        xml, n = re.subn(r"<(queryResultCache|filterCache)\b[^>]*?/>", "", xml)
        if n != 2:
            raise RuntimeError("solrconfig.xml: caches not found")
        open(conf_file, "w", encoding="utf-8").write(xml)
        self.request("GET", "/solr/admin/cores?action=CREATE&name=docs&instanceDir=docs")
        self.request("POST", "/solr/docs/config", {"set-user-property": {"update.autoCreateFields": "false"}})
        def ana(tok, *filters):
            return {"tokenizer": {"name": tok}, "filters": [{"name": f} for f in filters]}
        add = [{"name": "t_std", "class": "solr.TextField", "positionIncrementGap": "100", "analyzer": ana("standard", "lowercase")},
               {"name": "t_ko", "class": "solr.TextField", "positionIncrementGap": "100", "analyzer": ana("korean", "koreanPartOfSpeechStop", "koreanReadingForm", "lowercase")}]
        self.request("POST", "/solr/docs/schema", {"add-field-type": add, "add-field": [{"name": n, "type": "string", "indexed": n == "path", "docValues": False} for n in ("path", "title", "headings")] + [{"name": "body", "type": "t_std"}, {"name": "body_ko", "type": "t_ko", "stored": False}], "add-copy-field": [{"source": "body", "dest": "body_ko"}]})
        for b in batches(self.a.src):
            self.request("POST", "/solr/docs/update", b)
        self.request("POST", "/solr/docs/update?commit=true", [])

    def search(self, q, conn=None):
        p = {"q": re.sub(r'([+\-!(){}\[\]^~*?:\\/&|])', r"\\\1", q), "defType": "edismax", "qf": "body body_ko", "fl": "path", "rows": 10, "q.op": "OR", "lowercaseOperators": "false"}
        r = self.request("GET", "/solr/docs/select?" + urllib.parse.urlencode(p), conn=conn)["response"]
        return r["numFound"], [d["path"] for d in r["docs"]]

    def update(self, path, text):
        self.request("POST", "/solr/docs/update?commit=true", [fields("probe", path, text)])

    def data(self):
        return os.path.join(self.a.work, "data", "docs")


class Meilisearch(Engine):
    def wait(self, task):
        while True:
            t = self.request("GET", f"/tasks/{task['taskUid']}")
            if t["status"] in ("succeeded", "failed", "canceled"):
                if t["status"] != "succeeded":
                    raise RuntimeError(str(t["error"]))
                return
            time.sleep(0.05)

    def index(self):
        self.start([self.a.bin, "--http-addr", f"127.0.0.1:{PORT}", "--db-path", os.path.join(self.a.work, "data"), "--no-analytics", "--max-indexing-memory", "4GiB", "--max-indexing-threads", str(CORES), "--env", "development"], {}, "/health")
        self.ready()
        self.wait(self.request("POST", "/indexes", {"uid": "docs", "primaryKey": "id"}))
        self.wait(self.request("PATCH", "/indexes/docs/settings", {"searchableAttributes": ["title", "headings", "path", "body"], "pagination": {"maxTotalHits": 100000}}))
        tasks = [self.request("POST", "/indexes/docs/documents", b) for b in batches(self.a.src)]
        for t in tasks:
            self.wait(t)

    def search(self, q, conn=None):
        r = self.request("POST", "/indexes/docs/search", {"q": q, "page": 1, "hitsPerPage": 10, "attributesToRetrieve": ["path"]}, conn=conn)
        return r["totalHits"], [h["path"] for h in r["hits"]]

    def update(self, path, text):
        self.wait(self.request("POST", "/indexes/docs/documents", [fields("probe", path, text)]))

    def data(self):
        return os.path.join(self.a.work, "data")


class Tantivy(Engine):
    def index(self):
        self.start([self.a.bin, os.path.join(HERE, "tantivy_server.py"), str(PORT), os.path.join(self.a.work, "data")], {}, "/")
        self.ready()
        for b in batches(self.a.src):
            self.request("POST", "/add", {"docs": b, "commit": False})
        self.request("POST", "/add", {"docs": [], "commit": True})

    def search(self, q, conn=None):
        r = self.request("POST", "/search", {"q": q}, conn=conn)
        return r["total"], r["paths"]

    def update(self, path, text):
        self.request("POST", "/add", {"docs": [fields("probe", path, text)], "replace": True, "commit": True})

    def data(self):
        return os.path.join(self.a.work, "data")


def p95(v):
    v = sorted(v)
    return round(v[max((len(v) * 95 + 99) // 100 - 1, 0)], 2)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("engine", choices=["dok3", "elasticsearch", "solr", "meilisearch", "tantivy"])
    for name in ("--src", "--work", "--bin", "--out"):
        ap.add_argument(name, required=True)
    ap.add_argument("--java-home", default="")
    a = ap.parse_args()
    a.src, a.work, a.bin = (os.path.abspath(p) for p in (a.src, a.work, a.bin))
    os.makedirs(a.work)
    e = {"dok3": Dok3, "elasticsearch": Elasticsearch, "solr": Solr, "meilisearch": Meilisearch, "tantivy": Tantivy}[a.engine](a)
    t0 = [time.time()]
    e.ready = lambda: t0.__setitem__(0, time.time())  # a server that starts empty: time only the indexing
    # Engines disagree on what a phrase is: "peer dependencies" may or may not
    # match "peer-dependencies" or "peer dependencies'". strict holds the files
    # every reading accepts, loose those at least one reading accepts.
    phrases = {}
    for q in QUERIES:
        if q[1] == "phrase":
            words = [re.escape(w) for w in re.findall(r"\w+", q[2].lower())]
            phrases[q[2]] = (re.compile(r"\b" + r"\s+".join(words) + r"\b"), re.compile(r"[\W_]+".join(words)))
    strict, loose = ({q: set() for q in phrases} for _ in range(2))
    count = 0
    for path, text in documents(a.src):
        count += 1
        text = text.lower()
        for q, (narrow, wide) in phrases.items():
            if wide.search(text):
                loose[q].add(path)
                if narrow.search(text):
                    strict[q].add(path)
    probe = "scorecard-probe.md"
    try:
        t0[0] = time.time()
        e.index()
        res = {"engine": a.engine, "documents": count, "index_s": round(time.time() - t0[0], 1), "index_peak_gb": round(e.peak / 1e9, 2)}
        size = sum(os.path.getsize(os.path.join(r, f)) for r, _, fs in os.walk(e.data()) for f in fs if os.path.exists(os.path.join(r, f)))
        res["disk_gb"] = round(size / 1e9, 2)
        rows, times = [], {"keyword": [], "phrase": []}
        conn = http.client.HTTPConnection("127.0.0.1", PORT, timeout=600)
        for rnd in range(4):
            for split, kind, q, gold in QUERIES:
                t = time.time()
                total, top = e.search(q, conn)
                ms = (time.time() - t) * 1000
                if rnd:
                    times["phrase" if kind == "phrase" else "keyword"].append(ms)
                    continue
                if kind == "phrase":
                    lo, hi = len(strict[q]), len(loose[q])
                    hit = bool(top) and all(p in loose[q] for p in top) and min(lo - 1, lo * 0.95) <= total <= max(hi + 1, hi * 1.05)
                    rows.append({"split": split, "kind": kind, "query": q, "hit": hit, "total": total, "strict": lo, "loose": hi, "top": top})
                else:
                    rank = next((n + 1 for n, p in enumerate(top) if p in gold.split("|")), 0)
                    rows.append({"split": split, "kind": kind, "query": q, "hit": 0 < rank <= 3, "rank": rank, "top": top})
        res.update(keyword_p95_ms=p95(times["keyword"]), phrase_p95_ms=p95(times["phrase"]), questions=rows)
        ups = []
        for n in range(3):
            word = f"probeword{n}x{int(time.time())}"
            t = time.time()
            e.update(probe, f"# Probe\n\n{word}\n")
            while not any(p == probe for p in e.search(word)[1]):
                if time.time() - t > 300:
                    raise RuntimeError("update never became visible")
                time.sleep(0.05)
            ups.append(time.time() - t)
        res["update_s"] = round(sorted(ups)[1], 2)
        res["peak_gb"] = round(e.peak / 1e9, 2)
    finally:
        e.stop()
        if a.engine == "dok3" and os.path.exists(os.path.join(a.src, probe)):
            os.remove(os.path.join(a.src, probe))
    with open(a.out, "w", encoding="utf-8") as f:
        json.dump(res, f, ensure_ascii=False, indent=1)
        f.write("\n")
    tally = {s: {k: sum(r["hit"] for r in rows if r["split"] == s and r["kind"] == k) for k in ("identifier", "error", "natural", "korean", "phrase")} for s in ("dev", "test")}
    print(json.dumps({k: v for k, v in res.items() if k != "questions"} | tally))


if __name__ == "__main__":
    main()
