package embedding

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
)

// fakeServer embeds a text as (mentions of network, mentions of database, 0.1, 9).
type fakeServer struct {
	*httptest.Server
	mu     sync.Mutex
	inputs []string
	status int    // answer with this instead
	reject string // answer 400 when an input contains it
	delay  time.Duration
}

func newFakeServer(t *testing.T) *fakeServer {
	f := &fakeServer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		if r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer test" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Errorf("unexpected request %s", r.URL)
		}
		f.mu.Lock()
		status, reject, delay := f.status, f.reject, f.delay
		f.inputs = append(f.inputs, req.Input...)
		f.mu.Unlock()
		time.Sleep(delay)
		if reject != "" && strings.Contains(strings.Join(req.Input, "\n"), reject) {
			status = http.StatusBadRequest
		}
		if status != 0 {
			http.Error(w, "no", status)
			return
		}
		var rows []string
		for i, s := range req.Input {
			s = strings.ToLower(strings.ReplaceAll(s, "연결", "network"))
			rows = append(rows, fmt.Sprintf(`{"index":%d,"embedding":[%d,%d,0.1,9]}`, i, strings.Count(s, "network"), strings.Count(s, "database")))
		}
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeServer) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// seen returns the number of inputs received so far.
func (f *fakeServer) seen() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.inputs)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never happened: " + what)
}

func doc(id, title, body string) domain.Document {
	return domain.Document{ID: id, RevisionID: "1", Title: title, Summary: "guide", Body: body, AclScope: domain.PublicScope()}
}

