package analyzer

import "testing"

func FuzzReadKodicDictionary(f *testing.F) {
	f.Add([]byte("DKKODIC\x00\x01\x00\x00\x00"))
	f.Add([]byte("invalid"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		dict, err := ReadKodicDictionary(data)
		if err == nil && dict != nil {
			_ = dict.Segment("폐쇄망 검색 테스트")
		}
	})
}
