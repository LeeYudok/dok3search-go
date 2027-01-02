import { isReferenceTopicFilter, loadLocalSamples, type ReferenceTopic } from './documents'

export type DataSourceMode = 'api' | 'local-fallback' | 'local-reference'

export type SearchHitItem = {
  documentId: string
  title: string
  summary: string
  snippet: string
  category: string
  source: string
  tag: string
  date?: string
  samplePath?: string
  topic?: ReferenceTopic
  hasPairedFormats: boolean
  matchedSectionId?: string
  matchedSectionHeading?: string
  matchedLineStart?: number
}

export type CategoryCountItem = {
  id: string
  label: string
  count: number
}

export type SnapshotInfo = {
  generationId: string
  epoch: number
}

export type SearchViewResult = {
  query: string
  page: number
  limit: number
  totalHits: number
  totalPages: number
  totalUnfilteredHits: number
  categoryCounts: CategoryCountItem[]
  topicCounts: Array<{ id: ReferenceTopic; label: string; count: number }>
  relatedSearches: string[]
  hits: SearchHitItem[]
  snapshot: SnapshotInfo
}

export type RecommendedTermItem = {
  term: string
  category?: string
  documentCount: number
}

export type DocumentFormatPair = {
  markdownId: string
  yamlId: string
}

export type ReaderSectionItem = {
  sectionId: string
  heading: string
  anchor: string
  lineStart: number
  lineEnd: number
}

export type ReaderDocument = {
  id: string
  title: string
  summary: string
  source: string
  tag: string
  tags?: string[]
  keywords?: string[]
  date?: string
  category: string
  body: string
  markdown?: string
  samplePath?: string
  topic?: ReferenceTopic
  sections?: ReaderSectionItem[]
  formats?: DocumentFormatPair
}

export function isSourceCodePath(path?: string): boolean {
  if (!path) return false
  return /\.(ts|tsx|mts|cts|js|jsx|mjs|cjs|rs|go|java|py|sql|jsp|txt|log)$/i.test(path)
}

export type ClassificationSource = 'rule' | 'manual' | 'agent'

export type DocumentClassification = {
  documentId: string
  summary: string
  category: string
  tags: string[]
  keywords: string[]
  source: ClassificationSource
  manualLocked: boolean
  updatedAtMs: number
  contentHash: string
}

export type UpdateClassificationInput = {
  summary?: string
  category?: string
  tags?: string[]
  keywords?: string[]
  resetToRule?: boolean
}

export class ApiRequestError extends Error {
  readonly status: number
  readonly code?: string

  constructor(message: string, status: number, code?: string) {
    super(message)
    this.name = 'ApiRequestError'
    this.status = status
    this.code = code
  }
}

const ADMIN_TOKEN_STORAGE_KEY = 'dok3search.admin-token'

export function getAdminToken(): string {
  try {
    return window.sessionStorage.getItem(ADMIN_TOKEN_STORAGE_KEY) ?? ''
  } catch {
    return ''
  }
}

export function setAdminToken(token: string): void {
  try {
    window.sessionStorage.setItem(ADMIN_TOKEN_STORAGE_KEY, token)
  } catch {
    // sessionStorage may be blocked; the token stays unavailable for this call.
  }
}

export function clearAdminToken(): void {
  try {
    window.sessionStorage.removeItem(ADMIN_TOKEN_STORAGE_KEY)
  } catch {
    // ignore blocked storage
  }
}

