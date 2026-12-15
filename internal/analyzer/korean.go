package analyzer

import (
	"strings"
	"unicode/utf8"
)

var koreanParticles = []string{
	"입니다", "에서", "에게", "으로", "부터", "까지", "처럼", "보다", "이다",
	"은", "는", "이", "가", "을", "를", "에", "로", "와", "과", "의", "도", "만",
}

var koreanCompounds = map[string][]string{
	"계좌잔액조회": {"계좌", "잔액", "조회"},
	"거래내역조회": {"거래", "내역", "조회"},
	"여신심사기준": {"여신", "심사", "기준"},
	"조기경보모형": {"조기", "경보", "모형"},
	"신용평가모형": {"신용", "평가", "모형"},
	"폐쇄망배포":  {"폐쇄망", "배포"},
	"세대전환":   {"세대", "전환"},
	"장애복구":   {"장애", "복구"},
	"변경저널":   {"변경", "저널"},
	"원문저장소":  {"원문", "저장소"},
	"권한범위":   {"권한", "범위"},
	"검색결과":   {"검색", "결과"},
	"색인생성":   {"색인", "생성"},
}

var koreanKnownStems = map[string]bool{
	"계좌": true, "잔액": true, "조회": true, "계좌조회": true,
	"거래": true, "내역": true, "거래내역": true, "여신": true,
	"심사": true, "기준": true, "조기": true, "경보": true,
	"모형": true, "신용": true, "평가": true, "고객": true,
	"은행": true, "입금": true, "출금": true, "예금": true,
	"대출": true, "금리": true, "폐쇄망": true, "배포": true,
	"세대": true, "전환": true, "장애": true, "복구": true,
	"변경": true, "저널": true, "원문": true, "저장소": true,
	"권한": true, "범위": true, "검색": true, "결과": true,
	"색인": true, "생성": true, "문서": true, "인덱스": true,
	"서버": true, "코드": true, "테스트": true, "데이터": true,
	"데이터베이스": true,
}

var koreanLexicon = map[string]bool{
	"설계": true, "검토": true, "보완": true, "결과": true, "범위": true, "결론": true,
	"데이터": true, "정합성": true, "보안": true, "원자적": true, "트랜잭션": true, "부재": true,
	"변경": true, "삭제": true, "누락": true, "접근": true, "제어": true, "색인": true,
	"문서": true, "캐시": true, "불일치": true, "도구": true, "출력": true, "신뢰": true,
	"경계": true, "제품": true, "완성도": true, "품질": true, "검색": true, "점수": true,
	"과잉": true, "일치": true, "교재": true, "원문": true, "보존": true, "경로": true,
	"프로토콜": true, "혼동": true, "워크스페이스": true, "인터페이스": true, "우선": true, "개발": true,
	"원칙": true, "오류": true, "코드": true, "계약": true, "단계": true, "산출물": true,
	"의존성": true, "방향": true, "인덱스": true, "세대": true, "전환": true, "롤백": true,
	"폐쇄망": true, "자료": true, "반입": true, "기준": true, "워커": true, "실행": true,
	"가이드": true, "증분": true, "점검": true, "요청": true, "예시": true, "가시성": true,
	"권한": true, "분류": true, "테스트": true, "설정": true, "서비스": true, "상태": true,
	"승인": true, "수집": true, "오프라인": true, "배포": true, "파일": true, "검증": true,
	"스냅샷": true, "기간": true, "관리": true, "한글": true, "검색어": true, "분석": true,
	"복합어": true, "실패": true, "작업": true, "재시도": true, "섹션": true, "조회": true,
	"응답": true, "내부": true, "출처": true, "등록": true, "운영": true, "매뉴얼": true,
	"자체": true, "개요": true, "환경": true, "변수": true, "기동": true, "모드": true,
	"폴더": true, "규칙": true, "준비": true, "연동": true, "열람": true, "영속": true,
	"디렉터리": true, "스키마": true, "버전": true, "재색인": true, "백업": true, "복구": true,
	"장애": true, "진단": true, "아키텍처": true, "구조": true, "구성": true, "구현": true,
	"규격": true, "명세": true, "요약": true, "목차": true, "본문": true, "항목": true,
	"절차": true, "방식": true, "방법": true, "정책": true, "지침": true, "규정": true,
	"목록": true, "카테고리": true, "필터": true, "조건": true, "예제": true, "샘플": true,
	"화면": true, "에러": true, "경고": true, "차단": true, "허용": true, "확인": true,
	"비교": true, "대조": true, "성능": true, "부하": true, "사용자": true, "관리자": true,
	"계정": true, "인증": true, "토큰": true, "외부": true, "공개": true, "네트워크": true,
	"컨테이너": true, "설치": true, "번들": true, "패키지": true, "체크섬": true, "무결성": true,
	"활성": true, "활성화": true, "퇴역": true, "커넥터": true, "어댑터": true, "파서": true,
	"형태소": true, "분석기": true, "사전": true, "질의": true, "질의어": true, "키워드": true,
	"태그": true, "심볼": true, "식별자": true, "함수": true, "모듈": true, "크레이트": true,
	"라이선스": true, "저작권": true, "저장소": true, "브랜치": true, "커밋": true, "이슈": true,
	"에이전트": true, "일관성": true, "커서": true, "페이지": true, "쿼리": true, "테이블": true,
	"저널": true, "추가": true, "수정": true, "초기화": true, "자동": true, "수동": true,
	"주기": true, "이력": true, "감사": true, "로그": true, "표준": true, "입력": true,
	"호출": true, "연결": true, "통합": true, "분리": true, "격리": true, "보호": true,
	"누출": true, "방지": true, "해결": true, "대응": true, "조치": true, "적용": true,
	"유지": true, "보장": true, "지원": true, "제공": true, "포함": true, "제외": true,
	"중복": true, "충돌": true, "호환": true, "기반": true, "대상": true, "전체": true,
	"기본": true, "필수": true, "선택": true, "최대": true, "최소": true, "단위": true,
	"문자": true, "한국어": true, "국문": true, "영문": true, "영어": true, "계좌": true,
	"잔액": true, "거래": true, "내역": true, "여신": true, "심사": true, "조기": true,
	"경보": true, "모형": true, "신용": true, "평가": true, "고객": true, "은행": true,
	"입금": true, "출금": true, "예금": true, "대출": true, "금리": true, "생성": true,
}

