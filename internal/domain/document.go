package domain

const (
	// DefaultSectionMaxChars is the default character limit when reading one section.
	DefaultSectionMaxChars = 12_000
	// MaxSectionMaxChars is the upper bound for section read responses.
	MaxSectionMaxChars = 100_000
)

// DocumentSection is a full section record owned by an indexed or stored document.
type DocumentSection struct {
	SectionID string `json:"section_id"`
	Heading   string `json:"heading"`
	Anchor    string `json:"anchor"`
	Order     int    `json:"order"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
	Body      string `json:"body"`
}

// SectionSummary is lightweight section metadata exposed in document detail views.
type SectionSummary struct {
	SectionID string `json:"section_id"`
	Heading   string `json:"heading"`
	Anchor    string `json:"anchor"`
	Order     int    `json:"order"`
	LineStart int    `json:"line_start"`
	LineEnd   int    `json:"line_end"`
}

// ToSummary converts a DocumentSection to SectionSummary.
func (s DocumentSection) ToSummary() SectionSummary {
	return SectionSummary{
		SectionID: s.SectionID,
		Heading:   s.Heading,
		Anchor:    s.Anchor,
		Order:     s.Order,
		LineStart: s.LineStart,
		LineEnd:   s.LineEnd,
	}
}

// DocumentFormatLinks pairs Markdown and YAML document IDs for design entrypoints.
type DocumentFormatLinks struct {
	MarkdownID string `json:"markdown_id"`
	YamlID     string `json:"yaml_id"`
}

// Document is the canonical domain representation of an indexed knowledge document.
type Document struct {
	ID          string            `json:"id"`
	RevisionID  string            `json:"revision_id"`
	SourceID    string            `json:"source_id"`
	Source      string            `json:"source"`
	Title       string            `json:"title"`
	Summary     string            `json:"summary"`
	Category    string            `json:"category"`
	Topic       *string           `json:"topic,omitempty"`
	Tag         string            `json:"tag"`
	Tags        []string          `json:"tags"`
	Keywords    []string          `json:"keywords"`
	Language    string            `json:"language"`
	Version     string            `json:"version"`
	Date        *string           `json:"date"`
	SourceURI   string            `json:"source_uri"`
	SamplePath  *string           `json:"sample_path"`
	AclScope    AclScope          `json:"acl_scope"`
	ContentHash string            `json:"content_hash"`
	Body        string            `json:"body"`
	Markdown    *string           `json:"markdown"`
	Sections    []DocumentSection `json:"sections"`
	Assets      map[string]string `json:"assets,omitempty"`
}

// DocumentDetail is returned by GET /api/v1/documents/{id}.
type DocumentDetail struct {
	ID         string               `json:"id"`
	RevisionID string               `json:"revision_id"`
	SourceID   string               `json:"source_id"`
	Source     string               `json:"source"`
	Title      string               `json:"title"`
	Summary    string               `json:"summary"`
	Category   string               `json:"category"`
	Topic      *string              `json:"topic,omitempty"`
	Tag        string               `json:"tag"`
	Tags       []string             `json:"tags"`
	Keywords   []string             `json:"keywords"`
	Language   string               `json:"language"`
	Version    string               `json:"version"`
	Date       *string              `json:"date"`
	SourceURI  string               `json:"source_uri"`
	SamplePath *string              `json:"sample_path"`
	AclScope   AclScope             `json:"acl_scope"`
	Body       string               `json:"body"`
	Markdown   *string              `json:"markdown"`
	Sections   []SectionSummary     `json:"sections"`
	Formats    *DocumentFormatLinks `json:"formats"`
}

// ToDetail builds a DocumentDetail from Document with non-nil slices.
func (d Document) ToDetail(formats *DocumentFormatLinks) DocumentDetail {
	sections := make([]SectionSummary, len(d.Sections))
	for i, s := range d.Sections {
		sections[i] = s.ToSummary()
	}
	return DocumentDetail{
		ID:         d.ID,
		RevisionID: d.RevisionID,
		SourceID:   d.SourceID,
		Source:     d.Source,
		Title:      d.Title,
		Summary:    d.Summary,
		Category:   d.Category,
		Topic:      d.Topic,
		Tag:        d.Tag,
		Tags:       nonNilStrings(d.Tags),
		Keywords:   nonNilStrings(d.Keywords),
		Language:   d.Language,
		Version:    d.Version,
		Date:       d.Date,
		SourceURI:  d.SourceURI,
		SamplePath: d.SamplePath,
		AclScope:   d.AclScope,
		Body:       d.Body,
		Markdown:   d.Markdown,
		Sections:   sections,
		Formats:    formats,
	}
}

// ParsedDocument is the output produced by format-specific parsers.
type ParsedDocument struct {
	Title          string            `json:"title"`
	Summary        string            `json:"summary"`
	Sections       []DocumentSection `json:"sections"`
	NormalizedText string            `json:"normalized_text"`
	Markdown       string            `json:"markdown,omitempty"`
	Assets         map[string][]byte `json:"-"`
	Symbols        []string          `json:"symbols,omitempty"`
	ParseWarnings  []string          `json:"parse_warnings"`
}

// SectionReadRequest requests a bounded slice of a single section.
type SectionReadRequest struct {
	DocumentID string `json:"document_id"`
	SectionID  string `json:"section_id"`
	Cursor     *int   `json:"cursor,omitempty"`
	MaxChars   int    `json:"max_chars"`
}

// Normalized clamps MaxChars into [1, MaxSectionMaxChars] with default DefaultSectionMaxChars.
func (r SectionReadRequest) Normalized() SectionReadRequest {
	if r.MaxChars <= 0 {
		r.MaxChars = DefaultSectionMaxChars
	}
	if r.MaxChars > MaxSectionMaxChars {
		r.MaxChars = MaxSectionMaxChars
	}
	return r
}

// SectionCitation carries source citation metadata for a section slice.
type SectionCitation struct {
	SourceURI string `json:"source_uri"`
	Section   string `json:"section"`
	LineStart *int   `json:"line_start,omitempty"`
	LineEnd   *int   `json:"line_end,omitempty"`
}

// SectionReadResponse is returned by GET /api/v1/documents/{id}/sections/{sid}.
type SectionReadResponse struct {
	SourceRevision string          `json:"source_revision"`
	HeadingPath    []string        `json:"heading_path"`
	Citation       SectionCitation `json:"citation"`
	Text           string          `json:"text"`
	NextCursor     *int            `json:"next_cursor"`
	Truncated      bool            `json:"truncated"`
}

// OriginalPayload holds the verified raw bytes and download filename for a document.
type OriginalPayload struct {
	Filename string
	Bytes    []byte
}

// AssetPayload holds the verified raw bytes and filename for an extracted document asset.
type AssetPayload struct {
	Filename string
	Bytes    []byte
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
