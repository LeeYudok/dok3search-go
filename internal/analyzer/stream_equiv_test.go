package analyzer

// Reference copies of the pre-streaming analyzer implementations. The streaming
// fast paths used by the indexer must produce byte-identical output.

import (
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func refGenerateCharNgrams(text string) []string {
	var grams []string
	var run []rune
	flush := func() {
		n := len(run)
		for i := 0; i+1 < n; i++ {
			grams = append(grams, string(run[i:i+2]))
			if i+2 < n {
				grams = append(grams, string(run[i:i+3]))
			}
		}
		run = run[:0]
	}

	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			run = append(run, r)
		} else if len(run) > 0 {
			flush()
		}
	}
	if len(run) > 0 {
		flush()
	}
	return grams
}

func refWordSpans(text string) []WordSpan {
	var out []WordSpan
	n := len(text)
	i := 0
	for i < n {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !isAlphaNum(r) {
			i += size
			continue
		}
		start := i
		end := i + size
		prev := r
		i += size

		for i < n {
			ch, csize := utf8.DecodeRuneInString(text[i:])
			if ch == '_' {
				prev = ch
				i += csize
				continue
			}
			if !isAlphaNum(ch) {
				nextStart := i + csize
				if nextStart >= n {
					break
				}
				nextRune, _ := utf8.DecodeRuneInString(text[nextStart:])
				if !joinsWord(ch, prev, nextRune) {
					break
				}
			}
			end = i + csize
			prev = ch
			i += csize
		}
		out = append(out, WordSpan{Start: start, End: end, Word: text[start:end]})
	}
	return out
}

func refWords(text string) []string {
	spans := refWordSpans(text)
	out := make([]string, len(spans))
	for i, s := range spans {
		out[i] = s.Word
	}
	return out
}

func refIdentifierComponents(word string) []string {
	var out []string
	n := len(word)
	segStart := -1
	for i := 0; i <= n; {
		if i == n {
			if segStart >= 0 {
				refAppendCaseSegments(&out, word, word[segStart:i])
			}
			break
		}
		r, size := utf8.DecodeRuneInString(word[i:])
		if !isAlphaNum(r) {
			if segStart >= 0 {
				refAppendCaseSegments(&out, word, word[segStart:i])
				segStart = -1
			}
		} else if segStart < 0 {
			segStart = i
		}
		i += size
	}
	return out
}

func refAppendCaseSegments(out *[]string, whole, segment string) {
	if segment == "" {
		return
	}
	start := 0
	prev, size := utf8.DecodeRuneInString(segment)
	for i := size; i < len(segment); {
		ch, csize := utf8.DecodeRuneInString(segment[i:])
		split := false
		if unicode.IsUpper(ch) {
			if unicode.IsLower(prev) || unicode.IsNumber(prev) {
				split = true
			} else if unicode.IsUpper(prev) && i+csize < len(segment) {
				nextRune, _ := utf8.DecodeRuneInString(segment[i+csize:])
				if unicode.IsLower(nextRune) {
					split = true
				}
			}
		}
		if split {
			part := segment[start:i]
			if part != "" && part != whole {
				*out = append(*out, part)
			}
			start = i
		}
		prev = ch
		i += csize
	}
	if start < len(segment) {
		tail := segment[start:]
		if tail != "" && tail != whole {
			*out = append(*out, tail)
		}
	}
}

