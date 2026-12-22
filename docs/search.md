[홈](index.md) / 검색과 인용

# 검색 결과에서 인용할 문장 찾기

[빠른 시작](quickstart.md)의 셸을 사용한다. 기존 서버라면 `base`에 서버 주소를 넣고 `api="$base/api/v1"`을 설정한다. 인증이 필요하면 [요청 헤더](configuration.md)를 추가한다.

## 질문에서 검색어 고르기

“quartzengine은 언제 재시작하나?”에서 식별자 `quartzengine`으로 먼저 찾는다. 결과가 많으면 응답의 분류와 태그를 보고 범위를 좁힌다.

<!-- check: filter -->
```sh
curl -sS "$api/search" --json '{
  "query":"quartzengine","filters":{"language":"markdown","category":"guide"},
  "page":1,"limit":5,"include_snippets":true,"sort":"relevance"
}'
```

`total_hits`와 `total_pages`를 보고 같은 조건에서 `page`를 늘린다. 여러 페이지를 읽는 중 `snapshot.generation_id`가 바뀌면 중복이나 누락을 피하도록 첫 페이지부터 다시 확인한다.

응답에 문자열 `next_cursor`가 있으면 같은 검색 요청의 `cursor`에 넣어 다음 페이지를 읽을 수도 있다. 검색 조건이 달라지면 커서를 새로 받는다. 섹션 조회에 쓰는 숫자 커서와 구분한다.

## 구문과 코드 검색

큰따옴표로 묶은 문구는 구문 검색에 쓴다. 경로는 `path:`, 확장자는 `ext:`, 코드 심벌은 `sym:` 또는 `symbol:`로 제한한다. 예를 들어 Go 코드에서 서버 실행 함수를 찾으려면 `path:cmd ext:go sym:runServer`를 쓴다. 아래 요청은 실습 문서 한 건을 찾는다.

<!-- check: phrase -->
```sh
curl -sS "$api/search" --json '{"query":"ext:md path:runbook \"Restart quartzengine\""}'
```

## 문서와 섹션 읽기

1. `hits[]`에서 `title`, `sample_path`, `snippet`으로 후보를 고른다. `document_id`와 `revision_id`를 보관한다.
2. `matched_section_id`가 없으면 상세 응답의 `sections[].section_id`를 고른다. 섹션이 없는 문서는 `body`를 확인한다.
3. ID는 경로 한 구간씩 URL 인코딩한다. 아래 값은 실습 문서에만 해당한다.

<!-- check: detail -->
```sh
doc="$api/documents/local-markdown:runbook.md"
curl -sS "$doc"
curl -sS "$doc/sections/runbook?cursor=0&max_chars=1000"
```

`next_cursor`가 있으면 그 값을 다음 `cursor`에 넣는다. `source_revision`이 검색한 `revision_id`와 다르면 최신 문서를 다시 조회한다. 인용에는 `citation.source_uri`, `section`, `line_start`, `line_end`를 쓴다. 줄 정보가 없으면 경로와 확인한 제목을 남긴다.

## 파일 이름이나 경로를 아는 경우

<!-- check: files -->
```sh
curl -sS "$api/files" --json '{"paths":["runbook.md"],"include_body":true}'
```

`files[]`에 반환한 파일과 `unmatched`를 함께 확인한다. `paths`는 상대 경로와 정확히 대조한다. 파일명은 `names`, 서비스 ID는 `svcids`에 배열로 넣는다. 동명 파일은 `source_id`로 구분한다. `include_body`를 생략하면 본문을 반환하지 않는다. `limit: 0`이면 반환 파일이 없어 일치하는 키도 `unmatched`에 남을 수 있다.

---

이전 · [빠른 시작](quickstart.md)　|　다음 · [소스와 색인](sources.md)
