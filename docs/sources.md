[홈](index.md) / 소스와 색인

# 폴더와 데이터베이스 색인하기

[빠른 시작](quickstart.md)에서 실행한 영속 서버를 사용한다. `GET /api/v1/auth/me`의 `is_admin`이 참인지 확인한다. 경로는 서버 프로세스가 읽을 수 있어야 한다.

## 로컬 폴더 추가

<!-- check: register -->
```sh
curl -sS "$api/auth/me"
curl -sS "$api/sources"
mkdir "$lab/extra"
printf '<item>blueplanet</item>\n' > "$lab/extra/test.xml"
curl -sS "$api/sources" --json "{
  \"source_id\":\"extra\",\"label\":\"Extra\",\"kind\":\"local_dir\",
  \"path\":\"$lab/extra\",\"extra_extensions\":[\"xml\"]}"
curl -sS "$api/search" --json '{"query":"blueplanet","filters":{"source_id":"extra"}}'
```

서버는 새 폴더를 색인한 뒤 등록 결과를 반환한다. `document_count`와 `last_error`를 확인한다. `source_id`는 등록과 필터에 쓰는 키이고 `label`은 표시 이름이다. 이미 등록한 ID라면 아래 재색인 절차를 사용한다.

Markdown, TXT, LOG 및 지원하는 코드와 문서 형식은 기본 수집 대상이다. JSON, YAML, YML, TOML, XML, CSV는 필요한 확장자를 `extra_extensions`에 점 없이 넣는다. 이 설정은 `local_dir`에만 쓴다. [스캔 규칙](../cmd/dok3search/indexer.go)과 [파서](../internal/parser/)를 함께 확인한다.

## 변경분 반영

<!-- check: refresh -->
```sh
printf '<item>greenplanet</item>\n' > "$lab/extra/test.xml"
curl -sS "$api/index/jobs" --json '{"source_id":"extra","mode":"incremental"}'
curl -sS "$api/search" --json '{"query":"greenplanet"}'
curl -sS "$api/search" --json '{"query":"quartzengine"}'
```

`state`가 `succeeded`인지 보고 새 파일과 기존 소스의 문서를 모두 확인한다. 변경 시각과 크기가 같으면 증분 스캔에서 건너뛸 수 있다. 원본을 다시 읽어야 하면 `mode`를 `full`로 지정한다. `source_id`를 생략하면 전체 소스가 대상이다. `rebuilt:false`는 색인을 다시 만들 필요가 없었던 경우에도 나온다.

## SQLite 행을 문서로 등록

서버가 `sqlite3` 실행 파일을 찾을 수 있어야 한다. 새 실습 DB에서 한 번 실행한다.

```sh
sqlite3 "$lab/kb.db" "CREATE TABLE kb(id INTEGER PRIMARY KEY,title TEXT,body TEXT); INSERT INTO kb VALUES(1,'Plan','orbitnote');"
curl -sS "$api/sources" --json "{
  \"source_id\":\"kb\",\"label\":\"KB\",\"kind\":\"sqlite\",\"path\":\"$lab/kb.db\",
  \"relational\":{\"select_query\":\"SELECT id, title, body FROM kb\",
  \"id_column\":\"id\",\"title_column\":\"title\",\"body_column\":\"body\",
  \"cursor_mode\":\"integer_pk\",\"cursor_column\":\"id\",\"batch_limit\":100}}"
curl -sS "$api/search" --json '{"query":"orbitnote"}'
```

`integer_pk`는 증가하는 정수 키 이후의 행을 읽는다. 기존 행의 수정도 추적하려면 조회 열에 갱신 시각을 포함하고 `cursor_mode`를 `updated_at`, `cursor_column`을 해당 열 이름으로 지정한다.

PostgreSQL과 MySQL은 `kind`에 `postgres` 또는 `mysql`을 쓴다. `relational.dsn_env`에는 접속 문자열을 담은 서버 환경 변수의 이름을 넣는다. 읽기 전용 계정으로 [허용되는 SELECT](../internal/connectors/sql_guard.go)를 실행한다. [커넥터 구현](../internal/connectors/)과 [등록 가능한 소스 종류](../internal/domain/admin.go)는 범위가 다르다. Git과 SVN은 이 API의 소스 종류에 포함되지 않는다.

## 등록 해제

`DELETE /api/v1/sources/{id}`는 해당 소스의 문서를 검색 결과에서 즉시 제거한다. 먼저 소스 목록에서 ID와 `managed_by_env`를 확인한다. 실습용 추가 폴더만 해제하려면 `curl -sS -X DELETE "$api/sources/extra"`를 실행하고 `quartzengine`이 계속 검색되는지 확인한다.

---

이전 · [검색과 인용](search.md)　|　다음 · [파일 형식과 OCR](formats.md)
