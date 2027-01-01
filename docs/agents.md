[홈](index.md) / 에이전트 연동

# 에이전트 연결하기

| 클라이언트 | 연결 | 첫 요청 |
|---|---|---|
| MCP 도구를 지원한다 | `--mcp-stdio` 또는 `POST /mcp` | `initialize` 후 `tools/list` |
| 단순 JSON을 보낸다 | `--acp-stdio` 또는 `POST /acp` | `action=search` |
| A2A 작업을 보낸다 | `POST /a2a` | `GET /.well-known/agent.json` |
| HTTP만 사용한다 | [REST API](rest.md) | `GET /health/ready` |

응답 객체의 필드는 [JSON 필드 사전](fields.md)을 참조한다. 서버 소개는 `GET /llms.txt`에서 읽는다. HTTP MCP와 A2A에는 [전용 Bearer 토큰](configuration.md)이 필요하다. 아래 예제는 [실습 환경](quickstart.md)을 사용한다.

[갱신 전 파일 검색](configuration.md)을 켜면 `kb_search`에 `live` 인수가 나타난다.
예를 들어 `{"query":"quartzengine","live":true}`로 검색한다.
`origin`이 `live`이면 응답의 발췌문으로 최신 내용을 확인한다.
`kb_get_document`와 `kb_get_section`은 갱신 전까지 기존 색인을 읽는다.

## MCP 표준 입출력

클라이언트의 실행 파일에는 `"$lab/server"`의 실제 절대 경로를, 인수에는 `--mcp-stdio` 하나를 지정한다. 환경 변수 `DOK3_SOURCE_DIR`에 실습 입력 폴더의 절대 경로를 넣는다. 이 프로세스는 입력 파일을 직접 읽는다. 실행 중인 HTTP 서버의 추가 소스까지 조회하려면 해당 서버의 HTTP 인터페이스를 사용한다.

<!-- check: stdio -->
```sh
DOK3_SOURCE_DIR="$lab/input" "$lab/server" --mcp-stdio <<'JSONL'
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"manual","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kb_search","arguments":{"query":"quartzengine","limit":1}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"kb_get_section","arguments":{"document_id":"local-markdown:runbook.md","section_id":"runbook"}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"kb_get_document","arguments":{"document_id":"local-markdown:runbook.md","toc_only":true}}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"kb_list_categories","arguments":{}}}
{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"kb_search_api","arguments":{"endpoint":"quartzengine"}}}
{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"kb_search_error","arguments":{"error_code":"quartzengine"}}}
{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"kb_search_code","arguments":{"path":"runbook","ext":"md","query":"quartzengine"}}}
{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"kb_fetch","arguments":{"url":"file:///runbook.md","max_chars":20}}}
JSONL
```

실습은 기본 도구 8개를 호출한다. 7–9번 요청은 같은 실습 문서에서 인수 처리 방식을 확인한다. 실제 API 검색에는 경로를, 오류 검색에는 오류 코드를 넣는다.

한 줄에 JSON 하나를 보낸다. 알림에는 응답이 없다. `id`로 응답을 대응시키고 `error`와 `result.isError`를 먼저 본다. `result.structuredContent`가 있으면 사용하고, 필요하면 `result.content[].text`의 JSON을 읽는다.

| 도구 | 주요 인수와 용도 |
|---|---|
| `kb_search` | `query`로 문서를 찾는다 |
| `kb_search_api` | `endpoint`로 API를 찾는다 |
| `kb_search_error` | `error_code`로 오류 문서를 찾는다 |
| `kb_search_code` | `symbol`, `path`, `ext`로 코드를 찾는다 |
| `kb_list_categories` | `source_id` 등으로 분류 목록을 좁힌다 |
| `kb_get_document` | `document_id`가 필수다. `toc_only:true`로 목차를 먼저 본다 |
| `kb_get_section` | `document_id`와 `section_id`가 필수다. `cursor`로 이어 읽는다 |
| `kb_fetch` | `url`이 필수다. 웹 페이지처럼 문서 전체를 쪽 단위로 읽는다 |
| `kb_get_config` | 선택 도구다. `document_id` 또는 정확한 상대 경로 `path`와 구조 경로 `segments`를 받는다 |