function shouldAttachAdminToken(url: string, method: string | undefined): boolean {
  const path = url.split(/[?#]/, 1)[0]
  if (path === '/api/v1/sources' || path.startsWith('/api/v1/sources/')) return true
  if (path === '/api/v1/index' || path.startsWith('/api/v1/index/')) return true
  if (!path.startsWith('/api/v1/documents')) return false
  const verb = (method ?? 'GET').toUpperCase()
  return verb === 'PUT' || verb === 'PATCH' || verb === 'DELETE'
}

function withAdminToken(
  url: string,
  method: string | undefined,
  headers?: HeadersInit,
): HeadersInit | undefined {
  const token = shouldAttachAdminToken(url, method) ? getAdminToken() : ''
  if (!token) return headers
  if (headers instanceof Headers) {
    const next = new Headers(headers)
    next.set('X-Admin-Token', token)
    return next
  }
  if (Array.isArray(headers)) {
    return [...headers.filter(([key]) => key.toLowerCase() !== 'x-admin-token'), ['X-Admin-Token', token]]
  }
  return { ...(headers ?? {}), 'X-Admin-Token': token }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function expectString(record: Record<string, unknown>, key: string): string {
  const value = record[key]
  if (typeof value !== 'string') {
    throw new Error(`Invalid API field '${key}': expected string`)
  }
  return value
}

function optionalString(record: Record<string, unknown>, key: string): string | undefined {
  const value = record[key]
  if (value === undefined || value === null) return undefined
  if (typeof value !== 'string') {
    throw new Error(`Invalid API field '${key}': expected string or null`)
  }
  return value
}

function optionalTopic(record: Record<string, unknown>): ReferenceTopic | undefined {
  const topic = optionalString(record, 'topic')
  if (topic === undefined) return undefined
  if (!isReferenceTopicFilter(topic)) throw new Error("Invalid API field 'topic'")
  return topic
}

function expectNumber(record: Record<string, unknown>, key: string): number {
  const value = record[key]
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    throw new Error(`Invalid API field '${key}': expected finite number`)
  }
  return value
}

function expectBoolean(record: Record<string, unknown>, key: string): boolean {
  const value = record[key]
  if (typeof value !== 'boolean') {
    throw new Error(`Invalid API field '${key}': expected boolean`)
  }
  return value
}

function expectStringArray(record: Record<string, unknown>, key: string): string[] {
  const value = record[key]
  if (!Array.isArray(value) || !value.every((item): item is string => typeof item === 'string')) {
    throw new Error(`Invalid API field '${key}': expected string array`)
  }
  return value
}

function optionalStringArray(record: Record<string, unknown>, key: string): string[] | undefined {
  const value = record[key]
  if (value === undefined || value === null) return undefined
  if (!Array.isArray(value) || !value.every((item): item is string => typeof item === 'string')) {
    throw new Error(`Invalid API field '${key}': expected string array or null`)
  }
  return value
}

function parseSearchHit(raw: unknown): SearchHitItem {
  if (!isRecord(raw)) throw new Error('Invalid search hit entry')
  return {
    documentId: expectString(raw, 'document_id'),
    title: expectString(raw, 'title'),
    summary: expectString(raw, 'summary'),
    snippet: expectString(raw, 'snippet'),
    category: expectString(raw, 'category'),
    source: expectString(raw, 'source'),
    tag: expectString(raw, 'tag'),
    date: optionalString(raw, 'date'),
    samplePath: optionalString(raw, 'sample_path'),
    topic: optionalTopic(raw),
    hasPairedFormats: expectBoolean(raw, 'has_paired_formats'),
    matchedSectionId: optionalString(raw, 'matched_section_id'),
    matchedSectionHeading: optionalString(raw, 'matched_section_heading'),
    matchedLineStart: typeof raw.matched_line_start === 'number' && Number.isFinite(raw.matched_line_start)
      ? raw.matched_line_start
      : undefined,
  }
}

function parseCategoryCount(raw: unknown): CategoryCountItem {
  if (!isRecord(raw)) throw new Error('Invalid category_counts entry')
  return {
    id: expectString(raw, 'id'),
    label: expectString(raw, 'label'),
    count: expectNumber(raw, 'count'),
  }
}

function parseTopicCounts(raw: unknown): SearchViewResult['topicCounts'] {
  if (!Array.isArray(raw)) return []
  const items: SearchViewResult['topicCounts'] = []
  for (const entry of raw) {
    if (!isRecord(entry)) continue
    const id = expectString(entry, 'id')
    if (!isReferenceTopicFilter(id)) continue
    items.push({
      id,
      label: expectString(entry, 'label'),
      count: expectNumber(entry, 'count'),
    })
  }
  return items
}

function parseSearchResponse(raw: unknown): SearchViewResult {
  if (!isRecord(raw)) throw new Error('Invalid search response payload')
  const rawCounts = raw.category_counts
  const rawHits = raw.hits
  const rawSnapshot = raw.snapshot
  if (!Array.isArray(rawCounts) || !Array.isArray(rawHits) || !isRecord(rawSnapshot)) {
    throw new Error('Invalid search response structure')
  }

  return {
    query: expectString(raw, 'query'),
    page: expectNumber(raw, 'page'),
    limit: expectNumber(raw, 'limit'),
    totalHits: expectNumber(raw, 'total_hits'),
    totalPages: expectNumber(raw, 'total_pages'),
    totalUnfilteredHits: expectNumber(raw, 'total_unfiltered_hits'),
    categoryCounts: rawCounts.map(parseCategoryCount),
    topicCounts: parseTopicCounts(raw.topic_counts),
    relatedSearches: expectStringArray(raw, 'related_searches'),
    hits: rawHits.map(parseSearchHit),
    snapshot: {
      generationId: expectString(rawSnapshot, 'generation_id'),
      epoch: expectNumber(rawSnapshot, 'epoch'),
    },
  }
}

function parseDocumentDetail(raw: unknown): ReaderDocument {
  if (!isRecord(raw)) throw new Error('Invalid document response payload')
  let formats: DocumentFormatPair | undefined
  if (raw.formats !== undefined && raw.formats !== null) {
    if (!isRecord(raw.formats)) throw new Error('Invalid document formats field')
    formats = {
      markdownId: expectString(raw.formats, 'markdown_id'),
      yamlId: expectString(raw.formats, 'yaml_id'),
    }
  }

  return {
    id: expectString(raw, 'id'),
    title: expectString(raw, 'title'),
    summary: expectString(raw, 'summary'),
    source: expectString(raw, 'source'),
    tag: expectString(raw, 'tag'),
    tags: optionalStringArray(raw, 'tags'),
    keywords: optionalStringArray(raw, 'keywords'),
    date: optionalString(raw, 'date'),
    category: expectString(raw, 'category'),
    body: expectString(raw, 'body'),
    markdown: optionalString(raw, 'markdown'),
    samplePath: optionalString(raw, 'sample_path'),
    topic: optionalTopic(raw),
    sections: Array.isArray(raw.sections)
      ? raw.sections
          .filter((entry): entry is Record<string, unknown> => isRecord(entry) && typeof entry.section_id === 'string')
          .map((entry) => ({
            sectionId: entry.section_id as string,
            heading: typeof entry.heading === 'string' ? entry.heading : '',
            anchor: typeof entry.anchor === 'string' ? entry.anchor : '',
            lineStart: typeof entry.line_start === 'number' && Number.isFinite(entry.line_start) ? entry.line_start : 1,
            lineEnd: typeof entry.line_end === 'number' && Number.isFinite(entry.line_end) ? entry.line_end : 1,
          }))
      : undefined,
    formats,
  }
}

function parseDocumentClassification(raw: unknown): DocumentClassification {
  if (!isRecord(raw)) throw new Error('Invalid classification response payload')
  const source = expectString(raw, 'source')
  if (source !== 'rule' && source !== 'manual' && source !== 'agent') {
    throw new Error("Invalid API field 'source': expected 'rule', 'manual', or 'agent'")
  }
  return {
    documentId: expectString(raw, 'document_id'),
    summary: expectString(raw, 'summary'),
    category: expectString(raw, 'category'),
    tags: expectStringArray(raw, 'tags'),
    keywords: expectStringArray(raw, 'keywords'),
    source,
    manualLocked: expectBoolean(raw, 'manual_locked'),
    updatedAtMs: expectNumber(raw, 'updated_at_ms'),
    contentHash: expectString(raw, 'content_hash'),
  }
}

function parseApiErrorCode(raw: unknown): string | undefined {
  if (!isRecord(raw) || !isRecord(raw.error)) return undefined
  return typeof raw.error.code === 'string' ? raw.error.code : undefined
}

function parseApiErrorMessage(raw: unknown, fallback: string): string {
  if (!isRecord(raw) || !isRecord(raw.error)) return fallback
  return typeof raw.error.message === 'string' ? raw.error.message : fallback
}

function isProxyOrNetworkUnavailableStatus(status: number): boolean {
  return status === 502 || status === 503 || status === 504
}

const FALLBACK_RECOMMENDATIONS: RecommendedTermItem[] = [
  { term: 'Tantivy', category: 'code', documentCount: 0 },
  { term: '폐쇄망', category: 'policy', documentCount: 0 },
  { term: '세대 전환', category: 'manual', documentCount: 0 },
  { term: 'Rust', category: 'guide', documentCount: 0 },
  { term: 'Go', category: 'guide', documentCount: 0 },
  { term: '아키텍처', category: 'design', documentCount: 0 },
  { term: '백업', category: 'manual', documentCount: 0 },
  { term: '보안', category: 'policy', documentCount: 0 },
]

function fallbackRecommendations(query: string, category: string, limit: number): RecommendedTermItem[] {
  const q = query.trim().toLowerCase()
  return FALLBACK_RECOMMENDATIONS.filter((item) => {
    if (category && item.category && item.category !== category) return false
    if (!q) return true
    const lower = item.term.toLowerCase()
    return lower !== q && lower.includes(q)
  }).slice(0, limit)
}

export async function fetchRecommendations(
  params: { query?: string; category?: string; limit?: number },
  signal: AbortSignal,
): Promise<RecommendedTermItem[]> {
  const query = params.query?.trim() ?? ''
  const category = params.category?.trim() ?? ''
  const limit = params.limit ?? 8
  const searchParams = new URLSearchParams()
  if (query) searchParams.set('q', query)
  if (category) searchParams.set('category', category)
  searchParams.set('limit', String(limit))

  try {
    const response = await fetch(`/api/v1/search/recommendations?${searchParams.toString()}`, { signal })
    if (!response.ok) {
      return fallbackRecommendations(query, category, limit)
    }
    const raw: unknown = await response.json()
    if (!isRecord(raw) || !Array.isArray(raw.recommendations)) {
      return fallbackRecommendations(query, category, limit)
    }
    return raw.recommendations
      .filter((entry): entry is Record<string, unknown> => isRecord(entry) && typeof entry.term === 'string')
      .map((entry) => ({
        term: entry.term as string,
        category: optionalString(entry, 'category'),
        documentCount: typeof entry.document_count === 'number' && Number.isFinite(entry.document_count)
          ? entry.document_count
          : 0,
      }))
      .slice(0, limit)
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError') throw error
    return fallbackRecommendations(query, category, limit)
  }
}

export async function fetchSearch(
  params: { query: string; category: string; topic?: string; page: number; limit: number; searchMode?: 'ident' },
  signal: AbortSignal,
): Promise<{ result: SearchViewResult; mode: DataSourceMode }> {
  try {
    const filters: Record<string, string> = {}
    if (params.category) filters.category = params.category
    if (params.topic) filters.topic = params.topic
    const response = await fetch('/api/v1/search', {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        query: params.query,
        search_mode: params.searchMode,
        filters,
        page: params.page,
        limit: params.limit,
        include_snippets: true,
      }),
      signal,
    })

    if (isProxyOrNetworkUnavailableStatus(response.status)) {
      if (params.searchMode === 'ident') throw new Error('정확 식별자 검색 서버에 연결할 수 없습니다.')
      const { searchLocalDocuments } = await loadLocalSamples()
      return {
        result: searchLocalDocuments(params.query, params.category, params.page, params.limit),
        mode: 'local-fallback',
      }
    }

    const contentType = response.headers.get('content-type') ?? ''
    if (!contentType.includes('application/json')) {
      if (params.searchMode === 'ident') throw new Error('정확 식별자 검색 응답을 받을 수 없습니다.')
      const { searchLocalDocuments } = await loadLocalSamples()
      return {
        result: searchLocalDocuments(params.query, params.category, params.page, params.limit),
        mode: 'local-fallback',
      }
    }

    const json: unknown = await response.json()
    if (!response.ok) {
      throw new Error(parseApiErrorMessage(json, `검색 요청에 실패했습니다 (${response.status}).`))
    }

    return {
      result: parseSearchResponse(json),
      mode: 'api',
    }
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw err
    }
    if (err instanceof TypeError && params.searchMode !== 'ident') {
      const { searchLocalDocuments } = await loadLocalSamples()
      return {
        result: searchLocalDocuments(params.query, params.category, params.page, params.limit),
        mode: 'local-fallback',
      }
    }
    throw err
  }
}

