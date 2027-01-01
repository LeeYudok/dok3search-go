//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	port   = 31850
	cores  = 4
	maxRSS = int64(8e9)
)

type options struct {
	engine, src, work, bin, javaHome, evalDir string
}

// engine is one search engine under measurement.
type engine interface {
	index() error
	search(query string) (total int, top []string, err error)
	update(path, text string) error // may return before the change is visible
	data() (string, error)          // the directory whose size counts
}

// object is a JSON object of a request.
type object map[string]any

// host runs the engine's process and talks to it.
type host struct {
	options
	began time.Time // start of indexing
	cmd   *exec.Cmd
	done  chan struct{}
	over  atomic.Bool // killed at the memory limit
	peak  atomic.Int64
}

func newEngine(h *host) (engine, error) {
	switch h.engine {
	case "dok3":
		return dok3{h}, nil
	case "elasticsearch":
		return elasticsearch{h}, nil
	case "solr":
		return solr{h}, nil
	case "meilisearch":
		return meilisearch{h}, nil
	case "tantivy":
		return tantivy{h}, nil
	}
	return nil, fmt.Errorf("unknown engine %q", h.engine)
}

var client = &http.Client{Timeout: 10 * time.Minute}

// asciiJSON escapes everything but ASCII. Python, which serves tantivy, needs up
// to four bytes for each character of a text that is not plain ASCII, and that
// would count as the memory of the engine.
func asciiJSON(raw []byte) []byte {
	out := make([]byte, 0, len(raw)+len(raw)/8)
	for _, r := range string(raw) {
		if r < utf8.RuneSelf {
			out = append(out, byte(r))
			continue
		}
		for _, u := range utf16.AppendRune(nil, r) {
			out = fmt.Appendf(out, `\u%04x`, u)
		}
	}
	return out
}

