[홈](index.md) / 빠른 시작

# 문서 한 건으로 검색 서버 실행하기

저장소 루트에서 Go 1.24 이상과 `curl --json`을 지원하는 셸 환경을 사용한다. Windows에서는 [빌드와 콘솔 실행](../deploy/windows/README.md)을 따른다. 아래 명령은 macOS와 Linux용이다. 기존 `DOK3_*` 설정이 없는 터미널에서 실행한다.

## 1. 독립된 실습 서버 만들기

<!-- check: start -->
```sh
lab=$(mktemp -d)
mkdir "$lab/input"
printf '# Runbook\n\nRestart quartzengine on Friday.\n' > "$lab/input/runbook.md"
CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go build -o "$lab/server" ./cmd/dok3search
DOK3_BIND=127.0.0.1 DOK3_PORT=18273 DOK3_ENABLE_ADMIN=true \
  DOK3_SOURCE_DIR="$lab/input" DOK3_DATA_DIR="$lab/data" \
  "$lab/server" &
server_pid=$!
base=http://127.0.0.1:18273
api="$base/api/v1"
```

`listening` 로그를 기다린다. 포트 충돌이 나면 서버와 `base`의 포트를 함께 바꾼다. 실습에서는 소스 등록을 위해 로컬 관리자 기능을 켰다. 공용 장비에서는 [인증 설정](configuration.md)을 먼저 확인한다.

## 2. 준비 상태와 결과 확인하기

<!-- check: ready -->
```sh
curl -sS "$base/health/ready"
curl -sS "$api/search" --json '{"query":"quartzengine","limit":1}'
```

첫 응답에서 `status`가 `ready`이고 `document_count`가 1인지 확인한다. 두 번째 응답에서 필요한 필드만 추리면 다음과 같다.

```json
{"total_hits":1,"hits":[{"document_id":"local-markdown:runbook.md","matched_section_id":"runbook","title":"Runbook"}]}
```

## 3. 근거 확인하기

<!-- check: section -->
```sh
curl -sS "$api/documents/local-markdown:runbook.md/sections/runbook"
```

`text`에 `Restart quartzengine on Friday.`가 나온다. 답변에 출처를 붙인다.

> 금요일에 quartzengine을 재시작한다. 근거는 `runbook.md`의 Runbook 섹션 1–4행이다.

## 4. 실습 마치기

[소스 추가](sources.md)와 [에이전트 연동](agents.md)은 같은 셸의 `lab`, `base`, `api`를 사용한다. 실습을 모두 마친 뒤 이 서버만 종료한다.

<!-- check: stop -->
```sh
kill "$server_pid"
wait "$server_pid"
printf '실습 디렉터리 %s\n' "$lab"
```

파일은 출력한 임시 경로에 남는다. 다시 시작할 때 같은 입력 경로와 데이터 경로를 지정하면 저장한 색인을 사용한다.

---

이전 · [기능 한눈에](features.md)　|　다음 · [검색과 인용](search.md)
