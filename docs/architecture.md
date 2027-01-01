[홈](index.md) / 내부 구조

# 서버 구조와 데이터 흐름

[실행 진입점](../cmd/dok3search/main.go)이 설정을 읽고 저장소와 검색 엔진을 조립한다. HTTP와 표준 입출력은 같은 검색 서비스의 메서드를 사용한다.

```mermaid
flowchart TD
  F[로컬 파일] --> P[parser]
  D[DB 행] --> C[connectors]
  P --> I[색인 작업]
  C --> I
  I --> S[storage]
  I --> G[indexmgr]
  G --> X[index]
  A[analyzer] --> X
  R[REST] --> Q[search.Service]
  M[MCP · ACP · A2A] --> Q
  Q --> X
  Q --> S
```

## 쓰기 경로

1. [색인 작업](../cmd/dok3search/indexer.go)은 소스와 이전 스캔 상태를 읽는다. 폴더는 파일 변경 여부를 판정하고 DB는 [커넥터](../internal/connectors/relational.go)에서 행을 읽는다.
2. [파서](../internal/parser/)는 파일에서 본문과 구조를 추출한다. 공통 표현은 [Document](../internal/domain/document.go)다. 선택한 [분류기](../internal/classifier/)는 메타데이터를 보완한다.
3. 특정 소스만 갱신할 때는 다른 소스의 문서도 유지해야 한다. [Store.SelectDocuments](../internal/storage/store.go)와 [소스별 회귀 테스트](../cmd/dok3search/sources_test.go)를 함께 본다.
4. [분석기](../internal/analyzer/analyzer.go)가 검색 단위를 만들고 [색인](../internal/index/index.go)이 문서와 검색어를 연결한다. 영속 모드에서는 [Manager](../internal/indexmgr/manager.go)가 새 세대를 준비하고 활성화한다.

세대는 한 시점에 조회할 수 있는 색인 묶음이다. 세대 하나는 여러 [세그먼트](../internal/index/segments.go)로 이뤄진다. 갱신할 때는 바뀐 문서만 새 세그먼트에 쓰고, 이전 세그먼트는 그대로 두고 지워진 문서만 표시한다. 작은 세그먼트는 다음 갱신 때 합친다. 점수는 지워진 문서를 뺀 전체 문서로 계산하므로 [처음부터 만든 색인과 결과가 같다](../internal/index/generation_test.go). 새 세대 준비와 활성화를 구분하므로 검색 결과를 조사할 때는 `snapshot.generation_id`도 기록한다.

## 읽기 경로

| 요청 | 추적할 코드 | 확인할 값 |
|---|---|---|
| `POST /api/v1/search` | [handleSearch](../internal/api/router.go) → [Service.Search](../internal/search/service.go) → [Snapshot.Search](../internal/index/search.go) | 호출자, 필터, 점수, 페이지 |
| `POST /api/v1/files` | [LookupFiles](../internal/index/search.go) → [파일 대조 테스트](../internal/index/lookup_test.go) | 키, 반환 한도, 누락 목록 |
| 문서와 섹션 | [GetDocument와 GetSection](../internal/search/service.go) → [Store](../internal/storage/store.go) | 접근 범위, 리비전, 인용 위치 |
| MCP 도구 | [HandleMessageFor](../internal/agent/mcp.go) → [Service](../internal/search/service.go) | 도구 인수와 공개 범위 |

검색은 허용된 문서와 필터를 바탕으로 후보를 고른다. 키워드 검색은 BM25, 식별자 검색은 단어 경계, 벡터 검색은 유사도를 사용한다. `hybrid`는 키워드와 벡터 점수를 결합한다. 순위가 예상과 다르면 [점수 계산](../internal/index/keyword.go)부터 확인한다.

## 영속 데이터의 역할

| 파일 또는 형식 | 조사할 내용 |
|---|---|
| `sources.json`, `source_cursors.json` | 등록한 소스와 DB 수집 위치 |
| `scan_state.json`, `index_jobs.json` | 이전 파일 상태와 작업 결과 |
| `documents_meta.json.gz` | 문서 메타데이터와 사용 중인 본문 묶음 목록 |
| `documents_bodies-*.pack` | [블록 압축 본문](../internal/storage/bodyblock.go). 원본에 있는 글은 원본 안의 위치만 적으므로 `originals/`와 함께 백업한다. 0.4.1 이하는 `documents_bodies.pack` 하나만 쓴다 |
| `originals/pack-*.dok3` | [원본과 추출한 그림](../internal/storage/originals.go). 0.4.1 이하가 만든 `originals/<앞 두 글자>/<해시>` 파일도 읽는다 |
| `generation_state.json` | 활성 세대와 복구 상태 |
| `gen-*/segments.json` | [세대를 이루는 세그먼트와 지워진 문서](../internal/index/generation.go). 다른 세대 폴더의 세그먼트도 가리킨다 |
| `DOK3IDX3` | [색인 세그먼트의 저장 형식](../internal/index/persist.go) |

파일 하나만 교체하면 문서와 색인의 시점이 달라질 수 있다. 복구를 준비할 때는 [운영 절차](operations.md)를 따른다.

---

이전 · [REST API](rest.md)　|　다음 · [개발과 검증](development.md)