export async function fetchDocument(
  id: string,
  signal: AbortSignal,
): Promise<{ doc: ReaderDocument | null; mode: DataSourceMode }> {
  try {
    const response = await fetch('/api/v1/documents/' + encodeURIComponent(id), {
      signal,
    })

    if (response.status === 404) {
      const contentType = response.headers.get('content-type') ?? ''
      const { localFallbackDocument } = await loadLocalSamples()
      if (contentType.includes('application/json')) {
        const doc = localFallbackDocument(id)
        return doc ? { doc, mode: 'local-fallback' } : { doc: null, mode: 'api' }
      }
      return { doc: localFallbackDocument(id), mode: 'local-fallback' }
    }

    if (isProxyOrNetworkUnavailableStatus(response.status)) {
      const { localFallbackDocument } = await loadLocalSamples()
      return { doc: localFallbackDocument(id), mode: 'local-fallback' }
    }

    const contentType = response.headers.get('content-type') ?? ''
    if (!contentType.includes('application/json')) {
      const { localFallbackDocument } = await loadLocalSamples()
      return { doc: localFallbackDocument(id), mode: 'local-fallback' }
    }

    const json: unknown = await response.json()
    if (!response.ok) {
      throw new Error(parseApiErrorMessage(json, `문서 조회에 실패했습니다 (${response.status}).`))
    }

    return {
      doc: parseDocumentDetail(json),
      mode: 'api',
    }
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw err
    }
    const { localFallbackDocument } = await loadLocalSamples()
    const doc = localFallbackDocument(id)
    if (doc) return { doc, mode: 'local-fallback' }
    throw err
  }
}

