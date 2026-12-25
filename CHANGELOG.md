# 변경 이력

## [Unreleased]

- CI runs `buildcheck` and the REST conformance suite on Windows, macOS, Ubuntu and Rocky Linux 9.8, and `buildcheck` cross-compiles all three operating systems (#34).

## [0.1.1] - 2026-12-26

- `CHANGELOG.md`·`frontend/package.json`과 동기화된 `cmd/dok3search/version.go` 및 `dok3search --version` 플래그를 추가했습니다.
- Windows 환경에서 `go run ./scripts/go/buildcheck`와 프론트엔드 테스트(`vitest`)를 검증했습니다.

## [0.1.0]

- 순수 Go·무의존성(`CGO_ENABLED=0`) `DOK3IDX3` mmap 검색 엔진, 문서 파서, MCP/ACP/A2A 에이전트 프로토콜을 제공합니다.
- `dok3search-rs` 호환 REST API 및 SPA 프론트엔드(`frontend/`)를 포함합니다.
- Windows 폐쇄망 `cmd.exe` 빌드·실행 스크립트와 네이티브 Windows SCM 서비스(`--windows-service`)를 지원합니다.
