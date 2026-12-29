package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/search"
)

// ACPRequest is the action-tagged ACP envelope.
type ACPRequest struct {
	Action     string `json:"action"`
	Query      string `json:"query,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	DocumentID string `json:"document_id,omitempty"`
	TocOnly    bool   `json:"toc_only,omitempty"`
	MaxChars   *int   `json:"max_chars,omitempty"`
	SectionID  string `json:"section_id,omitempty"`
	URL        string `json:"url,omitempty"`
	StartIndex int    `json:"start_index,omitempty"`
}

// ACPResponse is the kind-tagged ACP output.
type ACPResponse struct {
	Kind     string                      `json:"kind"`
	Search   *domain.SearchResponse      `json:"search,omitempty"`
	Document *domain.DocumentDetail      `json:"document,omitempty"`
	Section  *domain.SectionReadResponse `json:"section,omitempty"`
	Fetch    *domain.FetchResponse       `json:"fetch,omitempty"`
}

// ACPAdapter delegates ACP actions to search.Service under caller ACL.
type ACPAdapter struct {
	search *search.Service
}

// NewACPAdapter creates a stateless ACP adapter.
func NewACPAdapter(svc *search.Service) *ACPAdapter {
	return &ACPAdapter{search: svc}
}

// Handle executes one ACPRequest under principal.
func (a *ACPAdapter) Handle(principal domain.Principal, req ACPRequest) (ACPResponse, error) {
	switch req.Action {
	case "search":
		lim := req.Limit
		if lim <= 0 {
			lim = 10
		}
		sReq := domain.DefaultSearchRequest()
		sReq.Query = req.Query
		sReq.Limit = lim
		resp, err := a.search.Search(principal, sReq)
		if err != nil {
			return ACPResponse{}, err
		}
		return ACPResponse{Kind: "search", Search: &resp}, nil
	case "get_document":
		doc, err := a.search.GetDocument(principal, req.DocumentID)
		if err != nil {
			return ACPResponse{}, err
		}
		if strings.TrimSpace(doc.Body) == "" && doc.Markdown != nil {
			doc.Body = *doc.Markdown
		}
		doc.Markdown = nil
		capChars := DefaultMCPDocMaxChars
		if req.MaxChars != nil {
			capChars = *req.MaxChars
			if capChars < 1 {
				capChars = 1
			}
			if capChars > domain.MaxSectionMaxChars {
				capChars = domain.MaxSectionMaxChars
			}
		}
		if req.TocOnly {
			doc.Body = ""
		} else {
			runes := []rune(doc.Body)
			if len(runes) > capChars {
				doc.Body = string(runes[:capChars])
			}
		}
		return ACPResponse{Kind: "document", Document: &doc}, nil
	case "get_section":
		sec, err := a.search.GetSection(principal, domain.SectionReadRequest{
			DocumentID: req.DocumentID,
			SectionID:  req.SectionID,
			MaxChars:   4000,
		})
		if err != nil {
			return ACPResponse{}, err
		}
		return ACPResponse{Kind: "section", Section: &sec}, nil
	case "fetch":
		fr := domain.FetchRequest{URL: req.URL, StartIndex: req.StartIndex}
		if req.MaxChars != nil {
			fr.MaxChars = *req.MaxChars
		}
		resp, err := a.search.Fetch(principal, fr)
		if err != nil {
			return ACPResponse{}, err
		}
		return ACPResponse{Kind: "fetch", Fetch: &resp}, nil
	default:
		return ACPResponse{}, domain.NewError(domain.ErrKindInvalidInput, "unsupported ACP action: "+req.Action)
	}
}

type acpErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type acpStdioEnvelope struct {
	OK    bool          `json:"ok"`
	Data  *ACPResponse  `json:"data,omitempty"`
	Error *acpErrorBody `json:"error,omitempty"`
}

// ServeIO serves newline-delimited ACP JSON over arbitrary streams.
func (a *ACPAdapter) ServeIO(principal domain.Principal, r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, tooLarge, err := readBoundedLine(br, MaxJSONRPCLineBytes)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if tooLarge {
			if err := writeJSONLine(w, acpStdioEnvelope{
				OK:    false,
				Error: &acpErrorBody{Code: "invalid_input", Message: "ACP request line exceeds maximum byte limit"},
			}); err != nil {
				return err
			}
			continue
		}
		if !utf8.ValidString(line) {
			if err := writeJSONLine(w, acpStdioEnvelope{
				OK:    false,
				Error: &acpErrorBody{Code: "invalid_input", Message: "ACP request must be valid UTF-8"},
			}); err != nil {
				return err
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var req ACPRequest
		if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
			if err := writeJSONLine(w, acpStdioEnvelope{
				OK:    false,
				Error: &acpErrorBody{Code: "invalid_input", Message: "invalid ACP JSON: " + err.Error()},
			}); err != nil {
				return err
			}
			continue
		}
		resp, err := a.Handle(principal, req)
		if err != nil {
			code := "internal_error"
			var de *domain.Error
			if errors.As(err, &de) {
				code = de.Code()
			}
			if err := writeJSONLine(w, acpStdioEnvelope{
				OK:    false,
				Error: &acpErrorBody{Code: code, Message: err.Error()},
			}); err != nil {
				return err
			}
			continue
		}
		if err := writeJSONLine(w, acpStdioEnvelope{OK: true, Data: &resp}); err != nil {
			return err
		}
	}
}
