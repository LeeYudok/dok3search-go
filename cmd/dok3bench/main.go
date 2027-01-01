package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
	"github.com/LeeYudok/dok3search-go/internal/search"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

type syntheticCase struct {
	ID    string
	Group string
	Query string
	Body  string
}

var defaultCases = []syntheticCase{
	{"camel", "code_identifier", "write x", "writeX"},
	{"pascal", "code_identifier", "load x", "LoadX"},
	{"snake", "code_identifier", "read y", "read_y"},
	{"namespace", "code_identifier", "cache::lookup", "cache::LookupRecord"},
	{"code", "api_error", "ORA-00904", "ORA-00904 invalid identifier"},
	{"korean", "korean", "전환절차", "안전한 세대전환절차 안내"},
	{"acl", "acl", "rotate token", "rotateToken"},
}

var koreanCases = []syntheticCase{
	{"bank-particle", "korean", "은행은", "은행에서 안내합니다."},
	{"loan-particle", "korean", "대출을", "대출부터 안내합니다."},
	{"interest-particle", "korean", "금리의", "금리도 안내합니다."},
	{"account-compound", "korean", "계좌잔액조회", "계좌 잔액 조회 방법입니다."},
	{"credit-compound", "korean", "여신 심사 기준을", "여신심사기준은 참고 항목입니다."},
	{"warning-compound", "korean", "조기경보모형", "조기 경보 모형을 설명합니다."},
	{"deploy-compound", "korean", "폐쇄망배포", "폐쇄망 배포 절차입니다."},
	{"storage-compound", "korean", "원문저장소", "원문 저장소의 구조입니다."},
	{"recovery-bare", "korean", "장애복구", "장애복구를 설명합니다."},
	{"results-bare", "korean", "검색 결과", "검색결과에서 확인합니다."},
}

// LatencyStats summarizes latency percentiles in milliseconds and throughput.
type LatencyStats struct {
	Requests  int     `json:"requests"`
	Errors    int     `json:"errors"`
	ElapsedMs float64 `json:"elapsed_ms"`
	QPS       float64 `json:"qps"`
	P50Ms     float64 `json:"p50_ms"`
	P95Ms     float64 `json:"p95_ms"`
	P99Ms     float64 `json:"p99_ms"`
	TotalHits int64   `json:"total_hits,omitempty"`
}

// SyntheticCaseLoad holds load stats for one query case.
type SyntheticCaseLoad struct {
	ID    string       `json:"id"`
	Query string       `json:"query"`
	Load  LatencyStats `json:"load"`
}

// SyntheticReport summarizes quality, ACL, indexing, and concurrent load results.
type SyntheticReport struct {
	Suite                 string              `json:"suite"`
	Documents             int                 `json:"documents"`
	IndexBuildMs          float64             `json:"index_build_ms"`
	RecallAt5             float64             `json:"recall_at_5"`
	MRRAt5                float64             `json:"mrr_at_5"`
	ACLViolations         int                 `json:"acl_violations"`
	ACLMetadataViolations int                 `json:"acl_metadata_violations"`
	AuthorizedCases       int                 `json:"authorized_cases"`
	TotalCases            int                 `json:"total_cases"`
	LoadByCase            []SyntheticCaseLoad `json:"load_by_case"`
}

