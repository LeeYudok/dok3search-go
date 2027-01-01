package index

import (
	"encoding/binary"
	"strings"
	"unicode/utf8"
)

// editDistanceBounded computes Levenshtein distance between a and b, returning maxDist+1 early if exceeded.
func editDistanceBounded(a, b []rune, maxDist int) int {
	la, lb := len(a), len(b)
	diff := la - lb
	if diff < 0 {
		diff = -diff
	}
	if diff > maxDist {
		return maxDist + 1
	}
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}

	var prevBuf [65]int
	var currBuf [65]int
	var prev, curr []int
	if lb < len(prevBuf) {
		prev = prevBuf[:lb+1]
		curr = currBuf[:lb+1]
	} else {
		prev = make([]int, lb+1)
		curr = make([]int, lb+1)
	}
	for j := range lb + 1 {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		rowMin := curr[0]
		ra := a[i-1]
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			v := del
			if ins < v {
				v = ins
			}
			if sub < v {
				v = sub
			}
			// Damerau transposition (adjacent character swap, e.g. "ownreship" -> "ownership").
			if i > 1 && j > 1 && ra == b[j-2] && a[i-2] == b[j-1] {
				if prev2 := prev[j-1]; prev2 < v {
					// Approximate transposition cost <= 1 when adjacent swap matches.
					v = prev2
				}
			}
			curr[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > maxDist {
			return maxDist + 1
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

// decomposeHangulJamo decomposes Hangul syllables (U+AC00..U+D7A3) into
// compatibility-independent leading/vowel/trailing jamo runes so a single
// vowel or batchim typo (e.g. "김재" vs "김제", "엔지" vs "엔진") has edit
// distance 1 instead of replacing the entire syllable.
func decomposeHangulJamo(s string) []rune {
	const (
		hangulBase = 0xAC00
		hangulEnd  = 0xD7A3
		choBase    = 0x1100
		jungBase   = 0x1161
		jongBase   = 0x11A7
	)
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r >= hangulBase && r <= hangulEnd {
			idx := r - hangulBase
			cho := idx / (21 * 28)
			jung := (idx % (21 * 28)) / 28
			jong := idx % 28
			out = append(out, rune(choBase+cho), rune(jungBase+jung))
			if jong != 0 {
				out = append(out, rune(jongBase+jong))
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

func hasHangul(s string) bool {
	for _, r := range s {
		if r >= 0xAC00 && r <= 0xD7A3 {
			return true
		}
	}
	return false
}

// jamoEditDistanceBounded computes bounded Levenshtein distance using Hangul
// jamo decomposition when either string contains Hangul syllables.
func jamoEditDistanceBounded(a, b string, maxDist int) int {
	if hasHangul(a) || hasHangul(b) {
		return editDistanceBounded(decomposeHangulJamo(a), decomposeHangulJamo(b), maxDist)
	}
	return editDistanceBounded([]rune(a), []rune(b), maxDist)
}

// fuzzyLookupTerms scans the sorted flat dictionary in field for terms within Levenshtein distance <= maxDist.
func (s *segPart) fuzzyLookupTerms(field int, target string, maxDist, maxMatches int) []string {
	fm := s.fields[field]
	if fm.dictCount == 0 || len(target) < 4 || maxDist <= 0 || maxMatches <= 0 {
		return nil
	}
	targetIsHangul := hasHangul(target)
	targetRunes := []rune(target)
	wantRunes := len(targetRunes)
	if !targetIsHangul && wantRunes < 4 {
		return nil
	}
	if targetIsHangul && wantRunes < 2 {
		return nil
	}
	var targetJamo []rune
	if targetIsHangul {
		targetJamo = decomposeHangulJamo(target)
	}

	data := s.segData
	live := func(eOff uint32) bool {
		next := binary.LittleEndian.Uint32(data[eOff+dictEntrySize+12:])
		return s.liveTerm(data[fm.postOff+binary.LittleEndian.Uint32(data[eOff+12:]) : fm.postOff+next])
	}
	dictBase := fm.dictOff
	termBase := fm.termOff

	// Jump via binary search to the first term starting with target's first byte.
	firstByte := target[0]
	lo := uint32(0)
	hi := fm.dictCount
	for lo < hi {
		mid := lo + (hi-lo)/2
		eOff := dictBase + mid*dictEntrySize
		tOff := binary.LittleEndian.Uint32(data[eOff : eOff+4])
		tLen := binary.LittleEndian.Uint16(data[eOff+4 : eOff+6])
		if tLen == 0 || data[termBase+tOff] < firstByte {
			lo = mid + 1
		} else {
			hi = mid
		}
	}

	var matches []string
	maxByteDelta := maxDist * 3
	for idx := lo; idx < fm.dictCount && len(matches) < maxMatches; idx++ {
		eOff := dictBase + idx*dictEntrySize
		tOff := binary.LittleEndian.Uint32(data[eOff : eOff+4])
		tLen := int(binary.LittleEndian.Uint16(data[eOff+4 : eOff+6]))
		if tLen == 0 {
			continue
		}
		tBytes := data[termBase+tOff : termBase+tOff+uint32(tLen)]
		if tBytes[0] != firstByte {
			break
		}
		byteDiff := tLen - len(target)
		if byteDiff < 0 {
			byteDiff = -byteDiff
		}
		if byteDiff > maxByteDelta {
			continue
		}
		if utf8.RuneCount(tBytes) < wantRunes-maxDist || utf8.RuneCount(tBytes) > wantRunes+maxDist {
			continue
		}
		candStr := string(tBytes)
		if candStr == target {
			continue
		}
		if targetIsHangul {
			if editDistanceBounded(targetJamo, decomposeHangulJamo(candStr), maxDist) <= maxDist && live(eOff) {
				matches = append(matches, candStr)
			}
			continue
		}
		if editDistanceBounded(targetRunes, []rune(candStr), maxDist) <= maxDist && live(eOff) {
			matches = append(matches, candStr)
		}
	}
	return matches
}

func normalizePhraseText(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

func (s *Snapshot) matchesPhrases(bc *bodyBlockCache, docID uint32, doc *StoredDoc, phrases []string) bool {
	if len(phrases) == 0 {
		return true
	}
	quickHaystack := normalizePhraseText(quickText(doc))
	var fullHaystack string
	loadedFull := false
	for _, rawPhrase := range phrases {
		p := normalizePhraseText(rawPhrase)
		if p == "" {
			continue
		}
		if strings.Contains(quickHaystack, p) {
			continue
		}
		if !loadedFull {
			body := s.loadDocBodyCached(bc, docID)
			fullHaystack = normalizePhraseText(body)
			loadedFull = true
		}
		if !strings.Contains(fullHaystack, p) {
			return false
		}
	}
	return true
}
