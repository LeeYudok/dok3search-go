[홈](index.md) / 개발과 검증

# 코드 수정과 검증

[저장소 규칙](../AGENTS.md)과 [기계 판독용 규칙](../AGENTS.yaml)을 먼저 읽는다. 규칙 자체를 바꿀 때는 두 파일을 함께 갱신한다.

## 작업별 진입점

| 변경할 동작 | 먼저 읽을 곳 | 빠른 검증 |
|---|---|---|
| 파일 형식과 수집 | [parser](../internal/parser/), [indexer](../cmd/dok3search/indexer.go) | `go test ./internal/parser ./cmd/dok3search` |
| 토큰과 결과 순위 | [analyzer](../internal/analyzer/), [index](../internal/index/) | `go test ./internal/analyzer ./internal/index` |
| 영속화와 세대 전환 | [storage](../internal/storage/), [indexmgr](../internal/indexmgr/) | `go test ./internal/storage ./internal/indexmgr` |
| REST 요청과 권한 | [api](../internal/api/), [auth](../internal/auth/), [search](../internal/search/) | `go test ./internal/api ./internal/auth ./internal/search` |
| 에이전트 도구 | [protocol.go](../internal/agent/protocol.go), [agent_test.go](../internal/agent/agent_test.go) | `go test ./internal/agent` |
| 외부 데이터와 분류 | [connectors](../internal/connectors/), [classifier](../internal/classifier/) | `go test ./internal/connectors ./internal/classifier` |
| 웹 화면 | [frontend](../frontend/) — dok3search-rs 에서 가져온 SPA, REST 계약으로만 서버와 통신 | `pnpm --dir frontend install --frozen-lockfile && pnpm --dir frontend run build && pnpm --dir frontend test` |
| 문서 사이트 | [website](../website/) | `pnpm --dir website install --frozen-lockfile && pnpm --dir website run build` |

## 변경 전후에 지킬 조건

- [go.mod](../go.mod)에 외부 의존성을 추가하지 않는다. 배포용 빌드는 `CGO_ENABLED=0`을 쓴다.
- `internal/domain`은 표준 라이브러리만 사용하고 `os`와 `net/http`를 가져오지 않는다. HTTP 요청 해석은 어댑터에 둔다.
- `internal/`의 테스트 외 파일에서는 타입 위치의 `any`, `interface{}`, `panic` 호출, `func init()`을 사용하지 않는다.
- JSON 응답의 빈 배열은 `[]`로 직렬화한다. 새 필드가 있으면 빈 결과와 권한이 제한된 결과를 모두 검사한다.
- 파일을 교체할 때는 `Sync()`와 `Close()`를 마친 뒤 `os.Rename()`을 사용한다. `os.ErrPermission`이면 재시도한다. [파일 처리 구현](../internal/storage/fsutil.go)을 참조한다.

## 매뉴얼 검사

`go test -count=1 ./scripts/go/doccheck`는 파일 링크, 목차, JSON 예제, 환경 변수, HTTP 경로와 MCP 도구를 대조한다. 구조체 필드가 바뀌면 아래 명령으로 [필드 사전](fields.md)을 갱신하고 차이를 검토한다.

```sh
go test ./scripts/go/doccheck -run TestFields -update-manual
git diff -- docs/fields.md
```

[실습 검사](../scripts/check-manual.sh)는 문서에서 셸 명령을 읽어 실행한다. 신뢰하는 작업 사본에서 변경 내용을 검토한 뒤 `bash scripts/check-manual.sh`를 실행한다. Bash, Go, curl, jq, OpenSSL과 빈 로컬 포트가 필요하다. Ubuntu CI도 같은 명령을 실행한다. SQL 연동은 실습 검사에서 제외한다.

## 검색 기본값 판정 (PAE)

검색 기본값은 정답셋과 판정 기준을 먼저 정하고 측정한 뒤 결정한다. [pae](../scripts/go/pae/main.go)는 [정답셋과 원본 측정값](../eval/)만 읽어 적중률과 기준 충족 여부를 다시 계산한다. 근거와 기본값이 어긋나거나 측정값이 빠지면 종료 코드 1로 끝난다. 변이 테스트는 `go test ./scripts/go/pae`로 실행하며 전체 검증에도 들어 있다.

```sh
go run ./scripts/go/pae
```

## 전체 검증

저장소 루트에서 [CI](../.github/workflows/ci.yml)와 같은 명령을 실행한다.

```sh
go run ./scripts/go/buildcheck
```

[buildcheck](../scripts/go/buildcheck/)는 서식과 외부 의존성을 확인하고 `go vet`을 실행한다. 이어서 순수 Go로 빌드하고 Windows amd64용으로 교차 컴파일한다. 마지막으로 경쟁 상태와 [계층 규칙](../scripts/go/rulecheck/)을 검사한다. 마지막에 `buildcheck: ALL CHECKS PASSED`가 나오는지 확인한다. 경쟁 상태 검사에는 호스트의 C 컴파일러가 필요할 수 있으므로 셸 전체에 `CGO_ENABLED=0`을 강제하지 않는다.

API가 바뀌면 [실습](quickstart.md)을 새 임시 폴더에서 반복한다. 검색 결과의 ID를 그대로 사용해 섹션을 읽고, 변경한 요청과 응답을 [REST](rest.md)와 [도구 안내](agents.md)에 반영한다.

---

이전 · [내부 구조](architecture.md)　|　다음 · [홈](index.md)
