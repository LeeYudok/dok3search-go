# 문서 사이트

[docs](../docs/index.md)의 글을 [Starlight](https://starlight.astro.build/)로 묶는다. 글은 `docs/`에서만 고친다. 빌드할 때 [sync.mjs](scripts/sync.mjs)가 복사하고 링크를 바꾼다. 색과 글꼴은 [astro-theme-doksam](https://github.com/LeeYudok/astro-theme-doksam)에서 가져왔다.

Node.js 22 이상과 pnpm이 필요하다.

```sh
pnpm --dir website install --frozen-lockfile
pnpm --dir website run dev      # 고치면서 보기
pnpm --dir website run build    # website/dist에 만들고 링크를 검사한다
```

검색 서버를 저장소에서 실행하면 `website/dist`를 `/docs/latest/`에서 보여 준다. 컨테이너 이미지에는 이미 들어 있다.

결과는 정적 파일이며 글꼴과 검색을 외부에서 받지 않는다. 다른 웹 서버에 올리려면 `DOCS_BASE=/`나 `DOCS_BASE=/manual`처럼 경로를 정해 빌드한다.

새 쪽을 더하면 [astro.config.mjs](astro.config.mjs)의 `sidebar`와 `docs/index.md`에도 넣는다.