// send makes a request and decodes the JSON answer into out unless it is nil.
func (h *host) send(method, path, contentType string, body []byte, out any) error {
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), bytes.NewReader(asciiJSON(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Origin", fmt.Sprintf("http://127.0.0.1:%d", port))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %.80s: HTTP %d %.400s", method, path, resp.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (h *host) call(method, path string, body, out any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	return h.send(method, path, "application/json", raw, out)
}

// start runs the engine in its own process group and waits until it answers.
func (h *host) start(env []string, ready string, args ...string) error {
	logPath := filepath.Join(h.work, "engine.log")
	log, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer log.Close()
	h.cmd = exec.Command("nice", append([]string{"-n", "10", h.bin}, args...)...)
	h.cmd.Env = append(os.Environ(), env...)
	h.cmd.Dir, h.cmd.Stdout, h.cmd.Stderr = h.work, log, log
	h.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := h.cmd.Start(); err != nil {
		return err
	}
	h.done = make(chan struct{})
	go func() {
		_ = h.cmd.Wait()
		close(h.done)
	}()
	go h.watch()
	for began := time.Now(); time.Since(began) < 30*time.Minute; {
		if h.call("GET", ready, nil, nil) == nil {
			return nil
		}
		select {
		case <-h.done:
			if h.over.Load() {
				return fmt.Errorf("the engine was stopped at the memory limit")
			}
			raw, _ := os.ReadFile(logPath)
			return fmt.Errorf("the engine exited: %s", raw[max(0, len(raw)-1500):])
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("the engine did not start")
}

// watch records the memory of the process group and enforces the limit.
func (h *host) watch() {
	group := strconv.Itoa(h.cmd.Process.Pid)
	for {
		out, _ := exec.Command("ps", "-axo", "pgid=,rss=").Output()
		var rss int64
		for line := range strings.Lines(string(out)) {
			if f := strings.Fields(line); len(f) == 2 && f[0] == group {
				kb, _ := strconv.ParseInt(f[1], 10, 64)
				rss += kb * 1024
			}
		}
		h.peak.Store(max(h.peak.Load(), rss))
		if rss > maxRSS {
			h.over.Store(true)
			h.signal(syscall.SIGKILL)
		}
		select {
		case <-h.done:
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (h *host) signal(s syscall.Signal) { _ = syscall.Kill(-h.cmd.Process.Pid, s) }

func (h *host) stop() {
	if h.done == nil {
		return
	}
	h.signal(syscall.SIGTERM)
	select {
	case <-h.done:
	case <-time.After(time.Minute):
		h.signal(syscall.SIGKILL)
		<-h.done
	}
}

// record is a document as the engines other than dok3 receive it.
type record struct {
	ID       string `json:"id,omitempty"`
	Path     string `json:"path"`
	Title    string `json:"title"`
	Headings string `json:"headings"`
	Body     string `json:"body"`
}

var headingRE = regexp.MustCompile(`(?m)^#{1,6} +(.+?)\s*#*$`)

func newRecord(id, path, text string) record {
	r := record{ID: id, Path: path, Title: path, Body: text}
	var rest []string
	for i, m := range headingRE.FindAllStringSubmatch(text, -1) {
		if i == 0 {
			r.Title = m[1]
		} else {
			rest = append(rest, m[1])
		}
	}
	r.Headings = strings.Join(rest, "\n")
	return r
}

// eachBatch sends the documents in batches of about 8 MiB.
func (h *host) eachBatch(fn func([]record) error) error {
	var batch []record
	size, n := 0, 0
	err := eachDocument(h.src, func(path, text string) error {
		batch = append(batch, newRecord(strconv.Itoa(n), path, text))
		n++
		if size += len(text); size <= 8<<20 {
			return nil
		}
		full := batch
		batch, size = nil, 0
		return fn(full)
	})
	if err != nil || len(batch) == 0 {
		return err
	}
	return fn(batch)
}

type dok3 struct{ *host }

func (e dok3) index() error {
	return e.start([]string{"DOK3_BIND=127.0.0.1", fmt.Sprintf("DOK3_PORT=%d", port), "DOK3_SOURCE_DIR=" + e.src,
		"DOK3_DATA_DIR=" + filepath.Join(e.work, "data"), "DOK3_ENABLE_ADMIN=true", fmt.Sprintf("GOMAXPROCS=%d", cores)}, "/health")
}

func (e dok3) search(q string) (int, []string, error) {
	var r struct {
		Total int `json:"total_hits"`
		Hits  []struct {
			Path string `json:"sample_path"`
		} `json:"hits"`
	}
	err := e.call("POST", "/api/v1/search", object{"query": q, "limit": 10}, &r)
	top := []string{}
	for _, h := range r.Hits {
		top = append(top, h.Path)
	}
	return r.Total, top, err
}

func (e dok3) update(path, text string) error {
	if err := os.WriteFile(filepath.Join(e.src, path), []byte(text), 0o644); err != nil {
		return err
	}
	return e.call("POST", "/api/v1/index/jobs", object{"mode": "incremental"}, nil)
}

func (e dok3) data() (string, error) { return filepath.Join(e.work, "data"), nil }

type elasticsearch struct{ *host }

func (e elasticsearch) index() error {
	if err := e.start([]string{fmt.Sprintf("ES_JAVA_OPTS=-Xms2g -Xmx2g -XX:ActiveProcessorCount=%d", cores)}, "/_cluster/health?wait_for_status=yellow",
		fmt.Sprintf("-Ehttp.port=%d", port), "-Ehttp.host=127.0.0.1", "-Etransport.host=127.0.0.1", "-Ediscovery.type=single-node",
		"-Expack.security.enabled=false", "-Expack.ml.enabled=false", "-Eingest.geoip.downloader.enabled=false", fmt.Sprintf("-Enode.processors=%d", cores),
		"-Epath.data="+filepath.Join(e.work, "data"), "-Epath.logs="+filepath.Join(e.work, "logs"), "-Ecluster.routing.allocation.disk.threshold_enabled=false"); err != nil {
		return err
	}
	e.began = time.Now() // the server starts empty: time only the indexing
	stored := object{"type": "text", "index": false}
	if err := e.call("PUT", "/docs", object{
		"settings": object{"number_of_shards": 1, "number_of_replicas": 0},
		"mappings": object{"properties": object{
			"path": object{"type": "keyword"}, "title": stored, "headings": stored,
			"body": object{"type": "text", "analyzer": "standard", "fields": object{"ko": object{"type": "text", "analyzer": "nori"}}},
		}},
	}, nil); err != nil {
		return err
	}
	if err := e.eachBatch(func(batch []record) error {
		var lines bytes.Buffer
		enc := json.NewEncoder(&lines)
		for _, r := range batch {
			id := r.ID
			r.ID = ""
			if err := enc.Encode(object{"index": object{"_id": id}}); err != nil {
				return err
			}
			if err := enc.Encode(r); err != nil {
				return err
			}
		}
		var r struct {
			Errors bool `json:"errors"`
		}
		if err := e.send("POST", "/docs/_bulk", "application/x-ndjson", lines.Bytes(), &r); err != nil {
			return err
		}
		if r.Errors {
			return fmt.Errorf("bulk request reported errors")
		}
		return nil
	}); err != nil {
		return err
	}
	return e.call("POST", "/docs/_refresh", nil, nil)
}

func (e elasticsearch) search(q string) (int, []string, error) {
	kind := "best_fields"
	if strings.HasPrefix(q, `"`) {
		kind = "phrase"
	}
	var r struct {
		Hits struct {
			Total struct {
				Value int `json:"value"`
			} `json:"total"`
			Hits []struct {
				Source record `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	err := e.call("POST", "/docs/_search", object{"size": 10, "track_total_hits": true, "_source": []string{"path"},
		"query": object{"multi_match": object{"query": strings.Trim(q, `"`), "type": kind, "fields": []string{"body", "body.ko"}}}}, &r)
	top := []string{}
	for _, h := range r.Hits.Hits {
		top = append(top, h.Source.Path)
	}
	return r.Hits.Total.Value, top, err
}

func (e elasticsearch) update(path, text string) error {
	return e.call("PUT", "/docs/_doc/probe?refresh=true", newRecord("", path, text), nil)
}

func (e elasticsearch) data() (string, error) {
	return filepath.Join(e.work, "data"), e.call("POST", "/docs/_flush", nil, nil)
}

type solr struct{ *host }

var solrCacheRE = regexp.MustCompile(`<(queryResultCache|filterCache)\b[^>]*?/>`)

func (e solr) index() error {
	home := filepath.Join(e.work, "data")
	sets := filepath.Join(filepath.Dir(filepath.Dir(e.bin)), "server", "solr")
	if err := os.CopyFS(home, os.DirFS(sets)); err != nil {
		return err
	}
	if err := e.start([]string{"JAVA_HOME=" + e.javaHome, "SOLR_JAVA_HOME=" + e.javaHome, fmt.Sprintf("SOLR_OPTS=-XX:ActiveProcessorCount=%d", cores),
		"SOLR_LOGS_DIR=" + filepath.Join(e.work, "logs"), "SOLR_PID_DIR=" + e.work}, "/solr/admin/info/system",
		"start", "-f", "--user-managed", "-p", strconv.Itoa(port), "--solr-home", home, "-m", "2g"); err != nil {
		return err
	}
	e.began = time.Now()
	conf := filepath.Join(home, "docs", "conf")
	if err := os.CopyFS(conf, os.DirFS(filepath.Join(sets, "configsets", "_default", "conf"))); err != nil {
		return err
	}
	// No answers from a cache: the questions repeat.
	file := filepath.Join(conf, "solrconfig.xml")
	xml, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if n := len(solrCacheRE.FindAll(xml, -1)); n != 2 {
		return fmt.Errorf("solrconfig.xml: %d caches found, want 2", n)
	}
	if err := os.WriteFile(file, solrCacheRE.ReplaceAll(xml, nil), 0o644); err != nil {
		return err
	}
	analyzer := func(tokenizer string, filters ...string) object {
		list := []object{}
		for _, f := range filters {
			list = append(list, object{"name": f})
		}
		return object{"tokenizer": object{"name": tokenizer}, "filters": list}
	}
	fieldType := func(name string, a object) object {
		return object{"name": name, "class": "solr.TextField", "positionIncrementGap": "100", "analyzer": a}
	}
	for _, step := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/solr/admin/cores?action=CREATE&name=docs&instanceDir=docs", nil},
		{"POST", "/solr/docs/config", object{"set-user-property": object{"update.autoCreateFields": "false"}}},
		{"POST", "/solr/docs/schema", object{
			"add-field-type": []object{fieldType("t_std", analyzer("standard", "lowercase")),
				fieldType("t_ko", analyzer("korean", "koreanPartOfSpeechStop", "koreanReadingForm", "lowercase"))},
		}},
		{"POST", "/solr/docs/schema", object{
			"add-field": []object{
				{"name": "path", "type": "string", "indexed": true, "docValues": false},
				{"name": "title", "type": "string", "indexed": false, "docValues": false},
				{"name": "headings", "type": "string", "indexed": false, "docValues": false},
				{"name": "body", "type": "t_std"},
				{"name": "body_ko", "type": "t_ko", "stored": false},
			},
		}},
		{"POST", "/solr/docs/schema", object{
			"add-copy-field": []object{{"source": "body", "dest": "body_ko"}},
		}},
	} {
		if err := e.call(step.method, step.path, step.body, nil); err != nil {
			return err
		}
	}
	if err := e.eachBatch(func(batch []record) error { return e.call("POST", "/solr/docs/update", batch, nil) }); err != nil {
		return err
	}
	return e.call("POST", "/solr/docs/update?commit=true", []record{}, nil)
}

var solrSpecialRE = regexp.MustCompile(`[+\-!(){}\[\]^~*?:\\/&|]`)

func (e solr) search(q string) (int, []string, error) {
	v := url.Values{"q": {solrSpecialRE.ReplaceAllString(q, `\$0`)}, "defType": {"edismax"}, "qf": {"body body_ko"}, "fl": {"path"},
		"rows": {"10"}, "q.op": {"OR"}, "lowercaseOperators": {"false"}}
	var r struct {
		Response struct {
			Found int      `json:"numFound"`
			Docs  []record `json:"docs"`
		} `json:"response"`
	}
	err := e.call("GET", "/solr/docs/select?"+v.Encode(), nil, &r)
	top := []string{}
	for _, d := range r.Response.Docs {
		top = append(top, d.Path)
	}
	return r.Response.Found, top, err
}

func (e solr) update(path, text string) error {
	return e.call("POST", "/solr/docs/update?commit=true", []record{newRecord("probe", path, text)}, nil)
}

func (e solr) data() (string, error) { return filepath.Join(e.work, "data", "docs"), nil }

type meilisearch struct{ *host }

type meiliTask struct {
	UID int `json:"taskUid"`
}

func (e meilisearch) wait(t meiliTask) error {
	for {
		var s struct {
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
		}
		if err := e.call("GET", fmt.Sprintf("/tasks/%d", t.UID), nil, &s); err != nil {
			return err
		}
		switch s.Status {
		case "succeeded":
			return nil
		case "failed", "canceled":
			return fmt.Errorf("task %s: %s", s.Status, s.Error)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// do sends a request that Meilisearch runs as a task and waits for it.
func (e meilisearch) do(method, path string, body any) error {
	var t meiliTask
	if err := e.call(method, path, body, &t); err != nil {
		return err
	}
	return e.wait(t)
}

func (e meilisearch) index() error {
	if err := e.start(nil, "/health", "--http-addr", fmt.Sprintf("127.0.0.1:%d", port), "--db-path", filepath.Join(e.work, "data"),
		"--no-analytics", "--max-indexing-memory", "4GiB", "--max-indexing-threads", strconv.Itoa(cores), "--env", "development"); err != nil {
		return err
	}
	e.began = time.Now()
	if err := e.do("POST", "/indexes", object{"uid": "docs", "primaryKey": "id"}); err != nil {
		return err
	}
	if err := e.do("PATCH", "/indexes/docs/settings", object{"searchableAttributes": []string{"title", "headings", "path", "body"},
		"pagination": object{"maxTotalHits": 100000}}); err != nil {
		return err
	}
	var tasks []meiliTask
	if err := e.eachBatch(func(batch []record) error {
		var t meiliTask
		err := e.call("POST", "/indexes/docs/documents", batch, &t)
		tasks = append(tasks, t)
		return err
	}); err != nil {
		return err
	}
	for _, t := range tasks {
		if err := e.wait(t); err != nil {
			return err
		}
	}
	return nil
}

func (e meilisearch) search(q string) (int, []string, error) {
	var r struct {
		Total int      `json:"totalHits"`
		Hits  []record `json:"hits"`
	}
	err := e.call("POST", "/indexes/docs/search", object{"q": q, "page": 1, "hitsPerPage": 10, "attributesToRetrieve": []string{"path"}}, &r)
	top := []string{}
	for _, h := range r.Hits {
		top = append(top, h.Path)
	}
	return r.Total, top, err
}

func (e meilisearch) update(path, text string) error {
	return e.do("POST", "/indexes/docs/documents", []record{newRecord("probe", path, text)})
}

func (e meilisearch) data() (string, error) { return filepath.Join(e.work, "data"), nil }

// tantivy is a library; eval/scorecard/tantivy_server.py puts HTTP around its
// Python package.
type tantivy struct{ *host }

func (e tantivy) index() error {
	if err := e.start(nil, "/", filepath.Join(e.evalDir, "tantivy_server.py"), strconv.Itoa(port), filepath.Join(e.work, "data")); err != nil {
		return err
	}
	e.began = time.Now()
	if err := e.eachBatch(func(batch []record) error {
		return e.call("POST", "/add", object{"docs": batch, "commit": false}, nil)
	}); err != nil {
		return err
	}
	return e.call("POST", "/add", object{"docs": []record{}, "commit": true}, nil)
}

func (e tantivy) search(q string) (int, []string, error) {
	var r struct {
		Total int      `json:"total"`
		Paths []string `json:"paths"`
	}
	err := e.call("POST", "/search", object{"q": q}, &r)
	return r.Total, r.Paths, err
}

func (e tantivy) update(path, text string) error {
	return e.call("POST", "/add", object{"docs": []record{newRecord("probe", path, text)}, "replace": true, "commit": true}, nil)
}

func (e tantivy) data() (string, error) { return filepath.Join(e.work, "data"), nil }
