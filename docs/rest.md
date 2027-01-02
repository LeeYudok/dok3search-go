[홈](index.md) / REST API

# REST API 레퍼런스

경로는 서버 주소 기준이다. `{id}` 등은 실제 응답의 ID로 바꾼다. 본문은 `Content-Type: application/json`으로 전송한다. 예제의 `$api`는 `$base/api/v1`이다. [JSON 필드 사전](fields.md)에서 응답 자료형과 생략 가능한 필드를 확인한다. [라우터](../internal/api/router.go)에서 요청 처리와 권한 검사를 확인할 수 있다.

## 서버와 호출자

| 메서드 | 경로 | 용도 |
|---|---|---|
| GET | `/health` | 실행 모드와 문서 수 |
| GET | `/health/ready` | 준비 상태와 현재 색인 |
| GET | `/metrics` | 루프백 클라이언트 전용 텍스트 지표. Origin 검사도 적용한다 |
| GET | `/docs/latest/{path...}` | 이 매뉴얼. 서버에 넣지 않았으면 `404`. 접근 권한을 확인하지 않는다 |
| GET | `/docs` | 매뉴얼로 넘긴다(`302`) |
| GET | `/docs/{id...}` | 예전 문서 화면의 주소. `/documents/{id...}`로 넘긴다(`302`) |
| GET | `/api/v1/auth/me` | 호출자, 허용 범위, 관리자 여부 |
| GET | `/api/v1/corpora` | 검색 대상 문서 집합 |

## 갱신 전 파일 검색

[두 도구를 설정](configuration.md)한 뒤 `POST /api/v1/search`에 `{"query":"quartzengine","live":true}`를 보낸다.
변경 파일에서는 검색어를 대소문자 구분 없이 한 문자열로 찾는다.
기본 키워드 모드에서 `path:`와 `ext:`를 쓸 수 있다.
색인 결과는 `origin=index`, `state=current`로 표시한다.
직접 찾은 결과는 `origin=live`와 `state=new` 또는 `modified`로 표시한다.
삭제 경로(`deleted`)는 결과와 집계에서 뺀다. 이동은 삭제와 생성으로 처리한다.

`live_status`가 `ok`이면 검색을 마쳤다.
`unsupported_format`이면 변환이 필요한 파일이나 바이너리를 건너뛰었다.
시간 초과(`timeout`), 실행 중 도구 누락(`missing_tool`), 한도 초과(`limit`) 때는 빈 결과를 반환한다.
지원하지 않는 질의(`unsupported_query`), 도구 오류(`tool_error`), 읽기 오류(`source_error`)도 마찬가지다.

## 검색과 읽기

| 메서드 | 경로 | 입력 |
|---|---|---|
| POST | `/api/v1/search` | 아래 검색 요청 |
| POST | `/api/v1/files` | `paths`, `names`, `svcids`, `source_id`, `include_body`, `limit` |
| POST | `/api/v1/search/analyze` | `{"text":"폐쇄망 배포"}` |
| GET | `/api/v1/search/recommendations` | 쿼리 매개변수 `q`, `category`, `limit` |
| GET | `/api/v1/documents/{id}` | 본문과 섹션 목록 |
| GET | `/api/v1/documents/{id}/sections/{sid}` | `cursor`, `max_chars`로 구간 지정 |
| GET | `/api/v1/documents/{id}/original` | 원본 파일 바이트 (`?inline=1`로 PDF 인라인 보기 지원) |
| GET | `/api/v1/documents/{id}/assets/{path...}` | 문서에 포함된 이미지 에셋 바이트 |
| GET | `/api/v1/documents/{id}/classification` | 요약, 분류, 태그, 잠금 상태 |

분석 요청의 `text`는 공백을 제외한 내용이 있어야 하며 원문은 최대 65,536바이트다. `split_identifiers`와 `char_ngrams`는 기본값이 모두 `true`다. 결과의 `normalized_query_terms`와 `terms`를 비교해 검색어가 어떻게 분리됐는지 확인한다.

### 검색 요청

