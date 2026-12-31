package embedding

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
)

// Config selects the embedding server.
type Config struct {
	// Endpoint is an http:// URL on loopback or RFC1918; an empty path means
	// /v1/embeddings.
	Endpoint   string
	Model      string
	APIKey     string
	Dimensions int           // leading values kept of each vector; 0 means 1024
	Timeout    time.Duration // one batch of documents; 0 means 2 minutes

	pause, retry time.Duration // tests shorten these
}

const (
	queryTimeout  = 5 * time.Second
	queryPause    = 30 * time.Second // no queries are sent this long after a failure
	fillRetry     = 30 * time.Second
	maxQueryCache = 256
)

// Store keeps one vector per document of an index and fills missing ones in
// the background. It implements index.Vectors.
type Store struct {
	idx     *index.Index
	c       *client
	file    *vectorFile // nil in memory-only mode
	logf    func(msg string)
	timeout time.Duration
	pause   time.Duration
	retry   time.Duration
	changed chan struct{}
	cancel  context.CancelFunc // stops run
	done    chan struct{}

	mu       sync.RWMutex
	vecs     map[key]vector
	docs     map[string]docKey // by document ID
	pending  int
	queries  map[string][]float32
	order    []string // cached queries, oldest first
	resumeAt time.Time
}

type docKey struct {
	revision string
	key      key
}

// Start validates cfg, loads the vectors in dataDir (none when empty) and
// begins filling. logf receives status lines without document text.
func Start(idx *index.Index, dataDir string, cfg Config, logf func(msg string)) (*Store, error) {
	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.Model == "" {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "DOK3_EMBEDDING_MODEL is required with DOK3_EMBEDDING_ENDPOINT")
	}
	if cfg.Dimensions == 0 {
		cfg.Dimensions = defaultDimensions
	}
	if cfg.Dimensions < 0 || cfg.Dimensions > maxDimensions {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "DOK3_EMBEDDING_DIMENSIONS must be between 1 and 8192")
	}
	c, err := newClient(cfg)
	if err != nil {
		return nil, err
	}
	s := &Store{
		idx: idx, c: c, logf: logf, timeout: cfg.Timeout, pause: cfg.pause, retry: cfg.retry,
		changed: make(chan struct{}, 1), done: make(chan struct{}),
		vecs: make(map[key]vector), docs: make(map[string]docKey), queries: make(map[string][]float32), pending: 1,
	}
	if s.timeout <= 0 {
		s.timeout = 2 * time.Minute
	}
	if s.pause <= 0 {
		s.pause = queryPause
	}
	if s.retry <= 0 {
		s.retry = fillRetry
	}
	if dataDir != "" {
		if s.file, err = newVectorFile(dataDir, cfg); err != nil {
			return nil, err
		}
		if s.vecs, err = s.file.load(); err != nil {
			return nil, err
		}
	}
	idx.SetVectors(s)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go s.run(ctx)
	return s, nil
}

func (s *Store) run(ctx context.Context) {
	defer close(s.done)
	timer := time.NewTimer(0) // the first pass starts at once
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.changed:
		case <-timer.C:
		}
		if err := s.fill(ctx); err != nil && ctx.Err() == nil {
			s.logf("embedding: filling vectors stopped, will retry: " + err.Error())
			timer.Reset(s.retry)
		}
	}
}

// Close stops filling and waits for it.
func (s *Store) Close() {
	s.cancel()
	<-s.done
	if s.file != nil {
		s.file.close()
	}
}

// Changed tells the filler that the index has a new snapshot.
func (s *Store) Changed() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

type missing struct {
	key  key
	text string
}