func newIndex(t *testing.T) *index.Index {
	ops, err := domain.TryInternalScope("ops")
	if err != nil {
		t.Fatal(err)
	}
	secret := doc("secret", "Network network", "network")
	secret.AclScope = ops
	idx := index.NewInMemory("test", nil)
	for _, d := range []domain.Document{doc("net", "Network", "reset"), doc("db", "Database", "commit"), secret} {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	return idx
}

func start(t *testing.T, idx *index.Index, dir string, cfg Config) *Store {
	t.Helper()
	if cfg.Dimensions == 0 {
		cfg.Dimensions = 3
	}
	cfg.APIKey, cfg.pause, cfg.retry = "test", 50*time.Millisecond, 20*time.Millisecond
	s, err := Start(idx, dir, cfg, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func (s *Store) settled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.docs) > 0 && s.pending == 0
}

func ids(r domain.SearchResponse) string {
	var out []string
	for _, h := range r.Hits {
		out = append(out, h.DocumentID)
	}
	return strings.Join(out, " ")
}

var semantic = domain.SearchRequest{Query: "연결", SearchMode: domain.ModeSemantic}

func TestModelRanksWithinACL(t *testing.T) {
	srv, idx := newFakeServer(t), newIndex(t)
	if raw, _ := json.Marshal(idx.Search(domain.AnonymousPublic(), semantic)); strings.Contains(string(raw), `"embedding"`) {
		t.Fatal("the response changed although no model is configured")
	}
	s := start(t, idx, "", Config{Endpoint: srv.URL, Model: "Qwen3-Embedding:8b"})
	eventually(t, "vectors filled", s.settled)
	for range 2 {
		got := idx.Search(domain.AnonymousPublic(), semantic)
		if ids(got) != "net" || got.TotalHits != 1 || got.Embedding == nil || got.Embedding.Used != "model" {
			t.Fatalf("hits %q, embedding %+v", ids(got), got.Embedding)
		}
	}
	if n := srv.seen(); n != 4 { // three documents and one query, cached the second time
		t.Errorf("server saw %d texts: %q", n, srv.inputs)
	}
	if q := srv.inputs[3]; !strings.HasPrefix(q, "Instruct: ") || !strings.HasSuffix(q, "Query:연결") {
		t.Errorf("query sent as %q", q)
	}
	for _, d := range srv.inputs[:3] {
		if strings.HasPrefix(d, "Instruct: ") {
			t.Errorf("document sent as %q", d)
		}
	}
	for _, fusion := range []domain.Fusion{domain.FusionScore, domain.FusionRRF} {
		req := domain.SearchRequest{Query: "연결", SearchMode: domain.ModeHybrid, Fusion: fusion}
		if got := idx.Search(domain.AnonymousPublic(), req); ids(got) != "net" || got.Embedding.Used != "model" {
			t.Errorf("%s: %q %+v", fusion, ids(got), got.Embedding)
		}
	}
}

func TestIncrementalFillAndRestart(t *testing.T) {
	srv, idx, dir := newFakeServer(t), newIndex(t), t.TempDir()
	cfg := Config{Endpoint: srv.URL, Model: "m"}
	s := start(t, idx, dir, cfg)
	eventually(t, "vectors filled", s.settled)
	changed := doc("db", "Database", "rollback")
	changed.RevisionID = "2"
	idx.UpsertDocument(changed)
	idx.DeleteDocument("net")
	idx.Commit(nil)
	eventually(t, "change embedded, removed vector dropped", func() bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.docs["db"].revision == "2" && s.pending == 0 && len(s.vecs) == 2
	})
	if n := srv.seen(); n != 4 {
		t.Errorf("only the changed document should be sent again, server saw %d texts", n)
	}
	s.Close()

	restart := func(cfg Config, want int, what string) *Store {
		t.Helper()
		before := srv.seen()
		s := start(t, idx, dir, cfg)
		eventually(t, "restart settled", s.settled)
		s.Close()
		if n := srv.seen() - before; n != want {
			t.Errorf("%s: sent %d texts, want %d", what, n, want)
		}
		return s
	}
	restart(cfg, 0, "same settings")
	other := cfg
	other.Model = "other"
	restart(other, 2, "another model must not reuse vectors")
	other = cfg
	other.Dimensions = 2
	restart(other, 2, "another dimension must not reuse vectors")
	last := restart(cfg, 0, "switching back")

	raw, err := os.ReadFile(last.file.path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-10] ^= 1 // inside the newest record, the changed document
	if err := os.WriteFile(last.file.path, append(raw, "cut short"...), 0o600); err != nil {
		t.Fatal(err)
	}
	restart(cfg, 1, "damaged record")
	restart(cfg, 0, "after repair")
	raw[2] ^= 1
	if err := os.WriteFile(last.file.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	restart(cfg, 2, "damaged header")
}

func TestCompact(t *testing.T) {
	v, err := newVectorFile(t.TempDir(), Config{Model: "m", Dimensions: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.load(); err != nil {
		t.Fatal(err)
	}
	keep := map[key]vector{{1}: quantize([]float32{1, 0.5})}
	for _, vecs := range []map[key]vector{keep, {{2}: quantize([]float32{0, 1})}} {
		if err := v.add(vecs); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.compact(keep); err != nil {
		t.Fatal(err)
	}
	if err := v.add(map[key]vector{{3}: quantize([]float32{1, 1})}); err != nil {
		t.Fatal(err)
	}
	v.close()
	got, err := v.load()
	defer v.close()
	if err != nil || len(got) != 2 || got[key{1}].vals[0] != 127 || v.records != 2 {
		t.Errorf("after compact: %v, %d records, %v", got, v.records, err)
	}
}

func TestFallbackAndRecovery(t *testing.T) {
	srv, idx := newFakeServer(t), newIndex(t)
	hash := ids(idx.Search(domain.AnonymousPublic(), domain.SearchRequest{Query: "network", SearchMode: domain.ModeSemantic}))
	srv.set(func() { srv.status = http.StatusServiceUnavailable })
	s := start(t, idx, "", Config{Endpoint: srv.URL, Model: "m"})
	eventually(t, "first attempt failed", func() bool { return srv.seen() > 0 })
	req := domain.SearchRequest{Query: "network", SearchMode: domain.ModeSemantic}
	if got := idx.Search(domain.AnonymousPublic(), req); got.Embedding.Used != "hash" || got.Embedding.Reason != "indexing" || ids(got) != hash {
		t.Fatalf("while indexing: %q %+v", ids(got), got.Embedding)
	}
	srv.set(func() { srv.status = 0 })
	eventually(t, "filled after the server came back", s.settled)

	srv.set(func() { srv.status = http.StatusServiceUnavailable })
	if got := idx.Search(domain.AnonymousPublic(), req); got.Embedding.Used != "hash" || got.Embedding.Reason != "unavailable" || ids(got) != hash {
		t.Fatalf("server down: %q %+v", ids(got), got.Embedding)
	}
	s.mu.Lock()
	s.resumeAt = time.Now().Add(time.Hour)
	s.mu.Unlock()
	before := srv.seen()
	hybrid, keyword := req, req
	hybrid.SearchMode, keyword.SearchMode = domain.ModeHybrid, domain.ModeKeyword
	got := idx.Search(domain.AnonymousPublic(), hybrid)
	if got.Embedding.Used != "keyword" || got.Embedding.Reason != "paused" || srv.seen() != before {
		t.Fatalf("hybrid while paused: %+v", got.Embedding)
	}
	if want := ids(idx.Search(domain.AnonymousPublic(), keyword)); ids(got) != want {
		t.Errorf("hybrid without vectors = %q, keyword = %q", ids(got), want)
	}
	s.mu.Lock()
	s.resumeAt = time.Time{}
	s.mu.Unlock()
	srv.set(func() { srv.status = 0 })
	if got := idx.Search(domain.AnonymousPublic(), req); got.Embedding.Used != "model" {
		t.Errorf("after recovery: %+v", got.Embedding)
	}
}

func TestRejectedDocumentDoesNotBlockOthers(t *testing.T) {
	srv, idx := newFakeServer(t), newIndex(t)
	srv.reject = "commit"
	s := start(t, idx, "", Config{Endpoint: srv.URL, Model: "m"})
	eventually(t, "filled", s.settled)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.vecs) != 2 {
		t.Errorf("%d vectors, want the two accepted documents", len(s.vecs))
	}
}

func TestQueryFailureReasons(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect followed") }))
	defer target.Close()
	idx := index.NewInMemory("empty", nil)
	for reason, h := range map[string]http.HandlerFunc{
		"unavailable": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		},
		"timeout":  func(http.ResponseWriter, *http.Request) { time.Sleep(300 * time.Millisecond) },
		"rejected": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) },
	} {
		srv := httptest.NewServer(h)
		s := start(t, idx, "", Config{Endpoint: srv.URL, Model: "m", Timeout: 100 * time.Millisecond})
		eventually(t, "empty index scanned", func() bool { s.mu.RLock(); defer s.mu.RUnlock(); return s.pending == 0 })
		if _, got := s.Query("x"); got != reason {
			t.Errorf("reason %q, want %q", got, reason)
		}
		s.Close()
		srv.Close()
	}
}

