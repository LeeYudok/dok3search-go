// Command conformance is the black-box REST suite of dok3search-go (#23). It
// starts a real server on a synthetic corpus in a temporary directory and
// checks that
//
//  1. a reindex of one source (POST /api/v1/index/jobs with source_id) keeps
//     unchanged sources, other sources and API documents,
//  2. POST /api/v1/files keeps its contract: svcids, relative paths, names,
//     the include_body/body alias, source/name/svcid fields, limit, unmatched,
//  3. sources register with extra_extensions and are deleted in isolation,
//  4. search_mode=ident finds the call site of an identifier in a body.
//
// Run it from the repository root: go run ./scripts/go/conformance [-binary PATH]
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

func main() {
	binary := flag.String("binary", "", "prebuilt dok3search to test; built from ./cmd/dok3search when empty")
	flag.Parse()
	if err := run(*binary); err != nil {
		fmt.Fprintln(os.Stderr, "conformance:", err)
		os.Exit(1)
	}
}

func run(binary string) (err error) {
	work, err := os.MkdirTemp("", "dok3-conformance-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	if binary == "" {
		binary = filepath.Join(work, "dok3search")
		if runtime.GOOS == "windows" {
			binary += ".exe"
		}
		build := exec.Command("go", "build", "-o", binary, "./cmd/dok3search")
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		build.Stdout, build.Stderr = os.Stdout, os.Stderr
		if err := build.Run(); err != nil {
			return fmt.Errorf("build: %w", err)
		}
	} else if binary, err = filepath.Abs(binary); err != nil {
		return err
	}
	s := &suite{work: work}
	if err := s.start(binary); err != nil {
		return err
	}
	defer s.stop()
	for i, step := range []struct {
		name string
		fn   func()
	}{
		{"Server ready with default source", s.defaultSource},
		{"PUT /api/v1/documents/{id}", s.putDocument},
		{"POST /api/v1/sources (pt with extra_extensions=[xml], bt)", s.registerSources},
		{"Targeted incremental reindex (POST /api/v1/index/jobs + source_id=bt)", s.reindexOne},
		{"POST /api/v1/files contract checks", s.files},
		{"DELETE /api/v1/sources/pt isolation", s.deleteSource},
		{"search_mode=ident finds body identifier call-site", s.identMode},
	} {
		fmt.Printf("[%d/7] %s\n", i+1, step.name)
		if step.fn(); s.err != nil {
			return fmt.Errorf("step %d: %w\nserver output:\n%s", i+1, s.err, s.output())
		}
	}
	fmt.Println("Conformance checks passed")
	return nil
}

// object is a JSON object.
type object map[string]any

// suite keeps the first failure in err; later checks and requests do nothing.
type suite struct {
	work, base string
	cmd        *exec.Cmd
	done       chan struct{}
	err        error
}

func (s *suite) check(ok bool, format string, args ...any) {
	if !ok && s.err == nil {
		s.err = fmt.Errorf(format, args...)
	}
}

func (s *suite) write(name, content string) {
	path := filepath.Join(s.work, filepath.FromSlash(name))
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = os.WriteFile(path, []byte(content), 0o644)
	}
	s.check(err == nil, "write %s: %v", name, err)
}

// A proxy from the environment must not see requests to the local server.
var client = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{}}

// call sends a request, requires a 2xx answer and decodes it into out.
func (s *suite) call(method, path string, body object, out any) {
	if s.err != nil {
		return
	}
	s.err = s.request(method, path, body, out)
}

func (s *suite) request(method, path string, body object, out any) error {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, s.base+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: %w in %s", method, path, err, raw)
	}
	return nil
}

func (s *suite) output() string {
	raw, _ := os.ReadFile(filepath.Join(s.work, "server.log"))
	return string(raw)
}

func (s *suite) start(binary string) error {
	s.write("default/runbook.md", "# Default Runbook\n\nDefaultMarkerAlpha\n")
	s.write("pt/web/view/P_A_01_view.jsp", "<div>pt view CALLS_SVC_ALPHA</div>\n")
	s.write("pt/web/WEB-INF/svc/xml/WSVC.P_SVC_01.xml", "<svc id=\"P_SVC_01\">pt xml service</svc>\n")
	s.write("bt/web/biz/BT_B_01_biz.jsp", "<% bt biz initial %>\n")
	if s.err != nil {
		return s.err
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	_, port, _ := net.SplitHostPort(free.Addr().String())
	free.Close()
	s.base = "http://127.0.0.1:" + port

	log, err := os.Create(filepath.Join(s.work, "server.log"))
	if err != nil {
		return err
	}
	defer log.Close()
	s.cmd = exec.Command(binary)
	s.cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), "DOK3_") }),
		"DOK3_BIND=127.0.0.1", "DOK3_PORT="+port, "DOK3_DATA_DIR="+filepath.Join(s.work, "data"),
		"DOK3_SOURCE_DIR="+filepath.Join(s.work, "default"), "DOK3_ENABLE_ADMIN=true", "DOK3_AUTH_MODE=public")
	s.cmd.Stdout, s.cmd.Stderr = log, log
	if err := s.cmd.Start(); err != nil {
		return err
	}
	s.done = make(chan struct{})
	go func() {
		_ = s.cmd.Wait()
		close(s.done)
	}()
	for deadline := time.Now().Add(15 * time.Second); ; {
		var health struct {
			Status string `json:"status"`
		}
		err := s.request("GET", "/health/ready", nil, &health)
		if err == nil && health.Status == "ready" {
			return nil
		}
		select {
		case <-s.done:
			return fmt.Errorf("the server exited early:\n%s", s.output())
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			s.stop()
			return fmt.Errorf("the server is not ready after 15s: %v\n%s", err, s.output())
		}
	}
}

