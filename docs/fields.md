[홈](index.md) / [REST API](rest.md) / [에이전트 연동](agents.md)

# JSON 필드 사전

이 표는 Go 구조체에서 생성한다. 각 행은 한 객체의 필드와 Go 자료형을 선언 순서로 보여 준다. `[]`는 배열, `*`는 포인터다. `?`는 직렬화할 때 빈 값을 생략할 수 있다는 뜻이다. 요청의 필수 여부는 [API 안내](rest.md)를 참조한다. `AclScope`는 문자열이고 `json.RawMessage`는 요청이나 응답에 따라 구조가 달라지는 JSON이다.

`searchAPIPayload`와 `searchAPIResponse`는 각각 `SearchRequest`와 `SearchResponse`의 필드를 같은 깊이에 포함한다. 문서 조회는 `DocumentDetail`, 문서 저장은 `Document`를 반환한다. [갱신 방법](development.md)을 따른다.

## [HTTP 요청과 응답](../internal/api/router.go)

| 객체 | 필드와 자료형 |
|---|---|
| `apiErrorEnvelope` | `error apiErrorBody` |
| `apiErrorBody` | `code string`, `message string` |
| `authMeResponse` | `subject string`, `allowed_scopes []string`, `is_admin bool` |
| `searchAPIPayload` | `cursor? *string` |
| `searchAPIResponse` | `next_cursor? *string` |
| `analyzeSearchRequest` | `text string`, `split_identifiers? *bool`, `char_ngrams? *bool` |
| `analyzeSearchResponse` | `profile string`, `analyzer_version uint64`, `normalized_query_terms []string`, `terms []string`, `char_ngrams []string` |
| `deleteDocResponse` | `document_id string`, `deleted bool` |
| `sourceListResponse` | `sources []domain.RegisteredSource` |
| `deleteSourceResponse` | `source_id string`, `deleted bool`, `deleted_documents int`, `active_generation *string`, `active_epoch uint64` |

## [검색과 파일](../internal/domain/search.go)

| 객체 | 필드와 자료형 |
|---|---|
| `SearchSnapshotMeta` | `generation_id string`, `epoch uint64`, `schema_version uint32`, `acl_policy_version uint32`, `applied_change_sequence uint64`, `reader_state ReaderState` |
| `EmbeddingUse` | `used string`, `reason? string` |
| `SearchFilters` | `category? *string`, `topic? *string`, `language? *string`, `source_id? *string`, `tags? []string`, `date_from? *string`, `date_to? *string` |
| `SearchRequest` | `live? bool`, `query string`, `filters SearchFilters`, `page int`, `limit int`, `include_snippets? *bool`, `requested_scope? *AclScope`, `sort SearchSort`, `search_mode SearchMode`, `fuzzy? *bool`, `auto_scope? *bool`, `query_rewrite? *bool`, `fusion? Fusion` |
| `QueryRewrite` | `query string`, `searches int` |
| `SearchHit` | `origin? string`, `state? string`, `document_id string`, `revision_id string`, `title string`, `summary string`, `snippet string`, `category string`, `topic? *string`, `source string`, `tag string`, `tags []string`, `date *string`, `sample_path *string`, `acl_scope AclScope`, `has_paired_formats bool`, `matched_section_id *string`, `matched_section_heading? *string`, `matched_line_start? *int`, `score float32` |
| `CategoryCount` | `id string`, `label string`, `count int` |
| `TopicCount` | `id string`, `label string`, `count int` |
| `FacetCount` | `value string`, `count int` |
| `SearchResponse` | `live_status? string`, `embedding? *EmbeddingUse`, `query string`, `page int`, `limit int`, `total_hits int`, `total_pages int`, `total_unfiltered_hits int`, `category_counts []CategoryCount`, `topic_counts []TopicCount`, `tag_facets? []FacetCount`, `source_facets? []FacetCount`, `related_searches []string`, `hits []SearchHit`, `snapshot SearchSnapshotMeta`, `auto_scope? *AutoScope`, `query_rewrite? *QueryRewrite` |
| `EvidenceRef` | `document_id string`, `section_id string`, `path string`, `heading string`, `line_start? int`, `line_end? int` |
| `Evidence` | `text string`, `cursor? int`, `next_cursor? *int`, `same_text? []EvidenceRef` |
| `EvidenceResponse` | `query string`, `total_hits int`, `evidence []Evidence`, `not_included []EvidenceRef`, `max_tokens int`, `estimated_tokens int`, `auto_scope? *AutoScope`, `query_rewrite? *QueryRewrite` |
| `HealthReadyResponse` | `status string`, `mode string`, `document_count int`, `snapshot SearchSnapshotMeta` |
| `CorpusPackageVersion` | `name string`, `version string`, `document_count int` |
| `CorpusCatalogEntry` | `corpus_id string`, `label string`, `category string`, `topic? *string`, `language string`, `version string`, `toolchain? *string`, `source_url? *string`, `license? *string`, `document_count int`, `packages? []CorpusPackageVersion`, `tags? []string` |
| `CorpusCatalogResponse` | `mode string`, `total_documents int`, `corpora []CorpusCatalogEntry`, `snapshot SearchSnapshotMeta` |
| `RecommendedTerm` | `term string`, `category? *string`, `document_count int` |
| `SearchRecommendationsResponse` | `query string`, `category? *string`, `recommendations []RecommendedTerm`, `snapshot SearchSnapshotMeta` |
| `FileBatchRequest` | `source? string`, `source_id? string`, `paths? []string`, `svcids? []string`, `names? []string`, `include_body? *bool`, `body? *bool`, `limit? *int` |
| `FileBatchItem` | `document_id string`, `source string`, `source_id string`, `path string`, `name string`, `svcid? string`, `title string`, `language string`, `acl_scope AclScope`, `body? *string` |
| `FileBatchResult` | `files []FileBatchItem`, `unmatched []string` |

