# 제품·버전 자동 범위 평가 (#51)

질문에 적힌 제품과 버전으로 검색 범위를 좁혔을 때의 효과를 잰다. 정답셋과 판정 기준은 구현 전에 정했다.

## 질문지

[questions.tsv](questions.tsv)의 열은 `split`, `kind`, `query`, `terms`, `tag`, `gold`다. `dev`는 구현 중에 쓰고 `test`는 구현을 고정한 뒤 판정에 쓴다.

| kind | 뜻 |
|---|---|
| common | JDK 8·11·25에 모두 있는 API |
| specific | 일부 버전에만 있는 API |
| absent | 물어본 버전에 없는 API. 다른 버전 문서가 나오면 안 된다 |
| other | JDK가 아닌 제품 |
| noscope | 버전이 없거나 모호해서 범위를 좁히면 안 되는 질문 |

## 비교 조건

| 조건 | 보내는 요청 |
|---|---|
| none | `query` 그대로 |
| none-terms | 제품과 버전을 뺀 `terms` |
| manual | `terms`와 사람이 고른 `tag` 필터 |
| auto | `query` 그대로, `auto_scope: true` |

## 기본 적용을 위한 판정 기준

`test`에서 아래를 모두 만족해야 기본으로 켠다. 하나라도 어긋나면 요청할 때만 켜지는 선택 기능으로 둔다.

1. common·specific·other의 상위 3건 적중률이 manual보다 낮지 않다.
2. common·specific·absent의 상위 3건에 다른 JDK 버전 문서가 없다.
3. noscope 질문의 결과가 none과 완전히 같다.

## 결과 (2027-01-01)

세 기준을 모두 만족해 기본으로 켰다. `auto_scope: false`로 끈다. 아래는 `test` 45문항이고 `dev` 17문항은 판정에 넣지 않았다. 옵션을 생략한 `default`는 모든 항목에서 `auto`와 적중 수가 같다.

| 항목 | none | none-terms | manual | auto |
|---|---:|---:|---:|---:|
| 공통 API 상위 3건 적중 | 5/12 | 11/12 | 12/12 | 12/12 |
| 특정 버전 API 상위 3건 적중 | 6/10 | 9/10 | 9/10 | 9/10 |
| 다른 제품 상위 3건 적중 | 3/5 | 5/5 | 5/5 | 5/5 |
| 다른 JDK 버전이 상위 3건에 섞인 질문 | 13/28 | 22/28 | 0/28 | 0/28 |
| 없는 API를 물었을 때 결과 없음 | 0/6 | 0/6 | 3/6 | 3/6 |
| 좁히면 안 되는 질문의 결과가 none과 같음 | - | 12/12 | 12/12 | 12/12 |

- `none`은 제품과 버전 낱말까지 본문에서 찾으므로 적중률이 낮다. `none-terms`와 `auto`의 차이가 태그 필터의 효과다.
- 놓친 한 문항은 `JDK 11 Optional ifPresentOrElse`다. `OptionalInt`, `OptionalLong`, `OptionalDouble`이 앞에 나와 `Optional`은 4위다. 수동 태그도 같다. 범위가 아니라 순위 문제다.
- 없는 API를 물은 6문항 중 3문항에는 같은 버전의 다른 문서가 나온다. 다른 버전의 문서는 나오지 않는다.
- 질문은 구현한 쪽에서 만들었다. 실제 사용자 질문의 분포와 다를 수 있다. 한국어 문장에서 조사와 질문 표현을 정리하는 일은 #52에서 다룬다.

## 재현

공식 매뉴얼을 제품·버전별 폴더(`java8`, `java11`, `java25`, `tomcat9` 등)에 둔 21,380건을 색인했다. Apple M5 Max, 메모리 128GB, macOS 27.3, Go 1.27.5에서 실행했다. 문항과 조건마다 한 번 예열하고 10회씩 순서를 바꿔 측정했다. 순위, 상위 10건, 응답 시간의 [원본 측정값](2027-01-01.json)을 함께 둔다.

```sh
go build -o /tmp/dok3search ./cmd/dok3search
DOK3_PORT=31790 DOK3_SOURCE_DIR=<매뉴얼 폴더> DOK3_DATA_DIR=<빈 폴더> /tmp/dok3search
go run ./scripts/go/scopeeval -split test -runs 10 -out eval/scope/2027-01-01.json
```

원본 측정값에서 비공개 문서의 경로 3개는 `(private document)`로 가렸다. 모두 `noscope` 질문의 결과이며 판정에는 영향이 없다.
