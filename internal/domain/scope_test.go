package domain

import (
	"slices"
	"testing"
)

func scopeDocs(tags ...string) []Document {
	docs := make([]Document, 0, len(tags))
	for _, tag := range tags {
		docs = append(docs, Document{ID: tag, Tag: tag, Tags: []string{tag}, AclScope: PublicScope()})
	}
	return docs
}

func TestAutoScopeResolve(t *testing.T) {
	tags := NewProductTags(scopeDocs("java8", "java11", "java25", "tomcat9", "postgresql-18-docs", "python3.14", "nginx", "node26"), AnonymousPublic())
	cases := []struct {
		query, tag, rest string
		status           AutoScopeStatus
	}{
		{"JDK 8 Optional", "java8", "Optional", AutoScopeApplied},
		{"JDK8에서 Optional", "java8", "Optional", AutoScopeApplied},
		{"Optional (Java SE 11)", "java11", "Optional ( )", AutoScopeApplied},
		{"jdk 1.8 Optional", "java8", "Optional", AutoScopeApplied},
		{"JDK 8u504 Optional", "java8", "Optional", AutoScopeApplied},
		{"Java 8 버전에서 Optional", "java8", "Optional", AutoScopeApplied},
		{"Postgres 18.7 VACUUM", "postgresql-18-docs", "VACUUM", AutoScopeApplied},
		{"Tomcat 9.0 rewrite", "tomcat9", "rewrite", AutoScopeApplied},
		{"Node.js 26 stream", "node26", "stream", AutoScopeApplied},
		{"JDK 8 Java 8 Optional", "java8", "Optional", AutoScopeApplied},
		{`JDK 8 "Java 11" Optional`, "java8", `"Java 11" Optional`, AutoScopeApplied},

		{"Java Optional", "", "", AutoScopeNoVersion},
		{"JDK 17 Optional", "", "", AutoScopeUnknownVersion},
		{"Python 3 TaskGroup", "", "", AutoScopeUnknownVersion},
		{"JDK 8 11 Optional", "", "", AutoScopeAmbiguous},
		{"JDK 8 404 error", "java8", "404 error", AutoScopeApplied},
		{"JDK 8과 11 Optional", "", "", AutoScopeAmbiguous},
		{"JDK 8, 25 Optional", "", "", AutoScopeAmbiguous},
		{"JDK 8~11 Optional", "", "", AutoScopeAmbiguous},
		{"JDK 8 이상 Optional", "", "", AutoScopeAmbiguous},
		{"JDK 8 JDK 17 Optional", "", "", AutoScopeAmbiguous},
		{"Tomcat 9 JDK 8 loader", "", "", AutoScopeAmbiguous},
		{"Tomcat 9개 배포", "", "", AutoScopeNone},
		{"java 8080 port", "", "", AutoScopeUnknownVersion},
		{"java8-tools jar", "", "", AutoScopeNone},
		{"com.java8 jar", "", "", AutoScopeNone},
		{"JDK 8", "", "", AutoScopeNone},
		{`"JDK 8" release`, "", "", AutoScopeNone},
		{"nginx proxy_pass", "", "", AutoScopeNone},
		{"", "", "", AutoScopeNone},
	}
	for _, c := range cases {
		got := tags.Resolve(c.query)
		if got.Status != c.status || got.Tag != c.tag || got.Query != c.rest {
			t.Errorf("%q = %+v, want %s %q %q", c.query, got, c.status, c.tag, c.rest)
		}
		if got.Candidates == nil {
			t.Errorf("%q: candidates must serialize as []", c.query)
		}
	}
	if got := tags.Resolve("Java Optional").Candidates; !slices.Equal(got, []string{"java11", "java25", "java8"}) {
		t.Errorf("candidates = %v", got)
	}
}

func TestProductTagsHideForbiddenDocuments(t *testing.T) {
	ops, err := TryInternalScope("ops")
	if err != nil {
		t.Fatal(err)
	}
	docs := scopeDocs("java8", "java11")
	docs[1].AclScope = ops
	tags := NewProductTags(docs, AnonymousPublic())
	got := tags.Resolve("JDK 11 Optional")
	if got.Status != AutoScopeUnknownVersion || !slices.Equal(got.Candidates, []string{"java8"}) {
		t.Fatalf("hidden tag leaked: %+v", got)
	}
}
