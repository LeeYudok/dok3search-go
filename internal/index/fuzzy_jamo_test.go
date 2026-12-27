package index

import "testing"

func TestHangulJamoFuzzyDistance(t *testing.T) {
	if got := jamoEditDistanceBounded("김재", "김제", 2); got != 1 {
		t.Fatalf("김재 vs 김제 = %d, want 1", got)
	}
	if got := jamoEditDistanceBounded("검색엔지", "검색엔진", 2); got != 1 {
		t.Fatalf("검색엔지 vs 검색엔진 = %d, want 1", got)
	}
	if got := jamoEditDistanceBounded("문서검색", "전혀다름", 1); got <= 1 {
		t.Fatalf("unrelated words unexpectedly matched: dist=%d", got)
	}
	if got := jamoEditDistanceBounded("ownership", "ownreship", 1); got > 1 {
		t.Fatalf("ASCII transposition failed: dist=%d", got)
	}
}