## [문서와 인용](../internal/domain/document.go)

| 객체 | 필드와 자료형 |
|---|---|
| `DocumentSection` | `section_id string`, `heading string`, `anchor string`, `order int`, `line_start int`, `line_end int`, `body string` |
| `SectionSummary` | `section_id string`, `heading string`, `anchor string`, `order int`, `line_start int`, `line_end int` |
| `DocumentFormatLinks` | `markdown_id string`, `yaml_id string` |
| `Document` | `id string`, `revision_id string`, `source_id string`, `source string`, `title string`, `summary string`, `category string`, `topic? *string`, `tag string`, `tags []string`, `keywords []string`, `language string`, `version string`, `date *string`, `source_uri string`, `sample_path *string`, `acl_scope AclScope`, `content_hash string`, `body string`, `markdown *string`, `sections []DocumentSection`, `assets? map[string]string` |
| `DocumentDetail` | `id string`, `revision_id string`, `source_id string`, `source string`, `title string`, `summary string`, `category string`, `topic? *string`, `tag string`, `tags []string`, `keywords []string`, `language string`, `version string`, `date *string`, `source_uri string`, `sample_path *string`, `acl_scope AclScope`, `body string`, `markdown *string`, `sections []SectionSummary`, `formats *DocumentFormatLinks` |
| `ParsedDocument` | `title string`, `summary string`, `sections []DocumentSection`, `normalized_text string`, `markdown? string`, `symbols? []string`, `parse_warnings []string` |
| `SectionReadRequest` | `document_id string`, `section_id string`, `cursor? *int`, `max_chars int` |
| `SectionCitation` | `source_uri string`, `section string`, `line_start? *int`, `line_end? *int` |
| `SectionReadResponse` | `source_revision string`, `heading_path []string`, `citation SectionCitation`, `text string`, `next_cursor *int`, `truncated bool` |

## [문서 가져오기](../internal/domain/fetch.go)

| 객체 | 필드와 자료형 |
|---|---|
| `FetchRequest` | `url string`, `start_index int`, `max_chars int` |
| `FetchResponse` | `document_id string`, `revision_id string`, `title string`, `source_uri string`, `sample_path *string`, `language string`, `format string`, `content string`, `start_index int`, `returned_chars int`, `total_chars int`, `next_start_index *int`, `truncated bool`, `sections []SectionSummary` |

## [관리](../internal/domain/admin.go)

| 객체 | 필드와 자료형 |
|---|---|
| `IndexJobRecord` | `job_id string`, `source_id *string`, `trigger string`, `mode IndexJobMode`, `state IndexJobState`, `started_at_ms uint64`, `finished_at_ms *uint64`, `indexed_documents int`, `rebuilt bool`, `active_generation *string`, `active_epoch uint64`, `skipped_files []string`, `error *string` |
| `TriggerIndexJobRequest` | `source_id? *string`, `mode? IndexJobMode` |
| `IndexJobListResponse` | `jobs []IndexJobRecord`, `active_generation *string`, `active_epoch uint64`, `refresh_interval_secs *uint64` |
| `DocumentClassification` | `document_id string`, `summary string`, `category string`, `tags []string`, `keywords []string`, `source ClassificationSource`, `manual_locked bool`, `updated_at_ms uint64`, `content_hash string` |
| `UpdateClassificationRequest` | `summary? *string`, `category? *string`, `tags? *[]string`, `keywords? *[]string`, `reset_to_rule? bool` |
| `RelationalSourceOptions` | `dsn_env? string`, `connection_label? string`, `select_query string`, `id_column string`, `title_column string`, `body_column string`, `summary_column? string`, `cursor_mode string`, `cursor_column string`, `tombstone_mode? string`, `tombstone_column? string`, `batch_limit? int` |
| `RegisteredSource` | `acl_scope? *AclScope`, `source_id string`, `label string`, `path string`, `kind SourceKind`, `relational? *RelationalSourceOptions`, `default_category string`, `default_tag string`, `extra_extensions? []string`, `managed_by_env bool`, `created_at_ms uint64`, `last_synced_at_ms *uint64`, `document_count int`, `last_error *string` |
| `CreateSourceRequest` | `acl_scope? *AclScope`, `source_id string`, `label string`, `path string`, `kind? SourceKind`, `relational? *RelationalSourceOptions`, `default_category? string`, `default_tag? string`, `extra_extensions? []string` |
| `UpsertDocumentRequest` | `title string`, `body string`, `summary? string`, `category? string`, `topic? *string`, `tag? string`, `tags? []string`, `keywords? []string`, `language? string`, `version? string`, `date? *string`, `source_id? string`, `source? string`, `sample_path? *string`, `acl_scope? *AclScope` |

