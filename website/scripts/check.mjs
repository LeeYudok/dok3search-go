// Checks that every link within the built site leads to a page and a heading, and
// that no page loads anything from another server.
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const dist = resolve(dirname(fileURLToPath(import.meta.url)), '../dist')
const base = (process.env.DOCS_BASE ?? '/dok3search-go').replace(/\/$/, '')
const pages = readdirSync(dist, { recursive: true }).filter((f) => f.endsWith('.html'))
const read = (file) => readFileSync(join(dist, file), 'utf8')
const errors = []

for (const page of pages) {
  const html = read(page)
  for (const [, url] of html.matchAll(/<a\b[^>]*?\shref="([^"]+)"/g)) {
    if (/^[a-z]+:/.test(url)) continue
    const [path, hash] = url.split('#')
    let target = page
    if (path) {
      if (path !== base && !path.startsWith(`${base}/`)) {
        errors.push(`${page}: ${url} is outside ${base}/`)
        continue
      }
      target = join(path.slice(base.length + 1), path.endsWith('/') ? 'index.html' : '')
    }
    if (!existsSync(join(dist, target))) errors.push(`${page}: no page ${url}`)
    else if (hash && !read(target).includes(`id="${decodeURIComponent(hash)}"`)) errors.push(`${page}: no heading ${url}`)
  }
  for (const [tag] of html.matchAll(/<(?:script|img|iframe|link)\b[^>]*?\s(?:src|href)="https?:[^>]*>/g)) {
    if (!/rel="(?:canonical|sitemap|alternate)"/.test(tag)) errors.push(`${page}: loads ${tag}`)
  }
}
if (errors.length > 0) {
  console.error(errors.join('\n'))
  process.exit(1)
}
console.log(`${pages.length} pages, all links lead somewhere`)
