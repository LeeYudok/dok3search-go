[홈](index.md) / 운영과 진단

# 운영 상태 확인과 장애 진단

[빠른 시작](quickstart.md)의 `base`와 `api`를 사용한다. 먼저 조회 요청으로 범위를 좁힌다.

<!-- check: health -->
```sh
curl -sS "$base/health/ready"
curl -sS "$base/metrics"
curl -sS "$api/auth/me"
```

`mode`, `document_count`, `snapshot.generation_id`와 호출자의 `allowed_scopes`를 기록한다. 빠른 시작 모드에서는 서버가 준비된 뒤에도 백그라운드 갱신이 진행될 수 있다.

## 검색 결과가 없을 때

1. 접근 범위를 확인한다. REST와 에이전트 요청이 같은 범위를 보는지 [인증 설정](configuration.md)에서 비교한다.
2. 수집 여부를 확인한다. [파일 경로 조회](search.md)에서 `include_body:true`로 실제 색인 본문을 읽는다. 해당 파일이 없다면 서버 경로, 읽기 권한, 추가 확장자를 점검한다.
3. 검색 조건을 확인한다. 필터를 빼고 짧은 고유명으로 검색한다. `POST /api/v1/search/analyze`에서 분석 결과를 확인한다. 함수 이름은 `search_mode`를 `ident`로 바꿔 비교한다.
4. 갱신 여부를 확인한다. 관리자는 아래 요청으로 `last_error`, `skipped_files`, `state`, `active_generation`을 확인한다.

<!-- check: jobs -->
```sh
curl -sS "$api/sources"
curl -sS "$api/index/jobs"
```

누락 원인을 고친 뒤 [해당 소스만 재색인](sources.md)한다. 원본과 검색 결과의 문장, 다른 소스의 대표 문서까지 확인한다.

## 증상별 대응

| 증상 | 확인과 조치 |
|---|---|
| 서버 시작 직후 종료 | 터미널이나 [로그 파일](configuration.md#로그-파일)에서 시작 로그의 설정 이름을 확인한다. 포트 충돌, 데이터 경로만 지정한 경우, 관리자 모드의 바인딩 제한을 점검한다 |
| 관리자 요청이 403 | `auth/me`의 `is_admin`과 브라우저 Origin을 확인한다 |
| MCP가 401 또는 405 | 전용 토큰 등록과 Bearer 헤더를 확인하고 JSON-RPC를 POST한다 |
| `invalid search cursor` | 기존 커서를 버리고 바뀐 조건으로 1페이지부터 조회한다 |
| 파일이 바뀌었는데 이전 내용이 보임 | 최근 작업과 리비전을 확인한다. 파일 크기와 변경 시각이 같으면 해당 소스에 `full`을 사용한다 |
| SQLite 수집 실패 | 서버 실행 계정의 `PATH`에서 `sqlite3`를 찾고 DB 경로와 SELECT 결과 열 이름을 확인한다 |
| 전체 색인 중 메모리 증가 | [측정 조건](../BENCHMARK.md)을 비교한다. `GOMEMLIMIT`은 Go 런타임의 소프트 한도이므로 프로세스 메모리가 이를 넘을 수 있다 |

## 재시작과 복구 점검

1. 중지 전에 대표 검색어와 문서 ID, 활성 세대, 소스 목록을 기록한다.
2. 서버 종료를 확인하고 데이터 디렉터리 전체를 별도 경로에 보존한다. 입력 파일과 DB는 별도로 백업한다.
3. 동일한 실행 파일과 설정으로 재시작한다. 복구 시험은 데이터 사본과 별도 포트를 사용한다.
4. 준비 응답과 시작 후 색인 작업을 확인한다. 대표 검색어로 문서를 찾고 섹션 본문을 대조한다.

[Manager.Rollback](../internal/indexmgr/manager.go)은 내부 메서드다. [REST 경로](rest.md)에는 세대 전환 요청이 없다. 복구 실패 시 원본 데이터를 보존하고 시작 로그와 세대 정보를 함께 조사한다.

---

이전 · [내부 구조](architecture.md)　|　다음 · [개발과 검증](development.md)
