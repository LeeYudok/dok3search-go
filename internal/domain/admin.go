package domain

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// MaxClassificationTerms limits tags and keywords per document.
	MaxClassificationTerms = 12
	// MaxClassificationSummaryChars limits classification summary length.
	MaxClassificationSummaryChars = 500
	// MaxSourceIDLen limits source identifier byte length.
	MaxSourceIDLen = 64
)

var allowedClassificationCategories = []string{"guide", "manual", "code", "policy", "design"}

// IndexJobMode selects incremental vs full indexing.
type IndexJobMode string

const (
	IndexJobIncremental IndexJobMode = "incremental"
	IndexJobFull        IndexJobMode = "full"
)

// IndexJobState tracks job execution lifecycle.
type IndexJobState string

const (
	IndexJobPending   IndexJobState = "pending"
	IndexJobRunning   IndexJobState = "running"
	IndexJobSucceeded IndexJobState = "succeeded"
	IndexJobFailed    IndexJobState = "failed"
)

// IndexJobRecord is a durable audit record for an indexing run.
type IndexJobRecord struct {
	JobID            string        `json:"job_id"`
	SourceID         *string       `json:"source_id"`
	Trigger          string        `json:"trigger"`
	Mode             IndexJobMode  `json:"mode"`
	State            IndexJobState `json:"state"`
	StartedAtMs      uint64        `json:"started_at_ms"`
	FinishedAtMs     *uint64       `json:"finished_at_ms"`
	IndexedDocuments int           `json:"indexed_documents"`
	Rebuilt          bool          `json:"rebuilt"`
	ActiveGeneration *string       `json:"active_generation"`
	ActiveEpoch      uint64        `json:"active_epoch"`
	SkippedFiles     []string      `json:"skipped_files"`
	Error            *string       `json:"error"`
}

// TriggerIndexJobRequest is the payload for POST /api/v1/index/jobs.
type TriggerIndexJobRequest struct {
	SourceID *string      `json:"source_id,omitempty"`
	Mode     IndexJobMode `json:"mode,omitempty"`
}

// IndexJobListResponse is returned by GET /api/v1/index/jobs.
type IndexJobListResponse struct {
	Jobs                []IndexJobRecord `json:"jobs"`
	ActiveGeneration    *string          `json:"active_generation"`
	ActiveEpoch         uint64           `json:"active_epoch"`
	RefreshIntervalSecs *uint64          `json:"refresh_interval_secs"`
}

// ClassificationSource identifies how a document's classification was produced.
type ClassificationSource string

const (
	ClassificationRule   ClassificationSource = "rule"
	ClassificationManual ClassificationSource = "manual"
	ClassificationAgent  ClassificationSource = "agent"
)

// DocumentClassification stores classification metadata separately from original bytes.
type DocumentClassification struct {
	DocumentID   string               `json:"document_id"`
	Summary      string               `json:"summary"`
	Category     string               `json:"category"`
	Tags         []string             `json:"tags"`
	Keywords     []string             `json:"keywords"`
	Source       ClassificationSource `json:"source"`
	ManualLocked bool                 `json:"manual_locked"`
	UpdatedAtMs  uint64               `json:"updated_at_ms"`
	ContentHash  string               `json:"content_hash"`
}

// UpdateClassificationRequest is the payload for PATCH /api/v1/documents/{id}/classification.
type UpdateClassificationRequest struct {
	Summary     *string   `json:"summary,omitempty"`
	Category    *string   `json:"category,omitempty"`
	Tags        *[]string `json:"tags,omitempty"`
	Keywords    *[]string `json:"keywords,omitempty"`
	ResetToRule bool      `json:"reset_to_rule,omitempty"`
}

// ValidateClassificationCategory validates and lowercases a category.
func ValidateClassificationCategory(raw string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if slices.Contains(allowedClassificationCategories, norm) {
		return norm, nil
	}
	return "", NewError(ErrKindInvalidInput, fmt.Sprintf("unsupported classification category %q (allowed: %s)", strings.TrimSpace(raw), strings.Join(allowedClassificationCategories, ", ")))
}

// ValidateClassificationSummary trims and validates summary rune length.
func ValidateClassificationSummary(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if utf8.RuneCountInString(trimmed) > MaxClassificationSummaryChars {
		return "", NewError(ErrKindInvalidInput, fmt.Sprintf("classification summary exceeds %d characters", MaxClassificationSummaryChars))
	}
	return trimmed, nil
}

