package connectors

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/storage"
)

// Dialect identifies a supported SQL dialect.
type Dialect string

const (
	DialectSQLite     Dialect = "sqlite"
	DialectMySQL      Dialect = "mysql"
	DialectMariaDB    Dialect = "mariadb"
	DialectPostgreSQL Dialect = "postgres"
	DialectOracle     Dialect = "oracle"
)

// QuoteIdent quotes a SQL identifier according to dialect rules.
func (d Dialect) QuoteIdent(ident string) string {
	switch d {
	case DialectMySQL, DialectMariaDB:
		return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
	default:
		return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
	}
}

// Placeholder returns the parameter placeholder for 1-based index.
func (d Dialect) Placeholder(index1 int, name string) string {
	switch d {
	case DialectPostgreSQL:
		return fmt.Sprintf("$%d", index1)
	case DialectOracle:
		return ":" + name
	default:
		return "?"
	}
}

// CursorMode selects integer PK vs updated_at incremental cursor.
type CursorMode string

const (
	CursorIntegerPk CursorMode = "integer_pk"
	CursorUpdatedAt CursorMode = "updated_at"
)

// CursorValue holds the last synced cursor position.
type CursorValue struct {
	Kind      CursorMode `json:"kind"`
	IntVal    int64      `json:"int_val,omitempty"`
	TextVal   string     `json:"text_val,omitempty"`
	TieID     string     `json:"tie_id,omitempty"`
	HasCursor bool       `json:"has_cursor"`
}

// TombstoneMode selects soft-delete detection strategy.
type TombstoneMode string

const (
	TombstoneDeletedAt   TombstoneMode = "deleted_at"
	TombstoneBooleanFlag TombstoneMode = "boolean_flag"
)

// DbParam represents a typed bind parameter.
type DbParam struct {
	IsInt   bool
	IntVal  int64
	TextVal string
}

// DbRow is a normalized string-valued database row.
type DbRow struct {
	Columns map[string]*string
}

// GetStr returns the string value of column if present and non-null.
func (r DbRow) GetStr(col string) (string, bool) {
	v, ok := r.Columns[col]
	if !ok || v == nil {
		return "", false
	}
	return *v, true
}

// DbRowReader executes a read-only query and returns normalized rows.
type DbRowReader interface {
	QueryRows(sql string, params []DbParam) ([]DbRow, error)
}

// ColumnMapping maps SQL columns to document fields.
type ColumnMapping struct {
	IDColumn      string
	TitleColumn   string
	BodyColumn    string
	SummaryColumn string
}

// RelationalSourceConfig configures a dialect-neutral incremental DB source.
type RelationalSourceConfig struct {
	Dialect         Dialect
	SourceID        string
	SourceLabel     string
	ConnectionLabel string
	SelectQuery     string
	Columns         ColumnMapping
	CursorMode      CursorMode
	CursorColumn    string
	TombstoneMode   TombstoneMode
	TombstoneColumn string
	Category        string
	Language        string
	DefaultTag      string
	AclScope        domain.AclScope
	BatchLimit      int
}

// RelationalBatch is emitted by RelationalSourceAdapter.Collect.
type RelationalBatch struct {
	Documents  []domain.Document
	DeletedIDs []string
	NextCursor CursorValue
	HasMore    bool
}

// RelationalSourceAdapter runs read-only incremental collection across SQL dialects.
type RelationalSourceAdapter struct {
	cfg       RelationalSourceConfig
	normQuery string
	reader    DbRowReader
}

// NewRelationalSourceAdapter validates select_query (SELECT/CTE only) and config.
func NewRelationalSourceAdapter(cfg RelationalSourceConfig, reader DbRowReader) (*RelationalSourceAdapter, error) {
	if strings.TrimSpace(cfg.SourceID) == "" {
		return nil, domain.NewError(domain.ErrKindInvalidInput, "source_id must not be empty")
	}
	if cfg.BatchLimit <= 0 {
		cfg.BatchLimit = 500
	}
	if cfg.Category == "" {
		cfg.Category = "guide"
	}
	if cfg.Language == "" {
		cfg.Language = "ko"
	}
	norm, err := ValidateReadOnlySelect(cfg.SelectQuery)
	if err != nil {
		return nil, err
	}
	return &RelationalSourceAdapter{cfg: cfg, normQuery: norm, reader: reader}, nil
}

