package domain

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// AutoScopeStatus tells how the product and version in a query were used.
type AutoScopeStatus string

const (
	// AutoScopeApplied means the search was limited to Tag.
	AutoScopeApplied AutoScopeStatus = "applied"
	// AutoScopeExplicit means the caller already chose tags, a source or a path.
	AutoScopeExplicit AutoScopeStatus = "explicit_filter"
	// AutoScopeAmbiguous means several versions or a version range were named.
	AutoScopeAmbiguous AutoScopeStatus = "ambiguous"
	// AutoScopeNoVersion means a known product was named without a version.
	AutoScopeNoVersion AutoScopeStatus = "version_missing"
	// AutoScopeUnknownVersion means the named version has no registered tag.
	AutoScopeUnknownVersion AutoScopeStatus = "version_not_registered"
	// AutoScopeNone means the query names no registered product.
	AutoScopeNone AutoScopeStatus = "not_mentioned"
)

// AutoScope reports the outcome of auto_scope. Unless Status is "applied" the
// search runs exactly as if auto_scope were false.
type AutoScope struct {
	Status     AutoScopeStatus `json:"status"`
	Tag        string          `json:"tag,omitempty"`
	Query      string          `json:"query,omitempty"`
	Candidates []string        `json:"candidates"`
}

type productTag struct {
	version string
	tag     string
}

// ProductTags maps a product name to its versioned document tags.
type ProductTags struct {
	byProduct map[string][]productTag
}

var productTagPattern = regexp.MustCompile(`^([a-z][a-z.+#]*(?:[-_ ][a-z][a-z.+#]*)*?)[-_ ]?v?(\d+(?:\.\d+)*)$`)

var productAliases = map[string]string{
	"jdk": "java", "openjdk": "java", "javase": "java",
	"postgres": "postgresql", "pgsql": "postgresql",
	"node.js": "node", "nodejs": "node",
	"golang": "go",
}

func canonicalProduct(name string) string {
	name = strings.ToLower(name)
	if to, ok := productAliases[name]; ok {
		return to
	}
	return name
}

// NewProductTags collects versioned product tags (java8, postgresql-18-docs)
// from the documents principal may read. Only the primary tag and the top
// folder count: a free-form front matter tag does not define a product.
func NewProductTags(docs []Document, principal Principal) ProductTags {
	out := ProductTags{byProduct: make(map[string][]productTag)}
	seen := make(map[string]bool)
	add := func(tag string) {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag == "" || seen[tag] {
			return
		}
		seen[tag] = true
		name := strings.TrimSuffix(strings.TrimSuffix(tag, "-docs"), "-manual")
		m := productTagPattern.FindStringSubmatch(name)
		if m == nil {
			return
		}
		product := canonicalProduct(m[1])
		out.byProduct[product] = append(out.byProduct[product], productTag{version: m[2], tag: tag})
	}
	for i := range docs {
		doc := &docs[i]
		if !principal.Allows(doc.AclScope) {
			continue
		}
		add(doc.Tag)
		if doc.SamplePath == nil {
			continue
		}
		folder, _, ok := strings.Cut(strings.TrimPrefix(*doc.SamplePath, "samples/"), "/")
		if ok && slices.ContainsFunc(doc.Tags, func(t string) bool { return strings.EqualFold(t, folder) }) {
			add(folder)
		}
	}
	for _, tags := range out.byProduct {
		slices.SortFunc(tags, func(a, b productTag) int { return strings.Compare(a.tag, b.tag) })
	}
	return out
}

func (p ProductTags) candidates(product string) []string {
	out := make([]string, 0, len(p.byProduct[product]))
	for _, t := range p.byProduct[product] {
		out = append(out, t.tag)
	}
	return out
}

// match returns the tags whose version equals the asked one or is a less
// specific form of it: 18.7 matches tag 18, but 3 does not match tag 3.14.
func (p ProductTags) match(product, version string) []string {
	if product == "java" {
		if v, ok := strings.CutPrefix(version, "1."); ok {
			version = v
		}
	}
	var out []string
	for _, t := range p.byProduct[product] {
		if version == t.version || strings.HasPrefix(version, t.version+".") ||
			strings.TrimSuffix(version, ".0") == t.version {
			out = append(out, t.tag)
		}
	}
	return out
}

var (
	productWordPattern = regexp.MustCompile(`(?i)[a-z][a-z.+#]*`)
	// Text between a product and its version: "Java SE 8", "Rocky Linux 9", "JDK 버전 11".
	versionPattern = regexp.MustCompile(`(?i)^[\s_-]*(?:(?:se|linux|버전|version|ver\.?|v)[\s_-]*)?(\d+(?:\.\d+)*)(?:u\d+)?`)
	// Particles that may be glued to a version. Anything else ("8개") is a count.
	versionSuffix = regexp.MustCompile(`^\s*(?:버전|판)?(?:에서의|에서는|에서도|에서|에는|에도|으로|에|로|의|은|는|이|가|을|를|용|도)?$`)
	// A range or a further version makes the request ambiguous.
	versionRange = regexp.MustCompile(`(?i)^\s*(?:버전|판)?\s*(?:이상|이하|이후|이전|미만|초과|부터|까지|보다|[+~]|(?:과|와|이랑|하고|및|또는|이나|,|/|·|-|and|or|to|vs\.?)\s*v?\d)`)
)

