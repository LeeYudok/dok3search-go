package analyzer

import "strings"

// englishPhrasing holds English words that only phrase a question.
var englishPhrasing = toSet(strings.Fields(`a an and are as at be been by can could do does did doing for from get had has have how i if in into is it its
me my of on or our should so some that the their them then there these they this those to us using use want was we what when where which while who why will with without would you your
way make sure need`))

// IsEnglishPhrasing reports whether a lower-case word only phrases a question.
func IsEnglishPhrasing(w string) bool { return englishPhrasing[w] }

// EnglishForms returns other inflections of an English word.
func EnglishForms(w string) []string {
	if len(w) < 4 {
		return nil
	}
	for i := 0; i < len(w); i++ {
		if w[i] < 'a' || w[i] > 'z' {
			return nil
		}
	}
	stems := []string{w}
	cut := func(suffix string, add ...string) bool {
		st, ok := strings.CutSuffix(w, suffix)
		if !ok || len(st) < 3 {
			return false
		}
		for _, a := range add {
			stems = append(stems, st+a)
		}
		if n := len(st); n > 3 && st[n-1] == st[n-2] && (suffix == "ing" || suffix == "ed") {
			stems = append(stems, st[:n-1])
		}
		return true
	}
	switch {
	case cut("ies", "y", "ie"):
	case cut("ing", "", "e"):
	case cut("ied", "y"):
	case cut("ed", "", "e"):
	case strings.HasSuffix(w, "ss") || strings.HasSuffix(w, "us") || strings.HasSuffix(w, "is"):
	case cut("es", "", "e"):
	case cut("s", ""):
	}
	var out []string
	add := func(f string) {
		if f != w {
			for _, o := range out {
				if o == f {
					return
				}
			}
			out = append(out, f)
		}
	}
	for _, st := range stems {
		n := len(st)
		add(st)
		switch {
		case strings.HasSuffix(st, "ing") || strings.HasSuffix(st, "ed"):
		case strings.HasSuffix(st, "e"):
			add(st + "s")
			add(st + "d")
			add(st[:n-1] + "ing")
		case strings.HasSuffix(st, "y") && n > 3:
			add(st[:n-1] + "ies")
			add(st[:n-1] + "ied")
			add(st + "ing")
			add(st + "s")
		default:
			add(st + "s")
			add(st + "es")
			add(st + "ed")
			add(st + "ing")
			c := st[n-1:]
			add(st + c + "ing")
			add(st + c + "ed")
		}
	}
	return out
}
