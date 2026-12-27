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
| `DOK3_ENABLE_ADMIN` | 기본 `false`. 켜면 IPv4 루프백 주소가 필요하다 |
| `DOK3_ALLOW_NON_LOOPBACK_BIND` | 기본 `false`. 소스 폴더 사용 시 외부 주소 바인딩을 허용한다. 관리자 모드의 제한은 유지된다 |
| `DOK3_FAST_STARTUP` | 기본 `true`. 색인 복구에 성공하면 백그라운드에서 변경분을 반영한다 |
| `DOK3_REFRESH_INTERVAL_SECS` | 양수이면 주기적으로 갱신한다. 입력과 데이터 경로가 모두 필요하다 |
| `DOK3_ANALYZER_PROFILE` | `builtin`, `lindera`, `nori-mixed`, `nori-discard` 중 선택한다. 프로필을 생략하면 기본은 `builtin`이며 사전 경로를 지정한 경우 `nori-mixed`를 사용한다 |
| `DOK3_DICT_PATH`, `DOK3_USER_DICT_PATH`, `DOK3_SYNONYMS_PATH` | 사전, 사용자 사전, 동의어 파일 경로 |
| `DOK3_CLASSIFIER_ENDPOINT`, `DOK3_CLASSIFIER_MODEL` | 선택한 분류 서버와 모델. [분류기](../internal/classifier/)는 루프백 또는 RFC 1918 사설 주소의 HTTP만 허용한다 |
| `DOK3_OCR_ENDPOINT` | 글자가 없는 PDF 쪽과 PNG·JPEG 파일을 읽을 비전 모델 서버. 비우면 OCR을 끈다. 루프백 또는 RFC 1918 사설 주소의 HTTP만 허용한다. 자세한 동작은 [README](../README.md#ocr-on-prem-vision-model)를 참조한다 |
| `DOK3_OCR_MODEL`, `DOK3_OCR_API_KEY`, `DOK3_OCR_PROMPT` | 모델 이름, Bearer 키, 그림과 함께 보낼 지시문. `DOK3_OCR_ENDPOINT` 없이 정하면 시작하지 않는다 |
| `DOK3_OCR_CONCURRENCY`, `DOK3_OCR_TIMEOUT_SECS`, `DOK3_OCR_MAX_PAGES` | 동시 요청 수(기본 2), 쪽마다 기다릴 초(기본 120), PDF 하나에서 읽을 최대 쪽수(기본 50) |

## REST 인증

`DOK3_AUTH_MODE`의 기본값은 `public`이다. 이 모드에서 관리 기능을 켜면 기본 호출자가 `local-admin`이 된다. 여러 사용자가 접근하는 환경에서는 호출자별 권한을 확인한다.

- `bearer`는 `DOK3_AUTH_TOKENS`에서 `token:subject:scope1,scope2[:admin]` 형식을 읽는다. 여러 항목은 세미콜론으로 구분한다. 클라이언트는 `Authorization: Bearer` 뒤에 토큰을 보낸다.
- `trusted_header`는 `DOK3_AUTH_USER_HEADER`와 `DOK3_AUTH_GROUPS_HEADER`를 읽는다. 기본 헤더는 `X-Auth-User`와 `X-Auth-Groups`다. 신뢰하는 프록시가 이 값을 덮어쓰는 환경에서 사용한다.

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

이전 · [REST API](rest.md)　|　다음 · [내부 구조](architecture.md)