async function parseResponseJsonOrUndefined(response: Response): Promise<unknown> {
  const contentType = response.headers.get('content-type') ?? ''
  if (!contentType.includes('application/json')) return undefined
  try {
    return await response.json()
  } catch {
    return undefined
  }
}

export async function fetchClassification(
  id: string,
  signal?: AbortSignal,
): Promise<DocumentClassification | null> {
  try {
    const response = await fetch('/api/v1/documents/' + encodeURIComponent(id) + '/classification', {
      signal,
    })

    if (
      response.status === 400 ||
      response.status === 404 ||
      isProxyOrNetworkUnavailableStatus(response.status)
    ) {
      return null
    }

    const contentType = response.headers.get('content-type') ?? ''
    if (!contentType.includes('application/json')) {
      return null
    }

    const json: unknown = await response.json()
    if (!response.ok) {
      throw new ApiRequestError(
        parseApiErrorMessage(json, `분류 정보를 불러오지 못했습니다 (${response.status}).`),
        response.status,
        parseApiErrorCode(json),
      )
    }

    return parseDocumentClassification(json)
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw err
    }
    if (err instanceof TypeError) {
      return null
    }
    throw err
  }
}

export async function updateClassification(
  id: string,
  input: UpdateClassificationInput,
): Promise<DocumentClassification> {
  const payload = input.resetToRule
    ? { reset_to_rule: true }
    : {
        summary: input.summary,
        category: input.category,
        tags: input.tags,
        keywords: input.keywords,
        reset_to_rule: false,
      }

  const updateUrl = '/api/v1/documents/' + encodeURIComponent(id) + '/classification'
  const response = await fetch(updateUrl, {
    method: 'PATCH',
    headers: withAdminToken(updateUrl, 'PATCH', { 'content-type': 'application/json' }),
    body: JSON.stringify(payload),
  })

  const json = await parseResponseJsonOrUndefined(response)
  if (!response.ok) {
    throw new ApiRequestError(
      parseApiErrorMessage(json, `분류 수정에 실패했습니다 (${response.status}).`),
      response.status,
      parseApiErrorCode(json),
    )
  }

  return parseDocumentClassification(json)
}