// NormalizeClassificationTerms trims, deduplicates case-insensitively, and enforces max count.
func NormalizeClassificationTerms(fieldName string, items []string) ([]string, error) {
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		dup := false
		for _, existing := range out {
			if strings.EqualFold(existing, trimmed) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, trimmed)
		}
	}
	if len(out) > MaxClassificationTerms {
		return nil, NewError(ErrKindInvalidInput, fmt.Sprintf("classification %s exceeds maximum of %d items", fieldName, MaxClassificationTerms))
	}
	return out, nil
}

// SourceKind identifies a registered source backend.
type SourceKind string

const (
	SourceLocalDir SourceKind = "local_dir"
	SourceSqlite   SourceKind = "sqlite"
	SourcePostgres SourceKind = "postgres"
	SourceMysql    SourceKind = "mysql"
)

// RelationalSourceOptions configures read-only SQLite/PostgreSQL/MySQL sources.
// Only dsn_env (environment variable name) is stored; raw DSNs are never persisted.
type RelationalSourceOptions struct {
	DsnEnv          string `json:"dsn_env,omitempty"`
	ConnectionLabel string `json:"connection_label,omitempty"`
	SelectQuery     string `json:"select_query"`
	IDColumn        string `json:"id_column"`
	TitleColumn     string `json:"title_column"`
	BodyColumn      string `json:"body_column"`
	SummaryColumn   string `json:"summary_column,omitempty"`
	CursorMode      string `json:"cursor_mode"`
	CursorColumn    string `json:"cursor_column"`
	TombstoneMode   string `json:"tombstone_mode,omitempty"`
	TombstoneColumn string `json:"tombstone_column,omitempty"`
	BatchLimit      int    `json:"batch_limit,omitempty"`
}

// RegisteredSource is a durable source definition.
type RegisteredSource struct {
	AclScope        *AclScope                `json:"acl_scope,omitempty"`
	SourceID        string                   `json:"source_id"`
	Label           string                   `json:"label"`
	Path            string                   `json:"path"`
	Kind            SourceKind               `json:"kind"`
	Relational      *RelationalSourceOptions `json:"relational,omitempty"`
	DefaultCategory string                   `json:"default_category"`
	DefaultTag      string                   `json:"default_tag"`
	ExtraExtensions []string                 `json:"extra_extensions,omitempty"`
	ManagedByEnv    bool                     `json:"managed_by_env"`
	CreatedAtMs     uint64                   `json:"created_at_ms"`
	LastSyncedAtMs  *uint64                  `json:"last_synced_at_ms"`
	DocumentCount   int                      `json:"document_count"`
	LastError       *string                  `json:"last_error"`
}

// CreateSourceRequest is the payload for POST /api/v1/sources.
type CreateSourceRequest struct {
	AclScope        *AclScope                `json:"acl_scope,omitempty"`
	SourceID        string                   `json:"source_id"`
	Label           string                   `json:"label"`
	Path            string                   `json:"path"`
	Kind            SourceKind               `json:"kind,omitempty"`
	Relational      *RelationalSourceOptions `json:"relational,omitempty"`
	DefaultCategory string                   `json:"default_category,omitempty"`
	DefaultTag      string                   `json:"default_tag,omitempty"`
	// ExtraExtensions adds parseable extensions outside the default scan set
	// (for example "xml") to a local_dir source.
	ExtraExtensions []string `json:"extra_extensions,omitempty"`
}

// UpsertDocumentRequest is the payload for PUT /api/v1/documents/{id}.
type UpsertDocumentRequest struct {
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Summary    string    `json:"summary,omitempty"`
	Category   string    `json:"category,omitempty"`
	Topic      *string   `json:"topic,omitempty"`
	Tag        string    `json:"tag,omitempty"`
	Tags       []string  `json:"tags,omitempty"`
	Keywords   []string  `json:"keywords,omitempty"`
	Language   string    `json:"language,omitempty"`
	Version    string    `json:"version,omitempty"`
	Date       *string   `json:"date,omitempty"`
	SourceID   string    `json:"source_id,omitempty"`
	Source     string    `json:"source,omitempty"`
	SamplePath *string   `json:"sample_path,omitempty"`
	AclScope   *AclScope `json:"acl_scope,omitempty"`
}