| 필드 | 값과 기본 동작 |
|---|---|
| `query` | 검색할 문자열 |
| `filters` | `category`, `topic`, `language`, `source_id`, `tags` 배열, `date_from`, `date_to` |
| `page`, `limit` | 기본 1페이지, 15건. 검색 한도는 최대 100건이다. 검색에서 0은 기본값으로 처리한다 |
| `include_snippets`, `fuzzy` | 발췌문과 유사 문자열 매칭을 기본으로 켠다 |
| `sort` | 기본 `relevance`. `date_desc`, `date_asc`, `title_asc`도 지원한다 |
| `search_mode` | 기본 `keyword`. 식별자는 `ident`, 벡터 검색은 `semantic`, 결합 검색은 `hybrid`를 쓴다 |
| `fusion` | `hybrid`의 결합 방식. 기본 `score`는 점수를, `rrf`는 순위를 합친다. [비교 결과](../eval/fusion/README.md) |
| `requested_scope` | 호출자에게 허용된 접근 범위 안에서 지정한다 |

<!-- check: analysis -->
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

관리자 전용 경로는 관리자 권한이 있는 호출자만 쓸 수 있다. `DOK3_ADMIN_TOKEN`을 정했으면 `X-Admin-Token` 헤더에 같은 값을 보낸다. 헤더가 없으면 `admin_token_required`, 틀리면 `invalid_admin_token` 코드로 401을 돌려준다. 토큰은 이 표의 경로에만 쓰이며 검색, 문서 조회, `/api/v1/auth/me`에는 쓰지 않는다. Origin과 Content-Type 검사는 그대로 적용한다.

[소스와 색인](sources.md)의 등록 예제부터 실행한다. 문서를 직접 관리하려면 새 ID를 사용한다. 아래 요청은 실습용 문서를 생성하고 태그를 바꾼다.

<!-- check: mutation -->
```sh
curl -sS -X PUT "$api/documents/manual-demo" --json '{"title":"Demo","body":"quartzengine manual"}'
curl -sS -X PATCH "$api/documents/manual-demo/classification" --json '{"tags":["demo"]}'
curl -sS "$api/documents/manual-demo/classification"
```

`reset_to_rule:true`는 규칙 분류로 되돌린다. 삭제 전 대상 ID를 확인한다. 전체 필드는 [관리 요청 자료형](../internal/domain/admin.go)에 있다.

## 실습 결과 대조와 정리

[빠른 시작](quickstart.md)의 실습 서버에서 [추가 폴더 등록과 재색인](sources.md), 위 문서 생성을 마친 뒤 실행한다. 원본 응답은 바이너리 파일이므로 별도 경로에 저장한다. `cmp`가 아무것도 출력하지 않고 종료하면 두 파일의 내용이 같다.

<!-- check: audit -->
```sh
curl -sS "$base/health"
curl -sS "$api/corpora"
curl -sS "$api/documents/local-markdown:runbook.md/original" -o "$lab/download.md"
cmp "$lab/input/runbook.md" "$lab/download.md"
job_id=$(curl -fsS "$api/index/jobs" | jq -er '.jobs[0].job_id')
curl -sS "$api/index/jobs/$job_id"
```

마지막 두 줄에는 `jq`가 필요하다. 첫 작업은 목록의 첫 항목을 뜻한다. 특정 실행을 확인하려면 해당 POST 응답의 `job_id`를 쓴다.

다음 요청은 실습 문서와 추가 소스를 삭제한다. 실습 서버 주소와 두 ID를 확인하고, 앞서 등록 해제를 했다면 해당 삭제 요청은 건너뛴다.

<!-- check: cleanup -->
```sh
curl -sS -X DELETE "$api/documents/manual-demo"
curl -sS -X DELETE "$api/sources/extra"
curl -sS "$api/search" --json '{"query":"quartzengine"}'
```

## 오류 처리

REST 오류 본문의 `error.code`와 `error.message`를 기록한다. 400은 입력, 401은 인증, 403은 권한과 Origin, 404는 경로와 ID를 확인한다. 쓰기 요청이 시간 초과되면 목록과 작업 이력을 먼저 조회해 중복 실행을 피한다. [장애 진단](operations.md)에서 확인 순서를 안내한다.

---

이전 · [운영과 진단](operations.md)　|　다음 · [내부 구조](architecture.md)