func refSegmentHangulCompound(word string) []string {
	runes := []rune(word)
	n := len(runes)
	if n < 4 || koreanAtomic[word] {
		return nil
	}
	for _, r := range runes {
		if !isHangul(r) {
			return nil
		}
	}
	best := make([]dpCell, n+1)
	best[0] = dpCell{valid: true}

	for i := range n {
		if !best[i].valid {
			continue
		}
		cur := best[i]
		for length := 2; length <= 5 && i+length <= n; length++ {
			piece := string(runes[i : i+length])
			if koreanLexicon[piece] {
				cand := dpCell{
					valid:   true,
					segs:    cur.segs + 1,
					stems:   cur.stems + 1,
					prev:    i,
					hasStem: true,
					stem:    piece,
				}
				dst := best[i+length]
				if !dst.valid || cand.segs < dst.segs || (cand.segs == dst.segs && cand.stems < dst.stems) {
					best[i+length] = cand
				}
			}
		}
		if i > 0 && i+1 < n && cur.hasStem && koreanGlue[runes[i]] {
			cand := dpCell{
				valid:   true,
				segs:    cur.segs + 1,
				stems:   cur.stems,
				prev:    i,
				hasStem: false,
			}
			dst := best[i+1]
			if !dst.valid || cand.segs < dst.segs || (cand.segs == dst.segs && cand.stems < dst.stems) {
				best[i+1] = cand
			}
		}
	}
	if !best[n].valid {
		return nil
	}
	var out []string
	for at := n; at > 0; {
		c := best[at]
		if c.hasStem {
			out = append(out, c.stem)
		}
		at = c.prev
	}
	if len(out) < 2 {
		return nil
	}
	for l, r := 0, len(out)-1; l < r; l, r = l+1, r-1 {
		out[l], out[r] = out[r], out[l]
	}
	return out
}

func refKoreanExpansions(word string) []string {
	if direct := koreanCompounds[word]; len(direct) > 0 {
		out := make([]string, len(direct))
		copy(out, direct)
		return out
	}
	if seg := refSegmentHangulCompound(word); len(seg) > 0 {
		return seg
	}
	if !isKnownStem(word) && word != "" {
		lastRune, _ := utf8.DecodeLastRuneInString(word)
		if isHangul(lastRune) {
			for _, particle := range koreanParticles {
				cand, ok := strings.CutSuffix(word, particle)
				if !ok {
					continue
				}
				if utf8.RuneCountInString(cand) < 2 || !isAllHangul(cand) {
					continue
				}
				seg := refSegmentHangulCompound(cand)
				if !isKnownStem(cand) && len(seg) == 0 {
					continue
				}
				out := []string{cand}
				if parts := koreanCompounds[cand]; len(parts) > 0 {
					out = append(out, parts...)
				} else if len(seg) > 0 {
					out = append(out, seg...)
				}
				return out
			}
		}
	}
	return nil
}

func refAnalyzeText(e *Engine, text string, opts AnalyzeOptions) AnalyzedTokens {
	var terms []string
	for _, word := range refWords(text) {
		lower := strings.ToLower(word)
		terms = append(terms, lower)
		if opts.SplitIdentifiers {
			for _, comp := range refIdentifierComponents(word) {
				cl := strings.ToLower(comp)
				if cl != "" && cl != lower {
					terms = append(terms, cl)
				}
			}
			for _, exp := range refKoreanExpansions(lower) {
				if exp != "" && exp != lower {
					terms = append(terms, exp)
				}
			}
		}
	}
	if e != nil && e.kodic != nil && e.profile != ProfileBuiltin {
		morphemes := e.kodic.Segment(text)
		terms = append(terms, kodicTerms(morphemes, e.profile)...)
	}
	var grams []string
	if opts.CharNgrams {
		grams = refGenerateCharNgrams(text)
	}
	if terms == nil {
		terms = []string{}
	}
	if grams == nil {
		grams = []string{}
	}
	return AnalyzedTokens{
		Terms:      terms,
		CharNgrams: grams,
	}
}

func refEmbedText(e *Engine, text string) [EmbeddingDim]float32 {
	var vec [EmbeddingDim]float32
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return vec
	}
	analyzed := refAnalyzeText(e, trimmed, DefaultAnalyzeOptions())
	syn := e.Synonyms()
	for _, term := range analyzed.Terms {
		addEmbeddingFeature(&vec, term, 1.0)
		if canon, ok := syn.Canonical(term); ok {
			addEmbeddingFeature(&vec, "syn:"+canon, 1.3)
		}
	}
	for _, gram := range analyzed.CharNgrams {
		if utf8.RuneCountInString(gram) >= 3 {
			addEmbeddingFeature(&vec, "g:"+gram, 0.35)
		}
	}
	var sumSq float64
	for _, v := range vec {
		sumSq += float64(v) * float64(v)
	}
	norm := float32(math.Sqrt(sumSq))
	if norm > 0 {
		for i := range vec {
			vec[i] /= norm
		}
	}
	return vec
}

