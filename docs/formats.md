[홈](index.md) / 파일 형식과 OCR

# 읽을 수 있는 파일

폴더를 색인할 때 확장자로 형식을 고른다. 목록에 없는 파일은 읽지 않는다.

## 기본으로 읽는 형식

| 종류 | 확장자 |
|---|---|
| Markdown | `md`, `mdx`, `markdown`, `mdown`, `mkd` |
| 웹 문서 | `html`, `htm` |
| 문서 | `pdf`, `docx`, `hwpx` |
| 일반 글 | `txt`, `log` |
| 소스 코드 | `go`, `java`, `jsp`, `rs`, `py`, `sql`, `ts`, `tsx`, `mts`, `cts`, `js`, `jsx`, `mjs`, `cjs` |

소스 코드에서는 함수와 클래스 이름을 심벌로 뽑는다. `sym:` 연산자와 `ident` 검색이 이 이름을 쓴다.

`json`, `yaml`, `yml`, `toml`, `xml`, `csv`는 기본으로 읽지 않는다. 소스를 등록할 때 `extra_extensions`에 필요한 확장자를 넣는다. [소스와 색인](sources.md)에서 등록 방법을 확인한다.

## nk로 더 읽기

[nk](https://github.com/LeeYudok/narak-go)가 있으면 다음 형식을 Markdown으로 바꿔 색인한다. 컨테이너 이미지에는 들어 있다. 직접 설치했다면 `dok3search`와 같은 폴더나 `PATH`에 둔다.

| 종류 | 확장자 |
|---|---|
| 한글 | `hwp`, `hwpx`, `hml` |
| Microsoft Office | `doc`, `docx`, `docm`, `xls`, `xlsx`, `xlsm`, `ppt`, `pptx`, `pptm` |
| OpenDocument | `odt`, `ods`, `odp` |
| 그 밖 | `pdf`, `rtf` |

- 파일 하나의 변환은 60초를 넘기면 멈춘다. `pdf`, `docx`, `hwpx`는 내장 파서로 다시 읽는다.
- `nk` 버전이 바뀌면 다음 반영 때 해당 문서를 다시 변환한다. 실패하면 이전 내용을 유지하고 [작업 이력](operations.md#검색-결과가-없을-때)의 `skipped_files`에 이유를 남긴다.
- `DOK3_NARAK_BIN`을 `off`로 두면 쓰지 않는다.

## 스캔한 문서 읽기

글자가 없는 PDF 쪽과 `png`, `jpg`, `jpeg` 파일은 비전 모델로 읽는다. OpenAI 호환 API를 제공하는 사내 서버를 지정한다.

```sh
DOK3_OCR_ENDPOINT=http://127.0.0.1:8000 DOK3_OCR_MODEL=qwen2.5-vl-7b-instruct dok3search
```

- 글자가 있는 쪽은 모델에 보내지 않는다.
- 읽은 결과는 데이터 폴더의 `ocr-cache`에 둔다. 전체를 다시 색인해도 같은 그림을 다시 보내지 않는다.
- PDF 하나에서 최대 50쪽을 읽는다. 한도와 동시 요청 수는 [설정](configuration.md#서버와-색인)에서 바꾼다.
- 그림이 CCITT, JBIG2, JPEG 2000으로 저장된 쪽은 건너뛴다.
- 읽지 못한 쪽은 글 없이 색인한다. 파일이 바뀌거나 전체를 다시 색인할 때 다시 시도한다.

## 색인에 들어갔는지 확인하기

[파일 경로 조회](search.md#파일-이름이나-경로를-아는-경우)에서 `include_body`를 `true`로 보내 실제 색인된 글을 읽는다. 파일이 없으면 [운영과 진단](operations.md#검색-결과가-없을-때)의 순서로 원인을 찾는다.

---

이전 · [소스와 색인](sources.md)　|　다음 · [에이전트 연동](agents.md)