export type SourceKind = 'local_dir' | 'sqlite' | 'postgres' | 'mysql'
export type SqliteCursorMode = 'integer_pk' | 'updated_at'

export type TombstoneMode = 'deleted_at' | 'boolean_flag'

export type RelationalSourceOptions = {
  dsnEnv: string
  connectionLabel: string
  selectQuery: string
  idColumn: string
  titleColumn: string
  bodyColumn: string
  summaryColumn?: string
  cursorMode: SqliteCursorMode
  cursorColumn: string
  tombstoneMode?: TombstoneMode
  tombstoneColumn?: string
  batchLimit?: number
}

export type SqliteSourceOptions = {
  selectQuery: string
  idColumn: string
  titleColumn: string
  bodyColumn: string
  summaryColumn?: string
  cursorMode: SqliteCursorMode
  cursorColumn: string
  batchLimit?: number
}

export type RegisteredSource = {
  sourceId: string
  label: string
  path: string
  kind?: SourceKind
  sqlite?: SqliteSourceOptions
  relational?: RelationalSourceOptions
  defaultCategory: string
  defaultTag: string
  managedByEnv: boolean
  createdAtMs: number
  lastSyncedAtMs?: number
  documentCount: number
  lastError?: string
}

export type SourceListResponse = {
  sources: RegisteredSource[]
}