var streamEquivSamples = []string{
	"",
	"   ",
	"writeX LoadX read_y cache::LookupRecord ORA-00904 HTTP/2 v1.2.3 rotateToken",
	"안전한 세대전환절차 안내 은행은 대출을 금리의 계좌잔액조회 여신 심사 기준을 조기경보모형 폐쇄망배포 원문저장소 장애복구 검색 결과",
	"MixedCASE ÀÉÎõü ΣΑΣ İstanbul ǅungla ＡＢＣ１２３ ℃ Ⅻ ½ ２０２６년",
	"emoji 😀😀 a😀b 가😀나 \xff\xfe broken \xed\xa0\x80 utf8",
	"func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { return nil }",
	"a b c ab abc abcd 가 가나 가나다 가나다라 가나다라마바사아자차카타파하",
	"XMLHttpRequest getHTTPResponseCode parseJSON2Struct ABCDef 123abc abc123DEF",
}

func randomAnalyzerText(rng *rand.Rand) string {
	pieces := []string{"a", "Z", "_", "-", "/", ".", ":", "::", " ", "\n", "0", "9", "가", "힣", "은", "을", "및", "계좌", "잔액", "조회",
		"Σ", "ß", "İ", "😀", "\xff", "camelCase", "HTTPServer", "ORA-", "v1.", "x/2", "세대전환", "폐쇄망", "배포", "저장소", "ǅ", "Ⅻ"}
	var b strings.Builder
	n := rng.Intn(40)
	for range n {
		b.WriteString(pieces[rng.Intn(len(pieces))])
	}
	return b.String()
}

func TestStreamingAnalyzerMatchesReference(t *testing.T) {
	eng := NewBuiltinEngine()
	rng := rand.New(rand.NewSource(7))
	samples := append([]string(nil), streamEquivSamples...)
	for range 5000 {
		samples = append(samples, randomAnalyzerText(rng))
	}
	for _, text := range samples {
		if got, want := GenerateCharNgrams(text), refGenerateCharNgrams(text); !reflect.DeepEqual(got, want) {
			t.Fatalf("GenerateCharNgrams(%q)\n got %q\nwant %q", text, got, want)
		}
		if got, want := WordSpans(text), refWordSpans(text); !reflect.DeepEqual(got, want) {
			t.Fatalf("WordSpans(%q)\n got %v\nwant %v", text, got, want)
		}
		if got, want := Words(text), refWords(text); !reflect.DeepEqual(got, want) {
			t.Fatalf("Words(%q)\n got %q\nwant %q", text, got, want)
		}
		for _, w := range refWords(text) {
			if got, want := IdentifierComponents(w), refIdentifierComponents(w); !reflect.DeepEqual(got, want) {
				t.Fatalf("IdentifierComponents(%q)\n got %q\nwant %q", w, got, want)
			}
			lw := strings.ToLower(w)
			if got, want := KoreanExpansions(lw), refKoreanExpansions(lw); !reflect.DeepEqual(got, want) {
				t.Fatalf("KoreanExpansions(%q)\n got %q\nwant %q", lw, got, want)
			}
		}
		for _, opts := range []AnalyzeOptions{{}, {SplitIdentifiers: true}, {CharNgrams: true}, DefaultAnalyzeOptions()} {
			if got, want := eng.AnalyzeText(text, opts), refAnalyzeText(eng, text, opts); !reflect.DeepEqual(got, want) {
				t.Fatalf("AnalyzeText(%q, %+v)\n got %q\nwant %q", text, opts, got, want)
			}
		}
		if got, want := eng.EmbedText(text), refEmbedText(eng, text); got != want {
			t.Fatalf("EmbedText(%q) differs", text)
		}
		all := refGenerateCharNgrams(text)
		for _, limit := range []int{1, 2, 3, 7} {
			var got []string
			n := ForEachCharNgram(text, limit, func(g []byte) { got = append(got, string(g)) })
			want := all
			if len(want) > limit {
				want = want[:limit]
			}
			if n != len(got) || !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
				t.Fatalf("ForEachCharNgram(%q, %d) = %q, want %q", text, limit, got, want)
			}
		}
	}
}
