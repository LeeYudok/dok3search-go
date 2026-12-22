[홈](index.md) / REST API

# REST API 레퍼런스

경로는 서버 주소 기준이다. `{id}` 등은 실제 응답의 ID로 바꾼다. 본문은 `Content-Type: application/json`으로 전송한다. 예제의 `$api`는 `$base/api/v1`이다. [라우터](../internal/api/router.go)에서 요청 처리와 권한 검사를 확인할 수 있다.

## 서버와 호출자

| 메서드 | 경로 | 용도 |
|---|---|---|
| GET | `/health` | 실행 모드와 문서 수 |
| GET | `/health/ready` | 준비 상태와 현재 색인 |
| GET | `/metrics` | 운영 지표 |
| GET | `/api/v1/auth/me` | 호출자, 허용 범위, 관리자 여부 |
| GET | `/api/v1/corpora` | 검색 대상 문서 집합 |

## 검색과 읽기

| 메서드 | 경로 | 입력 |
|---|---|---|
| POST | `/api/v1/search` | 아래 검색 요청 |
| POST | `/api/v1/files` | `paths`, `names`, `svcids`, `source_id`, `include_body`, `limit` |
| POST | `/api/v1/search/analyze` | `{"text":"폐쇄망 배포"}` |
| GET | `/api/v1/search/recommendations` | 쿼리 매개변수 `q`, `category`, `limit` |
| GET | `/api/v1/documents/{id}` | 본문과 섹션 목록 |
| GET | `/api/v1/documents/{id}/sections/{sid}` | `cursor`, `max_chars`로 구간 지정 |
| GET | `/api/v1/documents/{id}/original` | 원본 파일 바이트 |
| GET | `/api/v1/documents/{id}/classification` | 요약, 분류, 태그, 잠금 상태 |

### 검색 요청

| 필드 | 값과 기본 동작 |
|---|---|
| `query` | 검색할 문자열 |
| `filters` | `category`, `topic`, `language`, `source_id`, `tags` 배열, `date_from`, `date_to` |
| `page`, `limit` | 기본 1페이지, 15건 |
| `include_snippets`, `fuzzy` | 발췌문과 유사어 매칭을 기본으로 켠다 |
| `sort` | 기본 `relevance`. `date_desc`, `date_asc`, `title_asc`도 지원한다 |
| `search_mode` | 기본 `keyword`. 식별자는 `ident`, 벡터 검색은 `semantic`, 결합 검색은 `hybrid`를 쓴다 |
| `requested_scope` | 호출자에게 허용된 접근 범위 안에서 지정한다 |

```sh
curl -sS "$api/search" --json '{"query":"quartzengine","search_mode":"ident","fuzzy":false}'
curl -sS "$api/search/analyze" --json '{"text":"quartzengine"}'
curl -sS "$api/search/recommendations?q=quartzengine&limit=3"
```

응답 필드는 [검색 자료형](../internal/domain/search.go), 페이지 이동과 인용 절차는 [검색과 인용](search.md)을 참조한다.

## 관리자 전용

| 메서드 | 경로 | 동작 |
|---|---|---|
| GET | `/api/v1/sources` | 등록한 소스 목록 |
| POST | `/api/v1/sources` | 등록 후 색인 |
| DELETE | `/api/v1/sources/{id}` | 등록 해제와 문서 제거 |
| GET | `/api/v1/index/jobs` | 작업 기록 |
| POST | `/api/v1/index/jobs` | `source_id`와 `mode`로 색인 실행 |
| GET | `/api/v1/index/jobs/{job_id}` | 작업 한 건의 결과 |
| PUT | `/api/v1/documents/{id}` | 문서 생성 또는 교체 |
| PATCH | `/api/v1/documents/{id}/classification` | 분류 메타데이터 수정 |
| DELETE | `/api/v1/documents/{id}` | 해당 문서 삭제 |

[소스와 색인](sources.md)의 등록 예제부터 실행한다. 문서를 직접 관리하려면 새 ID를 사용한다. 아래 요청은 실습용 문서를 생성하고 태그를 바꾼다.

```sh
curl -sS -X PUT "$api/documents/manual-demo" --json '{"title":"Demo","body":"quartzengine manual"}'
curl -sS -X PATCH "$api/documents/manual-demo/classification" --json '{"tags":["demo"]}'
curl -sS "$api/documents/manual-demo/classification"
```

`reset_to_rule:true`는 규칙 분류로 되돌린다. 삭제 전 대상 ID를 확인한다. 전체 필드는 [관리 요청 자료형](../internal/domain/admin.go)에 있다.

## 오류 처리

REST 오류 본문의 `error.code`와 `error.message`를 기록한다. 400은 입력, 401은 인증, 403은 권한과 Origin, 404는 경로와 ID를 확인한다. 쓰기 요청이 시간 초과되면 목록과 작업 이력을 먼저 조회해 중복 실행을 피한다. [장애 진단](operations.md)에서 확인 순서를 안내한다.

---

이전 · [에이전트 연동](agents.md)　|　다음 · [설정과 권한](configuration.md)
