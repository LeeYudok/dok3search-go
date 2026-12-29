package domain

const (
	// DefaultFetchMaxChars is the default page size of a fetch, in characters.
	DefaultFetchMaxChars = 16_000
	// MaxFetchAmbiguousCandidates bounds the document IDs listed when a URL
	// matches more than one document.
	MaxFetchAmbiguousCandidates = 10
)

// FetchRequest reads an indexed document by URL, page by page: the offline
// counterpart of a web fetch. URL is a document ID, a source_uri (such as
// file:///guide/install.md or api://runbook-7) or a source-relative path.
type FetchRequest struct {
	URL string `json:"url"`
	// StartIndex is the character offset to read from (0 for the first page).
	StartIndex int `json:"start_index"`
	// MaxChars is the page size; 0 means DefaultFetchMaxChars, and it is
	// capped at MaxSectionMaxChars.
	MaxChars int `json:"max_chars"`
}

// FetchResponse is one page of a fetched document.
type FetchResponse struct {
	DocumentID string  `json:"document_id"`
	RevisionID string  `json:"revision_id"`
	Title      string  `json:"title"`
	SourceURI  string  `json:"source_uri"`
	SamplePath *string `json:"sample_path"`
	Language   string  `json:"language"`
	// Format is "markdown" when Content is the document's Markdown, else "text".
	Format  string `json:"format"`
	Content string `json:"content"`
	// StartIndex, ReturnedChars and TotalChars count characters (runes).
	StartIndex    int `json:"start_index"`
	ReturnedChars int `json:"returned_chars"`
	TotalChars    int `json:"total_chars"`
	// NextStartIndex is the start_index of the next page; nil on the last page.
	NextStartIndex *int `json:"next_start_index"`
	Truncated      bool `json:"truncated"`
	// Sections is the document outline, sent with the first page only.
	Sections []SectionSummary `json:"sections"`
}