export type CreateSourceInput = {
  sourceId: string
  label: string
  path: string
  kind?: SourceKind
  sqlite?: SqliteSourceOptions
  relational?: RelationalSourceOptions
  defaultCategory?: string
  defaultTag?: string
}

export type DeleteSourceResponse = {
  sourceId: string
  deletedDocuments: number
  activeGeneration?: string
  activeEpoch: number
}

export type IndexJobMode = 'incremental' | 'full'
export type IndexJobState = 'pending' | 'running' | 'succeeded' | 'failed'

export type IndexJobRecord = {
  jobId: string
  sourceId?: string
  trigger: string
  mode: IndexJobMode
  state: IndexJobState
  startedAtMs: number
  finishedAtMs?: number
  indexedDocuments: number
  rebuilt: boolean
  activeGeneration?: string
  activeEpoch: number
  skippedFiles: string[]
  error?: string
}

export type IndexJobListResponse = {
  jobs: IndexJobRecord[]
  activeGeneration?: string
  activeEpoch: number
  refreshIntervalSecs?: number
}

function optionalNumber(record: Record<string, unknown>, key: string): number | undefined {
  const value = record[key]
  if (value === undefined || value === null) return undefined
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    throw new Error(`Invalid API field '${key}': expected finite number or null`)
  }
  return value
}

function parseSqliteOptions(raw: unknown): SqliteSourceOptions | undefined {
  if (raw === undefined || raw === null) return undefined
  if (!isRecord(raw)) throw new Error("Invalid API field 'sqlite'")
  const cursorMode = expectString(raw, 'cursor_mode')
  if (cursorMode !== 'integer_pk' && cursorMode !== 'updated_at') {
    throw new Error("Invalid API field 'cursor_mode'")
  }
  return {
    selectQuery: expectString(raw, 'select_query'),
    idColumn: expectString(raw, 'id_column'),
    titleColumn: expectString(raw, 'title_column'),
    bodyColumn: expectString(raw, 'body_column'),
    summaryColumn: optionalString(raw, 'summary_column'),
    cursorMode,
    cursorColumn: expectString(raw, 'cursor_column'),
    batchLimit: optionalNumber(raw, 'batch_limit'),
  }
}

function serializeSqliteOptions(options: SqliteSourceOptions) {
  return {
    select_query: options.selectQuery,
    id_column: options.idColumn,
    title_column: options.titleColumn,
    body_column: options.bodyColumn,
    summary_column: options.summaryColumn || undefined,
    cursor_mode: options.cursorMode,
    cursor_column: options.cursorColumn,
    batch_limit: options.batchLimit,
  }
}

function parseRelationalSourceOptions(raw: unknown): RelationalSourceOptions | undefined {
  if (raw === undefined || raw === null) return undefined
  if (!isRecord(raw)) throw new Error('Invalid relational options payload')
  const mode = expectString(raw, 'cursor_mode')
  if (mode !== 'integer_pk' && mode !== 'updated_at') {
    throw new Error("Invalid API field 'relational.cursor_mode'")
  }
  const tomb = optionalString(raw, 'tombstone_mode')
  if (tomb !== undefined && tomb !== 'deleted_at' && tomb !== 'boolean_flag') {
    throw new Error("Invalid API field 'relational.tombstone_mode'")
  }
  return {
    dsnEnv: expectString(raw, 'dsn_env'),
    connectionLabel: expectString(raw, 'connection_label'),
    selectQuery: expectString(raw, 'select_query'),
    idColumn: expectString(raw, 'id_column'),
    titleColumn: expectString(raw, 'title_column'),
    bodyColumn: expectString(raw, 'body_column'),
    summaryColumn: optionalString(raw, 'summary_column'),
    cursorMode: mode,
    cursorColumn: expectString(raw, 'cursor_column'),
    tombstoneMode: tomb,
    tombstoneColumn: optionalString(raw, 'tombstone_column'),
    batchLimit: optionalNumber(raw, 'batch_limit'),
  }
}

