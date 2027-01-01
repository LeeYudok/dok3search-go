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

## 질문에 적은 제품과 버전으로 범위 좁히기

`JDK 8 Optional`처럼 제품과 버전을 함께 적으면 버전이 붙은 폴더 태그(`java8`)를 찾아 그 안에서만 검색한다. 검색어에서는 제품과 버전을 뺀다. 이렇게 좁혔으면 응답의 `auto_scope`에 `status: "applied"`와 고른 `tag`, 실제 검색어 `query`가 나온다. `auto_scope: false`를 보내면 질문을 그대로 검색한다.

직접 지정한 `tags`, `source_id`, `path:`가 있으면 그 조건만 쓴다. 다음 경우에는 임의로 고르지 않고 전체에서 찾는다. `auto_scope: true`를 보내면 이유와 후보 태그(`candidates`)를 함께 받는다.

| `status` | 예 |
|---|---|
| `version_missing` | `Java Optional` |
| `version_not_registered` | 태그에 17이 없는데 `JDK 17 Optional` |
| `ambiguous` | `JDK 8과 11 Optional`, `JDK 8 이상 Optional` |
| `not_mentioned` | `Optional` |
| `explicit_filter` | 태그나 경로를 직접 지정한 요청 |

물어본 버전에 없는 API는 결과가 없거나 적을 수 있다. 다른 버전도 보려면 `auto_scope: false`로 다시 찾는다. 측정 결과는 [평가 기록](../eval/scope/README.md)에 있다.

## 여러 낱말과 문장으로 찾기

`how do I limit concurrent jobs`처럼 낱말을 두 개 이상 넣으면 일부만 든 문서도 찾는다.

- 드문 낱말일수록 중요하게 센다. 중요도의 30% 이상을 가진 문서만 보여 주고, 많이 가진 문서를 앞에 놓는다.
- `how`, `the`, `to` 같은 말은 순위에만 쓴다.
- `jobs`와 `job`, `limit`과 `limiting`처럼 단수·복수, `-ing`, `-ed`가 다른 낱말도 찾는다. 색인에 없는 낱말은 철자가 비슷한 낱말로 찾는다.
- 그래서 전체 결과 수가 커질 수 있다. 모든 낱말이 든 문서만 보려면 `fuzzy`를 `false`로 보낸다. 큰따옴표로 묶은 구문은 그대로 든 문서만 찾는다.

## 한국어 문장으로 묻기

`query_rewrite: true`를 보내면 질문을 먼저 그대로 검색한다. 결과가 3건보다 적으면 조사와 질문 표현을 빼고 다시 찾는다. 그래도 없으면 한국어 낱말, 일반 영어 낱말 순서로 줄인다. 식별자, 옵션, 오류 코드, `path:` 같은 연산자, 큰따옴표로 묶은 구문은 빼지 않는다.

<!-- check: rewrite -->
```sh
curl -sS "$api/search" --json '{"query":"quartzengine은 언제 재시작하나요?","query_rewrite":true}'
```

검색어를 바꿨으면 응답의 `query_rewrite`에 실제 검색어 `query`와 추가 검색 횟수 `searches`가 나온다. 키워드 검색에서만 동작하며 기본은 꺼져 있다. 원 질문으로 찾던 문서를 놓치는 경우가 있어서다. [평가 기록](../eval/rewrite/README.md)에서 사례를 볼 수 있다.

## 한국어 사전으로 찾기

[mecab-ko-dic](https://bitbucket.org/eunjeon/mecab-ko-dic)(Apache License 2.0) 2.1.1 원본을 변환해 서버에 지정한다. 사전 파일은 저장소와 실행 파일에 들어 있지 않다. 변환한 파일은 약 79MB다. 파일을 배포할 때는 원본의 `COPYING`을 함께 넣는다.

```sh
dok3search --compile-kodic ./mecab-ko-dic-2.1.1-20180720 ./ko-dic.bin
DOK3_DICT_PATH=./ko-dic.bin DOK3_ANALYZER_PROFILE=nori-discard dok3search
```

사전을 켜면 질문을 다음과 같이 쓴다.

- 조사와 어미를 뺀 명사로 찾는다. 동사와 "방법" 같은 말은 순위에만 쓴다.
- 명사가 여러 개면 일부만 든 문서도 찾는다. `fuzzy`를 `false`로 보내면 명사가 모두 든 문서만 찾는다.
- [기술 용어](../internal/analyzer/glossary.txt)는 영어 표현으로도 찾는다. 같은 조건이면 한국어로 쓴 문서가 앞에 온다. "설정"처럼 흔한 낱말 하나만 넣으면 영어 문서까지 세므로 전체 결과 수가 크게 늘어난다.

사전을 켜거나 끄거나 사전 내용을 바꾸면 처음 시작할 때 저장된 문서로 색인을 다시 만든다. 문서 75,158건에서 약 20초가 걸렸고 메모리는 최대 2.1GB였다. 한국어 질문으로 영어 문서를 찾는 기능은 용어 사전에 있는 낱말에서만 동작한다. 같은 문서에서 따로 만든 질문 40개 중 10개만 답이 10위 안에 들었으므로, 영어 매뉴얼은 영어 낱말로 찾는 편이 정확하다.

## 임베딩 모델로 찾기

`search_mode: semantic`은 뜻이 가까운 문서를 찾고 `hybrid`는 키워드 결과와 합친다. 기본은 내장 해시 임베딩이며 품질이 낮아 키워드 검색보다 나은 점이 거의 없다. [설정](configuration.md)에 로컬 임베딩 서버를 지정하면 그 모델을 쓴다. [평가 기록](../eval/embedding/README.md)에서 두 방식의 차이를 볼 수 있다.

서버는 색인한 모든 문서의 제목, 요약, 본문 앞 1,200자를 임베딩 서버로 보낸다. 비공개 문서도 포함하므로 믿을 수 있는 사내 서버만 지정한다. 벡터는 뒤에서 채우며, 다음부터는 바뀐 문서만 보낸다. 데이터 폴더의 `vectors/`에 모델과 차원마다 파일을 따로 둔다. 쓰지 않는 파일은 서버를 멈추고 지워도 된다. 표준 입출력 모드에서는 해시 임베딩만 쓴다.

응답의 `embedding.used`가 `model`이면 모델을 썼다. 쓸 수 없으면 `semantic`은 해시 임베딩(`hash`), `hybrid`는 키워드(`keyword`)만 쓰고 `reason`에 이유를 적는다.

| `reason` | 의미 |
|---|---|
| `indexing` | 벡터가 없는 문서가 10%를 넘는다 |
| `timeout`, `unavailable` | 5초 안에 답이 없거나 서버 오류다 |
| `paused` | 실패한 뒤 30초 동안 서버에 묻지 않는다 |
| `rejected` | 서버가 질문을 거부했다 |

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