var nextNumber = regexp.MustCompile(`^\s+(\d+(?:\.\d+)*)(?:\s|$)`)

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// Resolve finds the single product version named in query and returns the tag
// to search together with the query without that mention. It never guesses: a
// missing, unknown or repeated-but-different version leaves the search alone.
func (p ProductTags) Resolve(query string) AutoScope {
	res := AutoScope{Status: AutoScopeNone, Candidates: []string{}}
	type span struct{ from, to int }
	var cut []span
	var tags, bare, unknown []string
	ambiguous := false
	addAll := func(dst, src []string) []string {
		for _, s := range src {
			if !slices.Contains(dst, s) {
				dst = append(dst, s)
			}
		}
		return dst
	}

	pos := 0
	for pos < len(query) {
		// Quoted phrases are searched literally, so they never set the scope.
		if query[pos] == '"' {
			if end := strings.IndexByte(query[pos+1:], '"'); end >= 0 {
				pos += end + 2
				continue
			}
		}
		loc := productWordPattern.FindStringIndex(query[pos:])
		if loc == nil {
			break
		}
		if quote := strings.IndexByte(query[pos:], '"'); quote >= 0 && quote < loc[0] {
			if strings.IndexByte(query[pos+quote+1:], '"') >= 0 {
				pos += quote
				continue
			}
		}
		start, end := pos+loc[0], pos+loc[1]
		pos = end
		if start > 0 && (isWordByte(query[start-1]) || strings.IndexByte("./:-", query[start-1]) >= 0) {
			continue
		}
		product := canonicalProduct(strings.TrimRight(query[start:end], "."))
		if len(p.byProduct[product]) == 0 {
			continue
		}
		v := versionPattern.FindStringSubmatchIndex(query[end:])
		if v == nil {
			if end == len(query) || !isWordByte(query[end]) {
				bare = addAll(bare, p.candidates(product))
			}
			continue
		}
		version := query[end+v[2] : end+v[3]]
		stop := end + v[1]
		rest := query[stop:]
		if versionRange.MatchString(rest) {
			ambiguous = true
			bare = addAll(bare, p.candidates(product))
			pos = stop
			continue
		}
		// The particle is the Hangul run glued to the version, or a separate "버전".
		wordEnd := strings.IndexFunc(rest, func(r rune) bool { return !unicode.Is(unicode.Hangul, r) })
		if wordEnd < 0 {
			wordEnd = len(rest)
		}
		if wordEnd == 0 {
			trimmed := strings.TrimLeft(rest, " ")
			if strings.HasPrefix(trimmed, "버전") {
				wordEnd = len(rest) - len(trimmed)
				tail := strings.IndexFunc(trimmed, func(r rune) bool { return !unicode.Is(unicode.Hangul, r) })
				if tail < 0 {
					tail = len(trimmed)
				}
				wordEnd += tail
			}
		}
		if !versionSuffix.MatchString(rest[:wordEnd]) {
			continue
		}
		if after := rest[wordEnd:]; after != "" {
			next, size := utf8.DecodeRuneInString(after)
			if next == '_' || unicode.IsLetter(next) || unicode.IsDigit(next) {
				continue
			}
			if (next == '.' || next == '-' || next == '/') && len(after) > size && isWordByte(after[size]) {
				continue
			}
		}
		pos = stop + wordEnd
		// "JDK 8 11 Optional" lists versions; "JDK 8 404" does not.
		if m := nextNumber.FindStringSubmatch(query[pos:]); m != nil && len(p.match(product, m[1])) > 0 {
			ambiguous = true
			bare = addAll(bare, p.candidates(product))
			continue
		}
		found := p.match(product, version)
		if len(found) == 0 {
			unknown = addAll(unknown, p.candidates(product))
			continue
		}
		tags = addAll(tags, found)
		cut = append(cut, span{start, pos})
	}

	switch {
	case ambiguous || len(tags) > 1 || len(tags) == 1 && len(unknown) > 0:
		res.Status = AutoScopeAmbiguous
		res.Candidates = addAll(addAll(tags, unknown), bare)
	case len(unknown) > 0:
		res.Status = AutoScopeUnknownVersion
		res.Candidates = unknown
	case len(tags) == 1:
		var b strings.Builder
		from := 0
		for _, c := range cut {
			b.WriteString(query[from:c.from])
			b.WriteByte(' ')
			from = c.to
		}
		b.WriteString(query[from:])
		rest := strings.Join(strings.Fields(b.String()), " ")
		// "Java 8" alone is a search for the words, not a scope.
		if !strings.ContainsFunc(rest, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			res.Candidates = tags
			return res
		}
		res.Status = AutoScopeApplied
		res.Tag = tags[0]
		res.Query = rest
		res.Candidates = tags
	case len(bare) > 0:
		res.Status = AutoScopeNoVersion
		res.Candidates = bare
	}
	slices.Sort(res.Candidates)
	return res
}