function parseRegisteredSource(raw: unknown): RegisteredSource {
  if (!isRecord(raw)) throw new Error('Invalid source record payload')
  const kind = optionalString(raw, 'kind') ?? 'local_dir'
  if (kind !== 'local_dir' && kind !== 'sqlite' && kind !== 'postgres' && kind !== 'mysql') {
    throw new Error("Invalid API field 'kind'")
  }
  return {
    sourceId: expectString(raw, 'source_id'),
    label: expectString(raw, 'label'),
    path: expectString(raw, 'path'),
    kind,
    sqlite: parseSqliteOptions(raw.sqlite),
    relational: parseRelationalSourceOptions(raw.relational),
    defaultCategory: expectString(raw, 'default_category'),
    defaultTag: expectString(raw, 'default_tag'),
    managedByEnv: expectBoolean(raw, 'managed_by_env'),
    createdAtMs: expectNumber(raw, 'created_at_ms'),
    lastSyncedAtMs: optionalNumber(raw, 'last_synced_at_ms'),
    documentCount: expectNumber(raw, 'document_count'),
    lastError: optionalString(raw, 'last_error'),
  }
}

function parseIndexJobRecord(raw: unknown): IndexJobRecord {
  if (!isRecord(raw)) throw new Error('Invalid index job record payload')
  const mode = expectString(raw, 'mode')
  if (mode !== 'incremental' && mode !== 'full') {
    throw new Error("Invalid API field 'mode'")
  }
  const state = expectString(raw, 'state')
  if (state !== 'pending' && state !== 'running' && state !== 'succeeded' && state !== 'failed') {
    throw new Error("Invalid API field 'state'")
  }
  return {
    jobId: expectString(raw, 'job_id'),
    sourceId: optionalString(raw, 'source_id'),
    trigger: expectString(raw, 'trigger'),
    mode,
    state,
    startedAtMs: expectNumber(raw, 'started_at_ms'),
    finishedAtMs: optionalNumber(raw, 'finished_at_ms'),
    indexedDocuments: expectNumber(raw, 'indexed_documents'),
    rebuilt: expectBoolean(raw, 'rebuilt'),
    activeGeneration: optionalString(raw, 'active_generation'),
    activeEpoch: expectNumber(raw, 'active_epoch'),
    skippedFiles: expectStringArray(raw, 'skipped_files'),
    error: optionalString(raw, 'error'),
  }
}

async function requestAdminJson(url: string, init: RequestInit, fallbackError: string): Promise<unknown> {
  let response: Response
  try {
    const headers = withAdminToken(url, init.method, init.headers)
    response = await fetch(url, headers === init.headers ? init : { ...init, headers })
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') throw err
    throw new ApiRequestError('백엔드 API 서버에 연결할 수 없습니다.', 503)
  }

  const contentType = response.headers.get('content-type') ?? ''
  if (!contentType.includes('application/json')) {
    if (isProxyOrNetworkUnavailableStatus(response.status) || response.ok) {
      throw new ApiRequestError('백엔드 API 서버에 연결할 수 없습니다.', 503)
    }
    throw new ApiRequestError(`${fallbackError} (${response.status})`, response.status)
  }

  const json: unknown = await response.json()
  if (!response.ok) {
    throw new ApiRequestError(
      parseApiErrorMessage(json, `${fallbackError} (${response.status})`),
      response.status,
      parseApiErrorCode(json),
    )
  }
  return json
}

export async function fetchSources(signal?: AbortSignal): Promise<SourceListResponse> {
  const json = await requestAdminJson('/api/v1/sources', { signal }, '소스 목록을 불러오지 못했습니다')
  if (!isRecord(json) || !Array.isArray(json.sources)) {
    throw new Error('Invalid source list response')
  }
  return { sources: json.sources.map(parseRegisteredSource) }
}