## [JSON-RPC와 도구](../internal/agent/protocol.go)

| 객체 | 필드와 자료형 |
|---|---|
| `JSONRPCError` | `code int`, `message string`, `data? json.RawMessage` |
| `JSONRPCResponse` | `jsonrpc string`, `id json.RawMessage`, `result? json.RawMessage`, `error? *JSONRPCError` |
| `versionMismatchData` | `supported []string`, `requested string` |
| `ToolDefinition` | `name string`, `description string`, `inputSchema json.RawMessage` |
| `ListCategoriesResult` | `total_documents int`, `categories []domain.CategoryCount`, `corpora? []domain.CorpusCatalogEntry`, `snapshot domain.SearchSnapshotMeta` |

## [MCP](../internal/agent/mcp.go)

| 객체 | 필드와 자료형 |
|---|---|
| `rpcEnvelope` | `jsonrpc string`, `id json.RawMessage`, `method string`, `params json.RawMessage` |
| `HandleMessageFor result` | `resultType string`, `ttlMs int`, `cacheScope string`, `tools []ToolDefinition` |
| `metaEnvelope` | `_meta object` |
| `toolsCap` | `listChanged bool` |
| `caps` | `tools toolsCap` |
| `serverInfo` | `name string`, `version string` |
| `handleInitialize result` | `protocolVersion string`, `capabilities caps`, `serverInfo serverInfo` |
| `transportInfo` | `kind string`, `stateless bool` |
| `handleDiscover result` | `resultType string`, `ttlMs int`, `cacheScope string`, `supportedVersions []string`, `protocolVersion string`, `capabilities caps`, `transport transportInfo`, `serverInfo serverInfo`, `tools []ToolDefinition` |
| `toolCallParams` | `name string`, `arguments json.RawMessage` |
| `toolTextContent` | `type string`, `text string` |
| `toolCallResult` | `resultType string`, `content []toolTextContent`, `structuredContent? json.RawMessage`, `isError? bool` |
| `commonSearchArgs` | `live bool`, `call json.RawMessage`, `query string`, `endpoint string`, `error_code string`, `symbol string`, `path string`, `ext string`, `category *string`, `language *string`, `source_id *string`, `tags []string`, `page int`, `limit int`, `include_snippets *bool`, `requested_scope *string`, `auto_scope *bool`, `query_rewrite *bool`, `max_tokens *int` |

## [MCP 설정 조회](../internal/agent/config.go)

| 객체 | 필드와 자료형 |
|---|---|
| `configArgs` | `document_id string`, `path string`, `segments []json.RawMessage` |
| `configResult` | `status string`, `document_id? string`, `path? string`, `segments? []json.RawMessage`, `type? string`, `value? json.RawMessage` |

## [ACP](../internal/agent/acp.go)

| 객체 | 필드와 자료형 |
|---|---|
| `ACPRequest` | `action string`, `query? string`, `limit? int`, `document_id? string`, `toc_only? bool`, `max_chars? *int`, `section_id? string`, `url? string`, `start_index? int` |
| `ACPResponse` | `kind string`, `search? *domain.SearchResponse`, `document? *domain.DocumentDetail`, `section? *domain.SectionReadResponse`, `fetch? *domain.FetchResponse` |
| `acpErrorBody` | `code string`, `message string` |
| `acpStdioEnvelope` | `ok bool`, `data? *ACPResponse`, `error? *acpErrorBody` |

## [A2A](../internal/agent/a2a.go)

| 객체 | 필드와 자료형 |
|---|---|
| `AgentCapabilities` | `streaming bool`, `push_notifications bool`, `state_transition_history bool` |
| `AgentSkill` | `id string`, `name string`, `description string`, `tags []string` |
| `AgentCard` | `name string`, `description string`, `version string`, `url string`, `mcp_endpoint string`, `capabilities AgentCapabilities`, `skills []AgentSkill` |
| `a2aStatus` | `state string` |
| `a2aPart` | `type string`, `data domain.SearchResponse` |
| `a2aArtifact` | `name string`, `parts []a2aPart` |
| `a2aTask` | `id string`, `status a2aStatus`, `artifacts []a2aArtifact` |
