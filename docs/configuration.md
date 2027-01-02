[홈](index.md) / 설정과 권한

# 실행 설정과 접근 권한

환경 변수는 프로세스를 시작할 때 읽는다. [서버 설정](../cmd/dok3search/config.go)과 [인증 구현](../internal/auth/auth.go)이 기준이다.

## 실행 모드 선택

| 필요한 동작 | 설정 |
|---|---|
| 예제 문서로 기능 확인 | `DOK3_SOURCE_DIR`과 `DOK3_DATA_DIR`을 비운다. `DOK3_DESIGN_DIR`로 초기 문서 경로를 지정할 수 있다 |
| 폴더를 한 번 읽어 메모리에서 검색 | `DOK3_SOURCE_DIR`만 지정한다 |
| 재시작 후 색인 복구와 소스 관리 | `DOK3_SOURCE_DIR`과 `DOK3_DATA_DIR`에 서로 다른 경로를 지정한다. 관리 기능은 별도로 켠다 |

데이터 디렉터리는 입력 폴더 밖에 둔다. `DOK3_DATA_DIR`만 지정하면 시작에 실패한다.

## 서버와 색인

포트는 1–65,535 중에서 고른다. 불리언 설정은 `true`, `false`, `1`, `0`으로 지정한다. 주기 갱신을 끄려면 `DOK3_REFRESH_INTERVAL_SECS`를 비운다. 숫자 0을 넣으면 시작에 실패한다.