var koreanAtomic = map[string]bool{
	"계좌조회":   true,
	"거래내역":   true,
	"데이터베이스": true,
}

var koreanGlue = map[rune]bool{
	'및': true, '와': true, '과': true, '의': true, '에': true,
	'로': true, '별': true, '용': true, '간': true,
}

func isHangul(r rune) bool {
	return r >= '가' && r <= '힣'
}

func isAllHangul(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !isHangul(r) {
			return false
		}
	}
	return true
}

func isKnownStem(word string) bool {
	if len(koreanCompounds[word]) > 0 {
		return true
	}
	return koreanKnownStems[word]
}

type dpCell struct {
	valid   bool
	segs    int
	stems   int
	prev    int
	hasStem bool
	stem    string
}

func segmentHangulCompound(word string) []string {
	// Hangul syllables (U+AC00..U+D7A3) are always 3 bytes in UTF-8, so an
	// all-Hangul word is sliced by byte offsets instead of a []rune copy.
	if len(word) < 4*3 || len(word)%3 != 0 || !isAllHangul(word) || koreanAtomic[word] {
		return nil
	}
	n := len(word) / 3
	var stack [24]dpCell
	var best []dpCell
	if n+1 <= len(stack) {
		best = stack[:n+1]
	} else {
		best = make([]dpCell, n+1)
	}
	best[0] = dpCell{valid: true}

	for i := range n {
		if !best[i].valid {
			continue
		}
		cur := best[i]
		for length := 2; length <= 5 && i+length <= n; length++ {
			piece := word[i*3 : (i+length)*3]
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
		if i > 0 && i+1 < n && cur.hasStem && koreanGlue[hangulAt(word, i)] {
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

func hangulAt(word string, i int) rune {
	r, _ := utf8.DecodeRuneInString(word[i*3:])
	return r
}

// forEachKoreanExpansion streams KoreanExpansions(word) without copying the
// shared compound table entries.
func forEachKoreanExpansion(word string, emit func(exp string)) {
	if direct := koreanCompounds[word]; len(direct) > 0 {
		for _, d := range direct {
			emit(d)
		}
		return
	}
	if word == "" || word[len(word)-1] < utf8.RuneSelf {
		// No compound entry and a non-Hangul tail: KoreanExpansions is nil
		// unless the DP segmenter fires, which needs an all-Hangul word.
		return
	}
	for _, exp := range KoreanExpansions(word) {
		emit(exp)
	}
}

// KoreanExpansions returns stemmed and compound-segmented tokens for a Korean word.
func KoreanExpansions(word string) []string {
	if direct := koreanCompounds[word]; len(direct) > 0 {
		out := make([]string, len(direct))
		copy(out, direct)
		return out
	}
	if seg := segmentHangulCompound(word); len(seg) > 0 {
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
				seg := segmentHangulCompound(cand)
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