func (s *suite) stop() {
	if runtime.GOOS == "windows" || s.cmd.Process.Signal(os.Interrupt) != nil {
		_ = s.cmd.Process.Kill() // Windows has no signal to ask with
	}
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}

func (s *suite) hits(query object, want int, label string) {
	var r struct {
		Total int `json:"total_hits"`
	}
	r.Total = -1
	s.call("POST", "/api/v1/search", query, &r)
	s.check(r.Total == want, "%s: %d hits, want %d", label, r.Total, want)
}

func (s *suite) defaultSource() {
	s.hits(object{"query": "DefaultMarkerAlpha"}, 1, "default document")
}

func (s *suite) putDocument() {
	s.call("PUT", "/api/v1/documents/api-note-1", object{"title": "API Note", "body": "ApiMarkerBeta unique body"}, nil)
}

func (s *suite) registerSources() {
	type source struct {
		Count int      `json:"document_count"`
		Extra []string `json:"extra_extensions"`
	}
	var pt, bt source
	s.call("POST", "/api/v1/sources", object{"source_id": "pt", "path": filepath.Join(s.work, "pt"), "extra_extensions": []string{".XML", "xml"}}, &pt)
	s.check(pt.Count == 2, "pt document_count: %d, want 2", pt.Count)
	s.check(slices.Equal(pt.Extra, []string{"xml"}), "pt extra_extensions: %q, want [xml]", pt.Extra)
	s.call("POST", "/api/v1/sources", object{"source_id": "bt", "path": filepath.Join(s.work, "bt")}, &bt)
	s.check(bt.Count == 1, "bt document_count: %d, want 1", bt.Count)
}

func (s *suite) reindexOne() {
	s.write("bt/web/biz/BT_B_02_biz.jsp", "<% bt biz added BtAddedGamma %>\n")
	var job struct {
		State  string `json:"state"`
		Source string `json:"source_id"`
	}
	s.call("POST", "/api/v1/index/jobs", object{"mode": "incremental", "source_id": "bt"}, &job)
	s.check(job.State == "succeeded" && job.Source == "bt", "job: %+v, want a succeeded job of bt", job)
	s.hits(object{"query": "DefaultMarkerAlpha"}, 1, "default source after bt reindex")
	s.hits(object{"query": "ApiMarkerBeta"}, 1, "API document after bt reindex")
	s.hits(object{"query": "CALLS_SVC_ALPHA"}, 1, "pt jsp after bt reindex")
	s.hits(object{"query": "BtAddedGamma"}, 1, "new bt file after bt reindex")
}

type file struct {
	Path   string  `json:"path"`
	Source string  `json:"source"`
	Name   string  `json:"name"`
	SvcID  string  `json:"svcid"`
	Body   *string `json:"body"`
}

// lookup requires want files and returns them with the unmatched keys.
func (s *suite) lookup(label string, query object, want int) ([]file, []string) {
	var r struct {
		Files     []file   `json:"files"`
		Unmatched []string `json:"unmatched"`
	}
	s.call("POST", "/api/v1/files", query, &r)
	s.check(len(r.Files) == want, "%s: %d files, want %d", label, len(r.Files), want)
	if s.err != nil {
		return make([]file, want), nil
	}
	return r.Files, r.Unmatched
}

func (s *suite) files() {
	// A svcid is not a path.
	files, unmatched := s.lookup("svcids", object{"svcids": []string{"P_SVC_01", "MISSING_SVC"}}, 1)
	f := files[0]
	s.check(f.Path == "web/WEB-INF/svc/xml/WSVC.P_SVC_01.xml" && f.Source == "pt" && f.Name == "WSVC.P_SVC_01.xml" && f.SvcID == "P_SVC_01",
		"svcids: wrong file %+v", f)
	s.check(f.Body == nil, "svcids: a body without include_body")
	s.check(slices.Equal(unmatched, []string{"MISSING_SVC"}), "svcids: unmatched %q", unmatched)

	// A bare file name is not a path either.
	_, unmatched = s.lookup("paths", object{"paths": []string{"web/view/P_A_01_view.jsp", "P_A_01_view.jsp"}}, 1)
	s.check(slices.Equal(unmatched, []string{"P_A_01_view.jsp"}), "paths: unmatched %q", unmatched)

	files, _ = s.lookup("names", object{"names": []string{"BT_B_02_biz.jsp"}, "body": true}, 1)
	s.check(files[0].Body != nil && strings.Contains(*files[0].Body, "BtAddedGamma"), "names: body alias ignored")
	files, _ = s.lookup("include_body", object{"names": []string{"BT_B_02_biz.jsp"}, "include_body": false, "body": true}, 1)
	s.check(files[0].Body == nil, "include_body=false does not override body=true")
	s.lookup("limit", object{"names": []string{"BT_B_01_biz.jsp", "BT_B_02_biz.jsp"}, "limit": 1}, 1)
}

func (s *suite) deleteSource() {
	s.call("DELETE", "/api/v1/sources/pt", nil, nil)
	s.hits(object{"query": "CALLS_SVC_ALPHA"}, 0, "deleted source")
	s.hits(object{"query": "DefaultMarkerAlpha"}, 1, "default source after pt delete")
	s.hits(object{"query": "ApiMarkerBeta"}, 1, "API document after pt delete")
	s.hits(object{"query": "BtAddedGamma"}, 1, "bt after pt delete")
}

func (s *suite) identMode() {
	s.hits(object{"query": "BtAddedGamma", "search_mode": "ident"}, 1, "ident mode")
}