| 환경 변수 | 의미 |
|---|---|
| `DOK3_BIND`, `DOK3_PORT` | 기본 `127.0.0.1`, `8080` |
| `DOK3_STATIC_DIR` | 웹 화면을 제공할 정적 파일 경로. 비우면 작업 폴더의 `frontend/dist`(빌드는 [개발과 검증](development.md))를 쓴다 |
| `DOK3_MANUAL_DIR` | `/docs/latest/`에서 보여 줄 매뉴얼 사이트 경로. 비우면 작업 폴더의 `website/dist`([만드는 방법](../website/README.md))를 쓴다 |
| `DOK3_ENABLE_ADMIN` | 기본 `false`. 켜면 IPv4 루프백 주소가 필요하다 |
| `DOK3_ADMIN_TOKEN` | 관리자 토큰. 비우면 기능을 끈다. 32바이트 이상이어야 하며 바인딩 주소와 관계없이 쓸 수 있다. 요청은 `X-Admin-Token` 헤더로 보낸다 |
| `DOK3_ALLOW_NON_LOOPBACK_BIND` | 기본 `false`. 소스 폴더 사용 시 외부 주소 바인딩을 허용한다. 관리자 모드의 제한은 유지된다 |
| `DOK3_FAST_STARTUP` | 기본 `true`. 색인 복구에 성공하면 백그라운드에서 변경분을 반영한다 |
| `DOK3_REFRESH_INTERVAL_SECS` | 양수이면 주기적으로 갱신한다. 입력과 데이터 경로가 모두 필요하다 |
| `DOK3_ANALYZER_PROFILE` | `builtin`, `lindera`, `nori-mixed`, `nori-discard` 중 선택한다. 프로필을 생략하면 기본은 `builtin`이며 사전 경로를 지정한 경우 `nori-mixed`를 사용한다. 한국어 문장으로 찾으려면 사전과 함께 `nori-discard`를 권한다. [한국어 사전](search.md#한국어-사전으로-찾기)을 참조한다 |
| `DOK3_DICT_PATH`, `DOK3_USER_DICT_PATH`, `DOK3_SYNONYMS_PATH` | 사전, 사용자 사전, 동의어 파일 경로 |
| `DOK3_CLASSIFIER_ENDPOINT`, `DOK3_CLASSIFIER_MODEL` | 선택한 분류 서버와 모델. [분류기](../internal/classifier/)는 루프백 또는 RFC 1918 사설 주소의 HTTP만 허용한다 |
| `DOK3_EMBEDDING_ENDPOINT`, `DOK3_EMBEDDING_MODEL`, `DOK3_EMBEDDING_API_KEY` | `semantic`과 `hybrid` 검색에 쓸 임베딩 서버(OpenAI 호환), 모델 이름, Bearer 키. 비우면 내장 해시 임베딩을 쓴다. 루프백 또는 RFC 1918 사설 주소의 HTTP만 허용한다. [임베딩 모델](search.md#임베딩-모델로-찾기)을 참조한다 |
| `DOK3_EMBEDDING_DIMENSIONS`, `DOK3_EMBEDDING_TIMEOUT_SECS` | 벡터에서 쓸 앞쪽 차원 수(기본 1024), 문서 16건을 보내고 기다릴 초(기본 120) |
| `DOK3_AST_GREP_PATH` | 신뢰하는 ast-grep 실행 파일의 절대 경로. 비우면 호출 검색을 끈다. 파일이 없어도 기존 검색은 동작한다. [호출 검색](agents.md#호출-검색)을 참조한다 |
| `DOK3_JQ_PATH`, `DOK3_YQ_PATH` | 각각 JSON용 jq와 YAML용 mikefarah yq의 절대 경로다. 기본값은 비어 있다 |
| `DOK3_NARAK_BIN` | HWP·HWPX·Office·PDF를 Markdown으로 바꿀 `nk`(narak-go) 경로. 비우면 `dok3search`와 같은 폴더, `PATH` 순으로 찾는다. `off`면 쓰지 않는다. `nk` 버전이 바뀌면 다음 반영 때 해당 문서를 다시 변환한다. 컨테이너 이미지에는 들어 있다 |
| `DOK3_OCR_ENDPOINT` | 글자가 없는 PDF 쪽과 PNG·JPEG 파일을 읽을 비전 모델 서버. 비우면 OCR을 끈다. 루프백 또는 RFC 1918 사설 주소의 HTTP만 허용한다. 자세한 동작은 [README](../README.md#ocr-on-prem-vision-model)를 참조한다 |
| `DOK3_OCR_MODEL`, `DOK3_OCR_API_KEY`, `DOK3_OCR_PROMPT` | 모델 이름, Bearer 키, 그림과 함께 보낼 지시문. `DOK3_OCR_ENDPOINT` 없이 정하면 시작하지 않는다 |
| `DOK3_OCR_CONCURRENCY`, `DOK3_OCR_TIMEOUT_SECS`, `DOK3_OCR_MAX_PAGES` | 동시 요청 수(기본 2), 쪽마다 기다릴 초(기본 120), PDF 하나에서 읽을 최대 쪽수(기본 50) |

[설정 조회 도구](agents.md)는 지정한 실행 파일이 하나라도 있을 때만 목록에 나온다. 로컬 폴더 소스의 `extra_extensions`에 필요한 확장자(`json`, `yaml`, `yml`)를 넣고 색인한다. 신뢰하는 실행 파일만 지정한다. jq 1.8.2와 yq 4.55.1로 확인했다.

저장한 본문을 표준 입력으로 보낸다. 입력과 파서 출력은 각각 1 MiB까지 허용한다. 실행 시간은 2초로 제한한다.

## 로그 파일

기본은 터미널(표준 출력과 표준 오류)에만 쓴다. `DOK3_LOG_FILE`을 정하면 같은 내용을 파일에도 남긴다. Windows 서비스는 정하지 않아도 `DOK3_DATA_DIR` 아래 `logs/dok3search-service.log`에 남긴다.

| 변수 | 용도 |
|---|---|
| `DOK3_LOG_FILE` | 로그 파일 경로. 상위 폴더가 없으면 만든다. `DOK3_SOURCE_DIR` 안은 로그가 검색되므로 거부한다 |
| `DOK3_LOG_MAX_MB` | 파일 하나의 최대 크기(기본 10). 넘으면 `.1`로 바꾸고 새 파일을 만든다 |
| `DOK3_LOG_KEEP` | 보관할 이전 파일 수(기본 5). 번호가 클수록 오래된 파일이다 |
| `DOK3_LOG_REQUESTS` | `true`면 HTTP 요청마다 한 줄을 파일에만 남긴다. 기본은 꺼져 있다 |

```text
2027-01-01T09:00:00.000+09:00 INFO request method=POST route=/api/v1/search status=200 bytes=1532 ms=3.2
```

요청 줄에는 메서드, 정해진 경로 이름, 상태, 크기, 시간만 남긴다. 검색어, 토큰, 문서 ID와 본문은 남기지 않는다. 오류 줄에는 파일 경로가 들어갈 수 있으므로 로그의 읽기 권한을 관리한다.

파일을 열거나 쓸 수 없으면 표준 오류에 한 번 알리고 1분마다 다시 시도한다. 그동안 검색은 계속한다. 관리 화면에서 등록하는 소스 폴더 안에도 로그를 두지 않는다. 프로세스를 여러 개 띄우면 파일을 따로 지정한다. 설정 오류는 로그를 열기 전에 나므로 터미널에만 나온다.

## 갱신 전 파일 검색

기본값은 꺼져 있다. `DOK3_LIVE_FD`와 `DOK3_LIVE_RG`에 각각 `fd`와 `rg`의 절대 경로를 지정한다.
시작할 때 두 도구를 실행할 수 있어야 한다. 요청에도 `"live":true`를 넣는다.

`local_dir` 소스를 등록할 때 `acl_scope`를 생략하면 `public`을 쓴다.
권한 범위가 다른 폴더는 서로 겹치지 않게 둔다.
기능을 켜면 색인과 직접 검색 모두 파일 심볼릭 링크를 건너뛴다.
직접 검색은 수정 시각이나 크기가 달라진 UTF-8 텍스트와 새 파일만 읽는다.
요청당 도구 실행 시간은 3초, 경로 목록은 2 MiB로 제한한다.
본문은 파일당 2 MiB, 합계 16 MiB, 최대 256개까지 읽는다.
[측정 결과](../eval/live/README.md)를 참고한다.

## REST 인증

`DOK3_AUTH_MODE`의 기본값은 `public`이다. 이 모드에서 `DOK3_ENABLE_ADMIN=true`를 켜면 기본 호출자가 `local-admin`이 된다. `DOK3_ADMIN_TOKEN`만 정하면 기본 호출자는 익명 공개로 남는다. 여러 사용자가 접근하는 환경에서는 호출자별 권한을 확인한다.

- `bearer`는 `DOK3_AUTH_TOKENS`에서 `token:subject:scope1,scope2[:admin]` 형식을 읽는다. 여러 항목은 세미콜론으로 구분한다. 클라이언트는 `Authorization: Bearer` 뒤에 토큰을 보낸다.
- `trusted_header`는 `DOK3_AUTH_USER_HEADER`와 `DOK3_AUTH_GROUPS_HEADER`를 읽는다. 기본 헤더는 `X-Auth-User`와 `X-Auth-Groups`다. 신뢰하는 프록시가 이 값을 덮어쓰는 환경에서 사용한다.

### 관리자 토큰

`DOK3_ENABLE_ADMIN=true`는 IPv4 루프백 주소에서만 켤 수 있다. 컨테이너처럼 모든 주소에서 요청을 받는 서버에서는 `DOK3_ADMIN_TOKEN`으로 관리 기능을 연다. 값은 `openssl rand -hex 32`로 만든다. 32바이트보다 짧으면 서버가 시작하지 않으며, 오류에 값을 남기지 않는다.

관리 화면(`/admin`)은 토큰을 묻는다. API는 `X-Admin-Token` 헤더로 보낸다. 토큰이 없으면 `admin_token_required`, 틀리면 `invalid_admin_token` 코드로 401을 돌려준다. 토큰은 검색과 문서 조회의 권한을 바꾸지 않는다.

## REST와 HTTP 에이전트 인증 실습

`DOK3_MCP_AUTH_TOKENS`는 REST와 별개로 같은 형식을 사용한다. [빠른 시작](quickstart.md)의 서버를 종료한 뒤 같은 셸에서 아래처럼 재시작한다. `openssl`은 실습용 임시 키를 만들 때만 사용한다.

<!-- check: restart -->
```sh
REST_KEY=$(openssl rand -hex 32)
MCP_KEY=$(openssl rand -hex 32)
DOK3_AUTH_MODE=bearer DOK3_AUTH_TOKENS="${REST_KEY}:reader:public" \
DOK3_MCP_AUTH_TOKENS="${MCP_KEY}:manual:public" \
  DOK3_BIND=127.0.0.1 DOK3_PORT=18273 \
  DOK3_SOURCE_DIR="$lab/input" DOK3_DATA_DIR="$lab/data" \
  "$lab/server" &
server_pid=$!
```

시작 로그가 나오면 REST 키로 호출자를 확인한다. 아래 예제에서는 `subject`가 `reader`이고 `is_admin`은 `false`다.

<!-- check: bearer -->
```sh
curl -sS "$api/auth/me" -H "Authorization: Bearer ${REST_KEY:?}"
```

`subject`, `allowed_scopes`, `is_admin`을 확인한다. 토큰 값은 문서와 로그에 남기지 않는다.

이제 [HTTP MCP와 A2A 예제](agents.md)를 실행한다. `/mcp`와 `/a2a`는 토큰을 검사한 뒤 공개 범위로 검색한다. `/acp`도 공개 범위로 처리하며 같은 토큰 검사를 거치지 않는다. [HTTP 어댑터](../internal/agent/http.go)에서 경로별 차이를 확인할 수 있다. 실습이 끝나면 `kill "$server_pid"`를 실행하고 `unset MCP_KEY REST_KEY`로 키를 지운다.

---

이전 · [컨테이너 배포](deploy.md)　|　다음 · [보안](security.md)
