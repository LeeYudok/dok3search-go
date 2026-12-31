# 변경 이력

## [Unreleased]

## [0.4.0] - 2027-01-01

- `DOK3_LOG_FILE` 을 정하면 모든 운영체제에서 로그 파일을 남깁니다. 크기와 보관 개수를 제한하며 Windows 서비스 로그에도 적용합니다 (#60).
- MCP 도구 `kb_fetch` 와 ACP 동작 `fetch` 로 문서 전체를 쪽 단위로 이어 읽습니다. 문서 ID, `source_uri`, 상대 경로를 받습니다 (#50).
- 질문에 적은 제품과 버전(`JDK 8 …`)을 버전 폴더 태그(`java8`)에 연결해 그 문서 안에서만 검색합니다. 버전이 없거나 모호하면 좁히지 않습니다. `auto_scope: false` 로 끌 수 있습니다 (#51).
- `query_rewrite: true` 를 보내면 한국어 질문의 결과가 부족할 때 조사와 질문 표현을 뺀 검색어로 다시 찾습니다. 식별자·오류 코드·인용구는 남깁니다. 기본은 꺼져 있습니다 (#52).
- `DOK3_EMBEDDING_ENDPOINT`를 설정하면 `semantic`과 `hybrid` 검색에 로컬 임베딩 모델을 씁니다. 기본은 내장 해시 임베딩입니다 (#57).
- MCP 검색 도구에 `max_tokens`를 주면 결과 목록 대신 근거 본문을 한도 안에서 묶어 줍니다 (#53).
- `DOK3_LIVE_FD`와 `DOK3_LIVE_RG`를 설정하고 검색 요청에 `live`를 켜면 색인 갱신 전에 바뀐 파일도 찾습니다. 기본은 꺼져 있습니다 (#55).
- `DOK3_AST_GREP_PATH`를 설정하면 `kb_search_code`의 `call`로 Java·Go 호출 위치를 찾습니다. 기본은 꺼져 있습니다 (#54).
- `hybrid` 검색에서 `fusion: "rrf"` 로 순위 기반 결합을 고를 수 있습니다. 기본은 기존 점수 결합입니다 (#58).
- 선택형 MCP 도구 `kb_get_config`로 JSON·YAML 설정의 값과 근거 경로를 조회합니다. 민감한 값은 가립니다 (#56).

## [0.3.0] - 2026-12-28

- `DOK3_OCR_ENDPOINT` 를 정하면 글자가 없는 스캔 PDF 쪽과 PNG·JPEG 파일을 사내 비전 모델로 읽어 색인합니다. `nk` 로 변환한 PDF 에도 적용됩니다 (#22).

## [0.2.0] - 2026-12-27

- `narak-go` 의 `nk` 가 있으면 HWP·HWPX·XLSX 같은 문서를 Markdown 으로 바꿔 색인합니다. 이 형식들을 `extra_extensions` 에도 넣을 수 있습니다 (#33).
- 문서에서 뽑은 그림을 API 로 내보내고, 화면에서 PDF 를 바로 봅니다.
- 오타 검색이 한글을 자모로 풀어 비교합니다.
- `kb_search` 에 `path` 인자를 추가했습니다. `DOK3_SOURCE_DIR` 아래 폴더마다 말뭉치 이름을 붙입니다 (#41).
- 건너뛴 파일 때문에 주기 색인이 끝없이 다시 돌던 문제를 고쳤습니다 (#38).
- HTML 의 메뉴·머리말·꼬리말을 색인에서 빼고, YAML 앞머리와 MDX 를 바르게 읽습니다 (#39, #40).
- 색인 저장에 실패하면 문서·저널·세대를 함께 되돌립니다 (#26).
- n-gram 색인의 중복 계산과 바뀐 것이 없을 때의 디스크 쓰기를 없앴습니다. 응답 압축과 캐시 헤더도 가볍게 했습니다 (#42, #43, #44).
- 컨테이너 이미지(`Dockerfile`)를 추가했습니다 (#46). 프런트엔드 패키지 관리자를 npm 에서 pnpm 으로 바꿨고, 이미지도 pnpm 으로 빌드합니다 (#48).
- Windows·macOS·Ubuntu·Rocky Linux 9.8 에서 `buildcheck` 와 REST 적합성 검사를 돌립니다 (#23, #34).

## [0.1.1] - 2026-12-26

- `CHANGELOG.md`·`frontend/package.json`과 동기화된 `cmd/dok3search/version.go` 및 `dok3search --version` 플래그를 추가했습니다.
- Windows 환경에서 `go run ./scripts/go/buildcheck`와 프론트엔드 테스트(`vitest`)를 검증했습니다.

## [0.1.0]

- 순수 Go·무의존성(`CGO_ENABLED=0`) `DOK3IDX3` mmap 검색 엔진, 문서 파서, MCP/ACP/A2A 에이전트 프로토콜을 제공합니다.
- `dok3search-rs` 호환 REST API 및 SPA 프론트엔드(`frontend/`)를 포함합니다.
- Windows 폐쇄망 `cmd.exe` 빌드·실행 스크립트와 네이티브 Windows SCM 서비스(`--windows-service`)를 지원합니다.