func TestStartRejectsConfig(t *testing.T) {
	idx := index.NewInMemory("empty", nil)
	for _, cfg := range []Config{
		{Endpoint: "https://localhost", Model: "m"},
		{Endpoint: "http://example.org", Model: "m"},
		{Endpoint: "http://169.254.169.254", Model: "m"},
		{Endpoint: "http://127.0.0.1:1"},
		{Endpoint: "http://127.0.0.1:1", Model: "m", Dimensions: 9000},
	} {
		if _, err := Start(idx, "", cfg, func(string) {}); err == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
}

func TestQuantizedCosine(t *testing.T) {
	a, b := make([]float32, 1024), make([]float32, 1024)
	var dot, na, nb float64
	for i := range a {
		a[i], b[i] = float32(math.Sin(float64(i*i))), float32(math.Sin(float64(i*i))+math.Cos(float64(3*i)))
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	for i := range b {
		b[i] /= float32(math.Sqrt(nb))
	}
	if got, want := quantize(a).cosine(b), dot/math.Sqrt(na*nb); math.Abs(got-want) > 0.005 {
		t.Errorf("cosine %v, want %v", got, want)
	}
}

func TestIndexRebuildReusesVectors(t *testing.T) {
	srv, dir := newFakeServer(t), t.TempDir()
	cfg := Config{Endpoint: srv.URL, Model: "m"}
	s := start(t, newIndex(t), dir, cfg)
	eventually(t, "filled", s.settled)
	s.Close()
	before := srv.seen()

	idx := index.NewInMemory("rebuilt", nil) // empty until the first commit
	s = start(t, idx, dir, cfg)
	eventually(t, "empty index scanned", func() bool { s.mu.RLock(); defer s.mu.RUnlock(); return s.pending == 0 })
	idx.UpsertDocument(doc("net", "Network", "reset"))
	idx.Commit(nil)
	eventually(t, "rebuilt index settled", s.settled)
	if n := srv.seen() - before; n != 0 {
		t.Errorf("rebuilding the index sent %d texts again", n)
	}
}