검색 도구는 `category`, `language`, `source_id`, `tags`를 `arguments` 바로 아래에 둔다. `limit`은 1–100이다. `kb_get_document`는 기본 16,000자까지 반환한다. 긴 문서는 목차에서 섹션을 골라 이어 읽는다. 문서와 섹션의 `max_chars`는 1–100,000이다.

`kb_fetch`는 웹 검색 뒤 페이지를 읽는 도구를 대신한다. `url`에는 문서 ID, 검색 결과나 문서의 `source_uri`(`file:///runbook.md`, `api://...`), 소스 기준 상대 경로 중 하나를 넣는다. Markdown 원문이 있으면 Markdown(`format:"markdown"`)을, 없으면 본문 텍스트를 돌려준다. 기본 16,000자씩 읽으며, 응답의 `next_start_index`를 다음 요청의 `start_index`로 넘기다 `null`이 되면 끝이다. 첫 쪽에만 목차(`sections`)가 붙는다. 같은 경로가 여러 소스에 있으면 후보 문서 ID를 알려 주는 오류를 반환하므로 그중 하나로 다시 요청한다. 권한이 없는 문서는 경로나 `source_uri`로 찾지 않는다. DB 행처럼 파일 경로가 없는 문서는 `document_id`로 읽는다. 전체 스키마는 [도구 정의](../internal/agent/protocol.go)를 참조한다.

### JSON·YAML 설정 조회

[실행 설정](configuration.md)에 파서 경로를 지정한다. 다음 요청은 첫 노드의 포트를 읽는다.

```json
{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"kb_get_config","arguments":{"path":"config/app.yaml","segments":["app","nodes",0,"port"]}}}
```

`segments`에는 객체 키와 0부터 시작하는 배열 번호를 1~32개 넣는다. 키는 1~256자다. 식은 실행하지 않는다. 응답의 `document_id`, `path`, `segments`가 근거다. `type`은 원래 자료형이고 `value`는 조회한 값이다.

- `status`가 `value`면 값이 있다. `null`은 명시한 널 값이다. `missing`은 키나 원소가 없다는 뜻이다. `type_mismatch`는 경로와 자료형이 맞지 않을 때 나온다.
- YAML 문서가 여러 개면 `multiple_documents`, 구문 오류면 `parse_error`를 반환한다.
- 읽을 수 없는 문서와 없는 문서는 모두 `not_found`다. `ambiguous_path`면 문서 ID로 다시 조회한다.
- 파서가 없으면 `tool_missing`, 지원하지 않는 형식이면 `unsupported_format`이다. 실행 실패는 `tool_error`, 시간 초과는 `timeout`이다. 크기를 넘으면 `input_limit` 또는 `output_limit`을 반환한다.

비밀번호·토큰·키 등 민감한 이름 아래의 값과 인증 정보가 든 URL은 `***`로 가린다. 객체와 배열 안에도 적용한다. 이름으로 판별하므로 다른 이름에 담긴 비밀은 노출될 수 있다. 다른 검색 도구와 원문에는 이 처리를 적용하지 않는다.

## 근거 묶음 받기

검색 도구에 `max_tokens`(200–32000)를 주면 결과 목록 대신 검색어가 가장 많이 나온 섹션의 본문을 한도 안에서 묶어 준다. 권장값은 2000이다. [평가 기록](../eval/evidence/README.md)에 근거가 있다.

```json
{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"kb_search","arguments":{"query":"client_max_body_size","tags":["nginx"],"max_tokens":2000}}}
```

`evidence`에는 문서 ID, 섹션 ID, 경로, 줄 범위와 `text`가 있다. 본문이 같은 다른 문서는 `same_text`에 모은다. 자리가 없어 뺀 결과는 `not_included`에 최대 5건 적는다. 표는 머리글과 함께, 코드 블록은 닫는 줄과 함께 자른다. `text`가 섹션 중간에서 시작하면 `cursor`가, 끝까지 담지 못하면 `next_cursor`가 있다. 이어 읽을 때는 이 값을 `kb_get_section`의 `cursor`에 넣는다.