// scan matches the vectors to the active snapshot, drops those no document
// uses and returns the texts without one.
func (s *Store) scan() []missing {
	docs := make(map[string]docKey)
	used := make(map[key]bool)
	var todo []missing
	s.idx.EachDoc(func(d *index.StoredDoc) {
		text := d.EmbeddingText()
		k := key(sha256.Sum256([]byte(text)))
		docs[strings.Clone(d.ID)] = docKey{strings.Clone(d.RevisionID), k}
		if !used[k] {
			used[k] = true
			if _, ok := s.vecs[k]; !ok { // only this goroutine writes vecs
				todo = append(todo, missing{k, text})
			}
		}
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.docs, s.pending = docs, len(todo)
	if len(docs) > 0 { // the index is empty until its first build and after Close
		maps.DeleteFunc(s.vecs, func(k key, _ vector) bool { return !used[k] })
	}
	return todo
}

func (s *Store) fill(ctx context.Context) error {
	todo := s.scan()
	if len(todo) > 0 {
		s.logf("embedding: filling vectors")
	}
	rejected := 0
	for len(todo) > 0 {
		n := min(batchSize, len(todo))
		added, err := s.batch(ctx, todo[:n])
		if err != nil {
			return err
		}
		if s.file != nil && len(added) > 0 {
			if err := s.file.add(added); err != nil {
				return err
			}
		}
		rejected += n - len(added)
		s.mu.Lock()
		maps.Copy(s.vecs, added)
		s.pending -= n // a rejected text stays without a vector
		s.mu.Unlock()
		todo = todo[n:]
		if len(s.changed) > 0 {
			return nil // run scans the new snapshot
		}
	}
	if rejected > 0 {
		s.logf("embedding: the server rejected some documents; they have no vector")
	}
	if s.file != nil && len(s.docs) > 0 && s.file.records > 2*len(s.vecs)+batchSize {
		return s.file.compact(s.vecs)
	}
	return nil
}

// batch embeds texts and, when the server rejects them together, one by one.
func (s *Store) batch(ctx context.Context, texts []missing) (map[key]vector, error) {
	in := make([]string, len(texts))
	for i, m := range texts {
		in[i] = m.text
	}
	reqCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	vecs, err := s.c.embed(reqCtx, in)
	out := make(map[key]vector, len(texts))
	if errors.Is(err, errRejected) {
		if len(texts) == 1 {
			return out, nil
		}
		for i := range texts {
			one, err := s.batch(ctx, texts[i:i+1])
			if err != nil {
				return nil, err
			}
			maps.Copy(out, one)
		}
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for i, v := range vecs {
		out[texts[i].key] = quantize(v)
	}
	return out, nil
}

// Query implements index.Vectors.
func (s *Store) Query(text string) (index.Similarity, string) {
	s.mu.RLock()
	total, pending, paused := len(s.docs), s.pending, time.Now().Before(s.resumeAt)
	q := s.queries[text]
	s.mu.RUnlock()
	switch {
	case pending*10 > total:
		return nil, "indexing"
	case q != nil:
		return s.similarity(q), ""
	case paused:
		return nil, "paused"
	}
	ctx, cancel := context.WithTimeout(context.Background(), min(s.timeout, queryTimeout))
	defer cancel()
	vecs, err := s.c.embed(ctx, []string{s.c.queryText(text)})
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if errors.Is(err, errRejected) {
			return nil, "rejected"
		}
		s.resumeAt = time.Now().Add(s.pause)
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, "timeout"
		}
		return nil, "unavailable"
	}
	if _, ok := s.queries[text]; !ok {
		if len(s.order) == maxQueryCache {
			delete(s.queries, s.order[0])
			s.order = s.order[1:]
		}
		s.queries[text] = vecs[0]
		s.order = append(s.order, text)
	}
	return s.similarity(vecs[0]), ""
}

func (s *Store) similarity(q []float32) index.Similarity {
	return func(d *index.StoredDoc) (float64, bool) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		k, ok := s.docs[d.ID]
		if !ok || k.revision != d.RevisionID {
			return 0, false
		}
		v, ok := s.vecs[k.key]
		if !ok {
			return 0, false
		}
		return v.cosine(q), true
	}
}