export async function createSource(input: CreateSourceInput): Promise<RegisteredSource> {
  const json = await requestAdminJson(
    '/api/v1/sources',
    {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        source_id: input.sourceId,
        label: input.label,
        path: input.path,
        kind: input.kind,
        relational: input.relational
          ? {
              dsn_env: input.relational.dsnEnv,
              connection_label: input.relational.connectionLabel,
              select_query: input.relational.selectQuery,
              id_column: input.relational.idColumn,
              title_column: input.relational.titleColumn,
              body_column: input.relational.bodyColumn,
              summary_column: input.relational.summaryColumn || undefined,
              cursor_mode: input.relational.cursorMode,
              cursor_column: input.relational.cursorColumn,
              tombstone_mode: input.relational.tombstoneMode || undefined,
              tombstone_column: input.relational.tombstoneColumn || undefined,
              batch_limit: input.relational.batchLimit,
            }
          : undefined,
        sqlite: input.sqlite ? serializeSqliteOptions(input.sqlite) : undefined,
        default_category: input.defaultCategory || undefined,
        default_tag: input.defaultTag || undefined,
      }),
    },
    '소스 등록에 실패했습니다',
  )
  return parseRegisteredSource(json)
}

export async function deleteSource(sourceId: string): Promise<DeleteSourceResponse> {
  const json = await requestAdminJson(
    '/api/v1/sources/' + encodeURIComponent(sourceId),
    {
      method: 'DELETE',
      headers: { 'content-type': 'application/json' },
    },
    '소스 삭제에 실패했습니다',
  )
  if (!isRecord(json)) throw new Error('Invalid delete source response')
  return {
    sourceId: expectString(json, 'source_id'),
    deletedDocuments: expectNumber(json, 'deleted_documents'),
    activeGeneration: optionalString(json, 'active_generation'),
    activeEpoch: expectNumber(json, 'active_epoch'),
  }
}

export async function fetchIndexJobs(signal?: AbortSignal): Promise<IndexJobListResponse> {
  const json = await requestAdminJson('/api/v1/index/jobs', { signal }, '색인 작업 목록을 불러오지 못했습니다')
  if (!isRecord(json) || !Array.isArray(json.jobs)) {
    throw new Error('Invalid index job list response')
  }
  return {
    jobs: json.jobs.map(parseIndexJobRecord),
    activeGeneration: optionalString(json, 'active_generation'),
    activeEpoch: expectNumber(json, 'active_epoch'),
    refreshIntervalSecs: optionalNumber(json, 'refresh_interval_secs'),
  }
}

export async function triggerIndexJob(input?: {
  sourceId?: string
  mode?: IndexJobMode
}): Promise<IndexJobRecord> {
  const payload = {
    source_id: input?.sourceId || undefined,
    mode: input?.mode ?? 'incremental',
  }
  const json = await requestAdminJson(
    '/api/v1/index/jobs',
    {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify(payload),
    },
    '색인 작업 실행에 실패했습니다',
  )
  return parseIndexJobRecord(json)
}

export type AnalyzeSearchInput = {
  text: string
  splitIdentifiers?: boolean
  charNgrams?: boolean
}

export type AnalyzeSearchResponse = {
  profile: string
  analyzerVersion: number
  normalizedQueryTerms: string[]
  terms: string[]
  charNgrams: string[]
}

export async function analyzeSearchText(input: AnalyzeSearchInput): Promise<AnalyzeSearchResponse> {
  const json = await requestAdminJson(
    '/api/v1/search/analyze',
    {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        text: input.text,
        split_identifiers: input.splitIdentifiers ?? true,
        char_ngrams: input.charNgrams ?? true,
      }),
    },
    '검색어 분석에 실패했습니다',
  )
  if (!isRecord(json)) throw new Error('Invalid analyze response')
  return {
    profile: expectString(json, 'profile'),
    analyzerVersion: expectNumber(json, 'analyzer_version'),
    normalizedQueryTerms: expectStringArray(json, 'normalized_query_terms'),
    terms: expectStringArray(json, 'terms'),
    charNgrams: expectStringArray(json, 'char_ngrams'),
  }
}
