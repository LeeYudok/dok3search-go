# 문서 사이트

[docs](../docs/index.md)의 글을 [Starlight](https://starlight.astro.build/)로 묶는다. 글은 `docs/`에서만 고친다. 빌드할 때 [sync.mjs](scripts/sync.mjs)가 복사하고 링크를 바꾼다. 색과 글꼴은 [astro-theme-doksam](https://github.com/LeeYudok/astro-theme-doksam)에서 가져왔다.

Node.js 22 이상과 pnpm이 필요하다.

```sh
pnpm --dir website install --frozen-lockfile
pnpm --dir website run dev      # 고치면서 보기
pnpm --dir website run build    # website/dist에 만들고 링크를 검사한다
```

결과는 정적 파일이며 글꼴과 검색을 외부에서 받지 않는다. 폐쇄망에서는 `DOCS_BASE=/`로 빌드해 아무 웹 서버에나 올린다. 하위 경로에 두려면 `DOCS_BASE=/manual`처럼 정한다.

새 쪽을 더하면 [astro.config.mjs](astro.config.mjs)의 `sidebar`와 `docs/index.md`에도 넣는다.