// BuildQuery builds the dialect-specific incremental SQL and bind parameters.
func (a *RelationalSourceAdapter) BuildQuery(cursor *CursorValue) (string, []DbParam) {
	d := a.cfg.Dialect
	var params []DbParam
	qCol := d.QuoteIdent(a.cfg.CursorColumn)
	qID := d.QuoteIdent(a.cfg.Columns.IDColumn)

	where := ""
	orderBy := qCol + " ASC"
	if a.cfg.CursorMode != CursorIntegerPk {
		// The next batch resumes after (timestamp, id), so every batch,
		// the first included, must order by both.
		orderBy = fmt.Sprintf("%s ASC, %s ASC", qCol, qID)
	}
	if cursor != nil && cursor.HasCursor {
		if a.cfg.CursorMode == CursorIntegerPk {
			params = append(params, DbParam{IsInt: true, IntVal: cursor.IntVal})
			where = fmt.Sprintf(" WHERE %s > %s", qCol, d.Placeholder(len(params), "cursor"))
		} else {
			params = append(params, DbParam{TextVal: cursor.TextVal})
			p1 := d.Placeholder(len(params), "cursor_ts")
			if cursor.TieID != "" {
				params = append(params, DbParam{TextVal: cursor.TieID})
				p2 := d.Placeholder(len(params), "cursor_id")
				where = fmt.Sprintf(" WHERE (%s > %s OR (%s = %s AND %s > %s))", qCol, p1, qCol, p1, qID, p2)
			} else {
				where = fmt.Sprintf(" WHERE %s > %s", qCol, p1)
			}
		}
	}

	limitPlusOne := a.cfg.BatchLimit + 1
	var wrapped string
	if d == DialectOracle {
		wrapped = fmt.Sprintf("SELECT * FROM (%s) dok3_src%s ORDER BY %s FETCH FIRST %d ROWS ONLY", a.normQuery, where, orderBy, limitPlusOne)
	} else {
		wrapped = fmt.Sprintf("SELECT * FROM (%s) AS dok3_src%s ORDER BY %s LIMIT %d", a.normQuery, where, orderBy, limitPlusOne)
	}
	return wrapped, params
}

// Collect fetches up to BatchLimit rows after cursor and maps them to Documents and tombstones.
func (a *RelationalSourceAdapter) Collect(cursor *CursorValue) (RelationalBatch, error) {
	sqlStr, params := a.BuildQuery(cursor)
	rows, err := a.reader.QueryRows(sqlStr, params)
	if err != nil {
		return RelationalBatch{}, err
	}

	hasMore := len(rows) > a.cfg.BatchLimit
	if hasMore {
		rows = rows[:a.cfg.BatchLimit]
	}

	batch := RelationalBatch{
		Documents:  []domain.Document{},
		DeletedIDs: []string{},
		HasMore:    hasMore,
	}
	if cursor != nil {
		batch.NextCursor = *cursor
	}

	for _, row := range rows {
		rawID, ok := row.GetStr(a.cfg.Columns.IDColumn)
		if !ok || strings.TrimSpace(rawID) == "" {
			continue
		}
		docID := a.cfg.SourceID + ":" + strings.TrimSpace(rawID)

		if curRaw, ok := row.GetStr(a.cfg.CursorColumn); ok {
			if a.cfg.CursorMode == CursorIntegerPk {
				if iv, err := strconv.ParseInt(strings.TrimSpace(curRaw), 10, 64); err == nil {
					batch.NextCursor = CursorValue{Kind: CursorIntegerPk, IntVal: iv, HasCursor: true}
				}
			} else {
				batch.NextCursor = CursorValue{Kind: CursorUpdatedAt, TextVal: curRaw, TieID: strings.TrimSpace(rawID), HasCursor: true}
			}
		}

		if a.isDeleted(row) {
			batch.DeletedIDs = append(batch.DeletedIDs, docID)
			continue
		}

		title, _ := row.GetStr(a.cfg.Columns.TitleColumn)
		body, _ := row.GetStr(a.cfg.Columns.BodyColumn)
		summary := ""
		if a.cfg.Columns.SummaryColumn != "" {
			summary, _ = row.GetStr(a.cfg.Columns.SummaryColumn)
		}
		if strings.TrimSpace(title) == "" {
			title = rawID
		}
		if strings.TrimSpace(summary) == "" {
			summary = title
		}
		hash := storage.SHA256Hex([]byte(body))
		tag := a.cfg.DefaultTag
		if tag == "" {
			tag = a.cfg.SourceID
		}
		batch.Documents = append(batch.Documents, domain.Document{
			ID:          docID,
			RevisionID:  "sha256:" + hash,
			SourceID:    a.cfg.SourceID,
			Source:      a.cfg.SourceLabel,
			Title:       title,
			Summary:     summary,
			Category:    a.cfg.Category,
			Tag:         tag,
			Tags:        []string{tag},
			Language:    a.cfg.Language,
			Version:     "v1",
			SourceURI:   fmt.Sprintf("%s://%s/%s", a.cfg.Dialect, a.cfg.ConnectionLabel, rawID),
			AclScope:    a.cfg.AclScope,
			ContentHash: hash,
			Body:        body,
			Sections: []domain.DocumentSection{
				{
					SectionID: "body",
					Heading:   title,
					Anchor:    "body",
					Order:     0,
					LineStart: 1,
					LineEnd:   strings.Count(body, "\n") + 1,
					Body:      body,
				},
			},
		})
	}
	return batch, nil
}

func (a *RelationalSourceAdapter) isDeleted(row DbRow) bool {
	if a.cfg.TombstoneColumn == "" {
		return false
	}
	val, ok := row.GetStr(a.cfg.TombstoneColumn)
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(val)
	switch a.cfg.TombstoneMode {
	case TombstoneDeletedAt:
		return trimmed != ""
	case TombstoneBooleanFlag:
		return trimmed == "1" || strings.EqualFold(trimmed, "true") || strings.EqualFold(trimmed, "y")
	default:
		return false
	}
}

// RedactSecrets strips secret values from error messages.
func RedactSecrets(msg string, secrets []string) string {
	out := msg
	for _, s := range secrets {
		if s != "" {
			out = strings.ReplaceAll(out, s, "***")
		}
	}
	return out
}
