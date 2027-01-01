import starlight from '@astrojs/starlight'
import { defineConfig, passthroughImageService } from 'astro/config'

// The pages come from ../docs; scripts/sync.mjs copies them before every build.
export default defineConfig({
  site: process.env.DOCS_SITE ?? 'https://leeyudok.github.io',
  base: process.env.DOCS_BASE ?? '/dok3search-go',
  trailingSlash: 'always',
  image: { service: passthroughImageService() },
  integrations: [
    starlight({
      title: 'dok3search-go',
      description: '폐쇄망에서 문서와 코드를 찾는 검색 서버',
      locales: { root: { label: '한국어', lang: 'ko' } },
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/LeeYudok/dok3search-go' }],
      customCss: ['pretendard/dist/web/variable/pretendardvariable-dynamic-subset.css', './src/styles/site.css'],
      components: { Footer: './src/Footer.astro' },
      lastUpdated: false,
      expressiveCode: { defaultProps: { frame: 'none' }, styleOverrides: { borderRadius: '10px' } },
      sidebar: [
        {
          label: '시작하기',
          items: [
            { label: '소개', slug: 'index' },
            { label: '기능 한눈에', slug: 'features' },
            { label: '빠른 시작', slug: 'quickstart' },
          ],
        },
        {
          label: '사용하기',
          items: [
            { label: '검색과 인용', slug: 'search' },
            { label: '소스와 색인', slug: 'sources' },
            { label: '파일 형식과 OCR', slug: 'formats' },
            { label: '에이전트 연동', slug: 'agents' },
          ],
        },
        {
          label: '운영하기',
          items: [
            { label: '컨테이너 배포', slug: 'deploy' },
            { label: '설정과 권한', slug: 'configuration' },
            { label: '보안', slug: 'security' },
            { label: '운영과 진단', slug: 'operations' },
          ],
        },
        {
          label: '레퍼런스',
          items: [
            { label: 'REST API', slug: 'rest' },
            { label: 'JSON 필드 사전', slug: 'fields' },
          ],
        },
        {
          label: '이해하고 고치기',
          items: [
            { label: '내부 구조', slug: 'architecture' },
            { label: '개발과 검증', slug: 'development' },
          ],
        },
      ],
    }),
  ],
})