func main() {
	mode := flag.String("mode", "synthetic", "benchmark mode: synthetic | http-load")
	suite := flag.String("suite", "all", "synthetic suite: default | korean | all")
	threads := flag.Int("threads", 4, "concurrent workers")
	iterations := flag.Int("iterations", 500, "iterations per worker")
	warmup := flag.Int("warmup", 50, "warmup iterations per worker")
	baseURL := flag.String("base-url", "http://127.0.0.1:8080", "target server base URL for http-load mode")
	flag.Parse()

	switch *mode {
	case "synthetic":
		var suites []string
		if *suite == "all" {
			suites = []string{"default", "korean"}
		} else {
			suites = []string{*suite}
		}
		var reports []SyntheticReport
		for _, s := range suites {
			rep, err := runSyntheticSuite(s, *threads, *iterations, *warmup)
			if err != nil {
				fmt.Fprintf(os.Stderr, "synthetic suite %s error: %v\n", s, err)
				os.Exit(1)
			}
			reports = append(reports, rep)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(reports)
	case "http-load":
		stats, err := runHTTPLoad(*baseURL, *threads, *iterations, *warmup)
		if err != nil {
			fmt.Fprintf(os.Stderr, "http-load error: %v\n", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(stats)
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q\n", *mode)
		os.Exit(2)
	}
}

func makeFixtureDoc(id, body string, scope domain.AclScope, category string) domain.Document {
	return domain.Document{
		ID:          id,
		RevisionID:  "sha256:fixture",
		SourceID:    "comparison",
		Source:      "comparison",
		Title:       "Reference",
		Summary:     "",
		Category:    category,
		Tag:         id,
		Tags:        []string{id},
		Language:    "text",
		Version:     "v1",
		SourceURI:   "kb://comparison/" + id,
		AclScope:    scope,
		ContentHash: id,
		Body:        body,
	}
}

func runSyntheticSuite(suiteName string, threads, iters, warmup int) (SyntheticReport, error) {
	var cases []syntheticCase
	switch suiteName {
	case "default":
		cases = defaultCases
	case "korean":
		cases = koreanCases
	default:
		return SyntheticReport{}, fmt.Errorf("unknown suite %q", suiteName)
	}

	ops, _ := domain.TryInternalScope("ops")
	eng := analyzer.NewBuiltinEngine()
	idx := index.NewInMemory("comparison", eng)

	docs := make([]domain.Document, 0, 1000+len(cases)*2)
	for n := range 1000 {
		docs = append(docs, makeFixtureDoc(
			fmt.Sprintf("background-%d", n),
			fmt.Sprintf("Runtime reference module %d: memory allocation, scheduling, diagnostics", n),
			domain.PublicScope(),
			"guide",
		))
	}
	for _, c := range cases {
		docs = append(docs, makeFixtureDoc(c.ID, c.Body, domain.PublicScope(), "code"))
		docs = append(docs, makeFixtureDoc("private-"+c.ID, c.Body, ops, "policy"))
	}

	t0 := time.Now()
	for _, d := range docs {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	indexMs := float64(time.Since(t0).Microseconds()) / 1000.0

	st := storage.NewInMemoryStore(docs)
	svc := search.NewService(idx, st)
	pub := domain.AnonymousPublic()
	operator := domain.Principal{Subject: "operator", AllowedScopes: []domain.AclScope{ops}}

	var recallSum, mrrSum float64
	aclViolations := 0
	aclMetaViolations := 0
	authorizedCases := 0
	loadByCase := make([]SyntheticCaseLoad, 0, len(cases))

	for _, c := range cases {
		req := domain.DefaultSearchRequest()
		req.Query = c.Query
		req.Limit = 5
		privateID := "private-" + c.ID

		pubResp, err := svc.Search(pub, req)
		if err != nil {
			return SyntheticReport{}, err
		}
		foundRank := 0
		for rank, h := range pubResp.Hits {
			if h.DocumentID == privateID {
				aclViolations++
			}
			if h.DocumentID == c.ID && foundRank == 0 {
				foundRank = rank + 1
			}
		}
		if foundRank > 0 {
			recallSum += 1.0
			mrrSum += 1.0 / float64(foundRank)
		}

		narrowed := req
		narrowed.RequestedScope = &ops
		onlyExact := false
		narrowed.Fuzzy = &onlyExact
		denied, _ := svc.Search(pub, narrowed)
		authResp, _ := svc.Search(operator, narrowed)
		if authResp.TotalHits == 1 && len(authResp.Hits) == 1 && authResp.Hits[0].DocumentID == privateID {
			authorizedCases++
		}

		// The exact search finds one document at most, so any other count tells
		// of a private one.
		exact, no := req, false
		exact.Fuzzy = &no
		exactResp, err := svc.Search(pub, exact)
		if err != nil {
			return SyntheticReport{}, err
		}

		policyLeaked := false
		for _, cc := range pubResp.CategoryCounts {
			if cc.ID == "policy" && cc.Count > 0 {
				policyLeaked = true
			}
		}
		relLeaked := false
		for _, rel := range pubResp.RelatedSearches {
			if rel == privateID {
				relLeaked = true
			}
		}
		if exactResp.TotalHits > 1 || exactResp.TotalUnfilteredHits > 1 || policyLeaked || relLeaked ||
			denied.TotalHits != 0 || denied.TotalUnfilteredHits != 0 || len(denied.CategoryCounts) > 0 ||
			len(denied.Hits) > 0 || len(denied.RelatedSearches) > 0 {
			aclMetaViolations++
		}

		stats := runInProcessLoad(svc, pub, req, threads, iters, warmup)
		loadByCase = append(loadByCase, SyntheticCaseLoad{
			ID:    c.ID,
			Query: c.Query,
			Load:  stats,
		})
	}

	return SyntheticReport{
		Suite:                 suiteName,
		Documents:             idx.DocCount(),
		IndexBuildMs:          round4(indexMs),
		RecallAt5:             round4(recallSum / float64(len(cases))),
		MRRAt5:                round4(mrrSum / float64(len(cases))),
		ACLViolations:         aclViolations,
		ACLMetadataViolations: aclMetaViolations,
		AuthorizedCases:       authorizedCases,
		TotalCases:            len(cases),
		LoadByCase:            loadByCase,
	}, nil
}

func runInProcessLoad(svc *search.Service, p domain.Principal, req domain.SearchRequest, threads, iters, warmup int) LatencyStats {
	latSlices := make([][]int64, threads)
	var errCnt atomic.Int64
	var wg sync.WaitGroup

	startAll := time.Now()
	for t := range threads {
		wg.Add(1)
		go func(tid int) {
			defer wg.Done()
			for range warmup {
				_, _ = svc.Search(p, req)
			}
			local := make([]int64, 0, iters)
			for range iters {
				s := time.Now()
				if _, err := svc.Search(p, req); err != nil {
					errCnt.Add(1)
				}
				local = append(local, time.Since(s).Nanoseconds())
			}
			latSlices[tid] = local
		}(t)
	}
	wg.Wait()
	elapsed := time.Since(startAll)

	all := make([]int64, 0, threads*iters)
	for _, s := range latSlices {
		all = append(all, s...)
	}
	return computeLatencyStats(all, int(errCnt.Load()), elapsed, 0)
}

var httpQueries = []string{
	"ownership",
	"E0382",
	"goroutine",
	"폐쇄망",
	"세대 전환",
	"Tantivy",
	"SQLite",
	"kordoc",
	"Vec",
	"VerifyToken",
}

func runHTTPLoad(baseURL string, concurrency, itersPerWorker, warmup int) (LatencyStats, error) {
	transport := &http.Transport{
		MaxIdleConns:        concurrency * 2,
		MaxIdleConnsPerHost: concurrency * 2,
		IdleConnTimeout:     30 * time.Second,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   15 * time.Second,
	}
	defer transport.CloseIdleConnections()

	payloads := make([][]byte, len(httpQueries))
	for i, q := range httpQueries {
		b, _ := json.Marshal(map[string]any{"query": q, "limit": 10})
		payloads[i] = b
	}

	// Warmup.
	for i := range warmup {
		resp, err := client.Post(baseURL+"/api/v1/search", "application/json", bytes.NewReader(payloads[i%len(payloads)]))
		if err != nil {
			return LatencyStats{}, fmt.Errorf("warmup request failed: %w", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return LatencyStats{}, fmt.Errorf("warmup status %d", resp.StatusCode)
		}
	}

	latSlices := make([][]int64, concurrency)
	var errCnt atomic.Int64
	var hitSum atomic.Int64
	var wg sync.WaitGroup

	startAll := time.Now()
	for w := range concurrency {
		wg.Add(1)
		go func(wid int) {
			defer wg.Done()
			local := make([]int64, 0, itersPerWorker)
			for i := range itersPerWorker {
				body := payloads[(wid*itersPerWorker+i)%len(payloads)]
				t0 := time.Now()
				resp, err := client.Post(baseURL+"/api/v1/search", "application/json", bytes.NewReader(body))
				if err != nil {
					errCnt.Add(1)
					continue
				}
				var sr struct {
					TotalHits int `json:"total_hits"`
				}
				if resp.StatusCode != http.StatusOK {
					errCnt.Add(1)
					_, _ = io.Copy(io.Discard, resp.Body)
				} else {
					_ = json.NewDecoder(resp.Body).Decode(&sr)
					hitSum.Add(int64(sr.TotalHits))
				}
				resp.Body.Close()
				local = append(local, time.Since(t0).Nanoseconds())
			}
			latSlices[wid] = local
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(startAll)

	all := make([]int64, 0, concurrency*itersPerWorker)
	for _, s := range latSlices {
		all = append(all, s...)
	}
	return computeLatencyStats(all, int(errCnt.Load()), elapsed, hitSum.Load()), nil
}

func computeLatencyStats(nanos []int64, errs int, elapsed time.Duration, totalHits int64) LatencyStats {
	sort.Slice(nanos, func(i, j int) bool { return nanos[i] < nanos[j] })
	n := len(nanos)
	pct := func(p float64) float64 {
		if n == 0 {
			return 0
		}
		idx := int(float64(n-1) * p)
		return round4(float64(nanos[idx]) / 1e6)
	}
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	qps := 0.0
	if elapsed.Seconds() > 0 {
		qps = round2(float64(n) / elapsed.Seconds())
	}
	return LatencyStats{
		Requests:  n,
		Errors:    errs,
		ElapsedMs: round2(elapsedMs),
		QPS:       qps,
		P50Ms:     pct(0.50),
		P95Ms:     pct(0.95),
		P99Ms:     pct(0.99),
		TotalHits: totalHits,
	}
}

func round4(v float64) float64 {
	return float64(int64(v*10000+0.5)) / 10000.0
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100.0
}