토큰 수는 글자 종류로 추정하며 실제보다 많게 잡는다. `live`와 함께 쓸 수 없다.

## 호출 검색

`DOK3_AST_GREP_PATH`를 설정하고 실행 파일을 찾으면 `kb_search_code`에 `call`이 나타난다.
`call`을 생략하면 기존 검색 결과를 그대로 돌려준다.

```json
{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"kb_search_code","arguments":{"language":"go","call":"os.ReadFile","limit":20}}}
```

`call`에는 수신자와 메서드 이름을 점으로 잇는다. 각 이름은 영문자나 밑줄로 시작한다.
숫자도 둘째 글자부터 허용한다. 이름마다 최대 128자다. 규칙과 수정 옵션은 받지 않는다.

`query`를 생략하면 메서드 이름으로 후보를 찾는다. `page`와 `limit`은 후보 파일에 적용한다.
서버는 읽기 권한과 버전을 다시 확인한다. 저장한 Java·Go 본문만 표준 입력으로 보낸다.
파일당 1 MiB, 요청당 입력 8 MiB와 출력 예산 2 MiB를 적용한다. 검사 시간은 총 3초다.

`candidates`는 확인한 후보 수다. `unsupported`는 그중 지원하지 않는 파일 수다.
`sites`에는 호출마다 파일(`file`), 줄(`line`), 바이트 열(`column`), 호출문(`text`)이 담긴다.
줄과 열은 저장한 본문에서 1부터 센다. 타입은 구분하지 않는다.

| `status` | 의미 |
|---|---|
| `ok` | 검사를 마쳤다. 호출이 없으면 `sites`는 `[]`다 |
| `disabled`, `missing_tool` | 경로를 설정하지 않았거나 실행 파일을 찾지 못했다 |
| `unsupported_language` | 지원하지 않는 언어나 파일을 건너뛰었다 |
| `timeout`, `limit_exceeded`, `tool_error` | 시간 초과, 용량 초과 또는 실행 오류로 중단했다. 앞서 찾은 호출만 담긴다 |

## HTTP MCP와 A2A

서버에 등록한 토큰을 클라이언트 환경 변수 `MCP_KEY`에서 읽는다. 실습 서버 기본 설정에서는 두 POST 요청이 401을 반환한다. [토큰 설정](configuration.md) 후 실행한다.

<!-- check: http -->
```sh
curl -sS "$base/mcp" -H "Authorization: Bearer ${MCP_KEY:?}" \
  --json '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
curl -sS "$base/.well-known/agent.json"
curl -sS "$base/a2a" -H "Authorization: Bearer ${MCP_KEY:?}" \
  --json '{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"demo","message":{"parts":[{"type":"text","text":"quartzengine"}]}}}'
```

MCP는 위 JSONL의 요청을 한 건씩 POST한다. 인증한 `GET /mcp`는 405를 반환한다. A2A 결과는 `result.artifacts[].parts[].data`에서 읽는다. `tasks/get`에 `params: {"id":"demo"}`를 보내면 보관 중인 작업을 조회한다.

## ACP

<!-- check: acp -->
```sh
curl -sS "$base/acp" --json '{"action":"search","query":"quartzengine","limit":1}'
curl -sS "$base/acp" --json '{"action":"get_document","document_id":"local-markdown:runbook.md","toc_only":true}'
curl -sS "$base/acp" --json '{"action":"get_section","document_id":"local-markdown:runbook.md","section_id":"runbook"}'
curl -sS "$base/acp" --json '{"action":"fetch","url":"runbook.md","max_chars":20}'
```

응답의 `kind`에 따라 `search`, `document`, `section`, `fetch`를 읽는다. 표준 입출력에서도 [같은 요청 형식](../internal/agent/acp.go)을 한 줄씩 보낸다. 표준 입출력 응답은 `ok`를 확인한 뒤 `data` 또는 `error`를 읽는다.

---

이전 · [파일 형식과 OCR](formats.md)　|　다음 · [컨테이너 배포](deploy.md)
